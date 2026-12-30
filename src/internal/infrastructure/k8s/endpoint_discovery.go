// Package k8s implements the Kubernetes endpoint discovery adapter for the EPP.
package k8s

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

const (
	// serviceAccountTokenPath is the mounted in-cluster pod Bearer token file.
	serviceAccountTokenPath = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	// serviceAccountCAPath is the mounted in-cluster Kubernetes API CA bundle.
	serviceAccountCAPath = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
)

// caHTTPClient caches a cloned *http.Transport-backed *http.Client keyed by CA PEM bytes
// so in-cluster Kubernetes API calls reuse pooled connections across requests and rebuild
// TLS config only when the CA bundle rotates.
type caHTTPClient struct {
	mu     sync.Mutex
	caPEM  []byte
	client *http.Client
}

func (c *caHTTPClient) get(caPEM []byte, timeout time.Duration) (*http.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.client != nil && bytes.Equal(c.caPEM, caPEM) {
		return c.client, nil
	}
	tlsCfg, err := buildInClusterTLSConfig(caPEM)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	if c.client != nil {
		c.client.CloseIdleConnections()
	}
	c.caPEM = append([]byte(nil), caPEM...)
	c.client = &http.Client{Transport: tr, Timeout: timeout}
	return c.client, nil
}

// EndpointDiscoveryAdapter discovers ready vLLM worker pods in a Kubernetes cluster.
type EndpointDiscoveryAdapter struct {
	settings             config.Settings
	clusterID            string
	apiServerURL         string
	kubeContext          string
	kubeconfigPath       string
	routableAddress      string
	routablePort         int
	forceAPIServer       bool
	httpClientCache      caHTTPClient
	readToken            func() ([]byte, error)
	readCACert           func() ([]byte, error)
	inClusterFetch       func(ctx context.Context, url, token string) ([]byte, error)
	kubectlFetch         func(ctx context.Context, namespace string) ([]byte, error)
	kubectlResourceFetch func(ctx context.Context, resource, namespace string) ([]byte, error)
}

// k8sHTTPStatusError wraps a non-200 HTTP status returned by the Kubernetes API so
// callers can distinguish missing CRDs (404) from RBAC or transport failures.
type k8sHTTPStatusError struct {
	StatusCode int
}

// Error formats the HTTP status code as an error message.
func (e *k8sHTTPStatusError) Error() string {
	return fmt.Sprintf("kubernetes API returned HTTP %d", e.StatusCode)
}

// NewEndpointDiscoveryAdapter creates a new Kubernetes EndpointDiscoveryAdapter for the local cluster.
func NewEndpointDiscoveryAdapter(settings config.Settings) *EndpointDiscoveryAdapter {
	clusterID := strings.TrimSpace(settings.OscarClusterID)
	if clusterID == "" {
		clusterID = "local"
	}
	adapter := &EndpointDiscoveryAdapter{
		settings:     settings,
		clusterID:    clusterID,
		apiServerURL: "https://kubernetes.default.svc",
		readToken: func() ([]byte, error) {
			return os.ReadFile(serviceAccountTokenPath)
		},
		readCACert: func() ([]byte, error) {
			return os.ReadFile(serviceAccountCAPath)
		},
	}
	adapter.inClusterFetch = adapter.defaultInClusterFetch
	adapter.kubectlFetch = adapter.defaultKubectlFetch
	adapter.kubectlResourceFetch = adapter.defaultKubectlResourceFetch
	return adapter
}

// NewClusterEndpointDiscoveryAdapter creates an isolated EndpointDiscoveryAdapter bound
// to a single federated cluster's Kubernetes credentials and routable endpoint address.
func NewClusterEndpointDiscoveryAdapter(
	baseSettings config.Settings,
	clusterCfg config.FederatedClusterConfig,
) *EndpointDiscoveryAdapter {
	settings := baseSettings
	if ns := strings.TrimSpace(clusterCfg.Namespace); ns != "" {
		settings.Namespace = ns
	}
	clusterID := strings.TrimSpace(clusterCfg.ClusterID)
	if clusterID == "" {
		clusterID = "local"
	}
	adapter := &EndpointDiscoveryAdapter{
		settings:        settings,
		clusterID:       clusterID,
		apiServerURL:    "https://kubernetes.default.svc",
		routableAddress: strings.TrimSpace(clusterCfg.RoutableAddress),
		routablePort:    clusterCfg.RoutablePort,
	}

	if clusterCfg.Local {
		adapter.readToken = func() ([]byte, error) {
			return os.ReadFile(serviceAccountTokenPath)
		}
		adapter.readCACert = func() ([]byte, error) {
			return os.ReadFile(serviceAccountCAPath)
		}
	} else if apiServer := strings.TrimRight(strings.TrimSpace(clusterCfg.KubeAPIServer), "/"); apiServer != "" {
		adapter.forceAPIServer = true
		adapter.apiServerURL = apiServer
		tokenInline := clusterCfg.KubeToken
		tokenFile := strings.TrimSpace(clusterCfg.KubeTokenFile)
		adapter.readToken = func() ([]byte, error) {
			if tokenInline != "" {
				return []byte(tokenInline), nil
			}
			if tokenFile == "" {
				return nil, fmt.Errorf("missing kube_token_file for cluster %q", clusterID)
			}
			return os.ReadFile(tokenFile)
		}
		caFile := strings.TrimSpace(clusterCfg.KubeCAFile)
		adapter.readCACert = func() ([]byte, error) {
			if caFile == "" {
				return nil, fmt.Errorf("missing kube_ca_file for cluster %q", clusterID)
			}
			return os.ReadFile(caFile)
		}
	} else {
		// Kubeconfig/context mode: never read the local pod's ServiceAccount token.
		adapter.kubeContext = strings.TrimSpace(clusterCfg.KubeContext)
		adapter.kubeconfigPath = strings.TrimSpace(clusterCfg.KubeconfigPath)
		adapter.readToken = func() ([]byte, error) {
			return nil, os.ErrNotExist
		}
		adapter.readCACert = func() ([]byte, error) {
			return nil, os.ErrNotExist
		}
	}

	adapter.inClusterFetch = adapter.defaultInClusterFetch
	adapter.kubectlFetch = adapter.defaultKubectlFetch
	adapter.kubectlResourceFetch = adapter.defaultKubectlResourceFetch
	return adapter
}

// k8sPodList models a Kubernetes v1 PodList JSON response.
type k8sPodList struct {
	Items []k8sPodItem `json:"items"`
}

// k8sPodItem models the pod metadata and status fields inspected during discovery and lifecycle checks.
type k8sPodItem struct {
	Metadata struct {
		Name              string            `json:"name"`
		DeletionTimestamp string            `json:"deletionTimestamp,omitempty"`
		Labels            map[string]string `json:"labels"`
	} `json:"metadata"`
	Status struct {
		Phase             string               `json:"phase"`
		PodIP             string               `json:"podIP"`
		Conditions        []k8sPodCondition    `json:"conditions"`
		ContainerStatuses []k8sContainerStatus `json:"containerStatuses,omitempty"`
	} `json:"status"`
}

// k8sContainerStatus models per-container readiness and waiting/terminated state reasons.
type k8sContainerStatus struct {
	Name  string `json:"name"`
	Ready bool   `json:"ready"`
	State struct {
		Waiting *struct {
			Reason string `json:"reason"`
		} `json:"waiting,omitempty"`
		Terminated *struct {
			ExitCode int    `json:"exitCode"`
			Reason   string `json:"reason"`
		} `json:"terminated,omitempty"`
	} `json:"state"`
}

// k8sPodCondition models a single entry from Pod.status.conditions.
type k8sPodCondition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

// ListEndpoints queries Kubernetes for ready vLLM worker pods matching the target model.
func (a *EndpointDiscoveryAdapter) ListEndpoints(
	ctx context.Context,
	modelName string,
) ([]domain.WorkerEndpoint, error) {
	targetModel := modelName
	if targetModel == "" {
		targetModel = a.settings.ModelName
	}

	// 1. If running inside a Kubernetes Pod or bound to an explicit API server, query via HTTPS.
	apiBase := a.apiServerURL
	if apiBase == "" {
		apiBase = "https://kubernetes.default.svc"
	}
	tokenBytes, readErr := a.readToken()
	escNS := url.PathEscape(a.settings.Namespace)
	if a.forceAPIServer {
		if readErr != nil {
			return nil, fmt.Errorf("cluster %q token read failed: %w", a.clusterID, readErr)
		}
		token := strings.TrimSpace(string(tokenBytes))
		if token == "" {
			return nil, fmt.Errorf("cluster %q token is empty", a.clusterID)
		}
		targetURL := fmt.Sprintf("%s/api/v1/namespaces/%s/pods", apiBase, escNS)
		data, err := a.inClusterFetch(ctx, targetURL, token)
		if err != nil {
			return nil, fmt.Errorf("cluster %q pod discovery failed: %w", a.clusterID, err)
		}
		return a.parsePodsJSON(data, targetModel)
	}
	if readErr != nil && !os.IsNotExist(readErr) {
		return nil, fmt.Errorf("in-cluster token read failed: %w", readErr)
	}
	if readErr == nil {
		token := strings.TrimSpace(string(tokenBytes))
		if token != "" {
			targetURL := fmt.Sprintf("%s/api/v1/namespaces/%s/pods", apiBase, escNS)
			data, err := a.inClusterFetch(ctx, targetURL, token)
			if err != nil {
				return nil, fmt.Errorf("in-cluster pod discovery failed: %w", err)
			}
			return a.parsePodsJSON(data, targetModel)
		}
	}

	// 2. Otherwise (host/developer machine or kubeconfig/context mode), query via kubectl.
	data, err := a.kubectlFetch(ctx, a.settings.Namespace)
	if err != nil {
		return nil, fmt.Errorf("kubectl pod discovery failed: %w", err)
	}
	return a.parsePodsJSON(data, targetModel)
}

// buildInClusterTLSConfig constructs a TLS 1.2+ config trusting the provided Kubernetes CA PEM.
func buildInClusterTLSConfig(caPEM []byte) (*tls.Config, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("failed to parse kubernetes service-account CA certificate")
	}
	return &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}, nil
}

// defaultInClusterFetch issues an authenticated GET request against the Kubernetes API
// server using the configured CA certificate and Bearer token.
func (a *EndpointDiscoveryAdapter) defaultInClusterFetch(
	ctx context.Context,
	rawURL, token string,
) ([]byte, error) {
	readCA := a.readCACert
	if readCA == nil {
		readCA = func() ([]byte, error) {
			return os.ReadFile(serviceAccountCAPath)
		}
	}
	caBytes, err := readCA()
	if err != nil {
		return nil, fmt.Errorf("read kubernetes service-account CA: %w", err)
	}
	client, err := a.httpClientCache.get(caBytes, 3*time.Second)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, &k8sHTTPStatusError{StatusCode: resp.StatusCode}
	}

	return io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
}

// defaultKubectlFetch retrieves pods JSON in namespace via kubectl.
func (a *EndpointDiscoveryAdapter) defaultKubectlFetch(
	ctx context.Context,
	namespace string,
) ([]byte, error) {
	return a.defaultKubectlResourceFetch(ctx, "pods", namespace)
}

// defaultKubectlResourceFetch executes `kubectl get <resource> -n <namespace> -o json`
// honoring any configured kubeconfig path and context.
func (a *EndpointDiscoveryAdapter) defaultKubectlResourceFetch(
	ctx context.Context,
	resource string,
	namespace string,
) ([]byte, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	args := make([]string, 0, 10)
	if a.kubeconfigPath != "" {
		args = append(args, "--kubeconfig", a.kubeconfigPath)
	}
	if a.kubeContext != "" {
		args = append(args, "--context", a.kubeContext)
	}
	args = append(args, "get", resource, "-n", namespace, "-o", "json")

	cmd := exec.CommandContext(cmdCtx, "kubectl", args...)
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return nil, err
	}
	return out, nil
}

// ListConnectedModels discovers distinct LLM model names attached to Envoy Gateway
// via AIGatewayRoute or managed InferencePool resources in the adapter's namespace.
// A missing CRD (HTTP 404 or unknown resource type) is treated as empty, whereas
// authentication/RBAC/server/transport errors are surfaced directly.
func (a *EndpointDiscoveryAdapter) ListConnectedModels(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	escNS := url.PathEscape(a.settings.Namespace)
	routesData, err := a.fetchNamespacedResource(
		ctx,
		fmt.Sprintf("/apis/aigateway.envoyproxy.io/v1beta1/namespaces/%s/aigatewayroutes", escNS),
		"aigatewayroutes.aigateway.envoyproxy.io",
	)
	if err != nil && !isMissingCRDError(err) {
		return nil, fmt.Errorf("aigatewayroutes discovery failed: %w", err)
	}

	poolsData, err := a.fetchNamespacedResource(
		ctx,
		fmt.Sprintf("/apis/inference.networking.k8s.io/v1/namespaces/%s/inferencepools", escNS),
		"inferencepools.inference.networking.k8s.io",
	)
	if err != nil && !isMissingCRDError(err) {
		return nil, fmt.Errorf("inferencepools discovery failed: %w", err)
	}

	seen := make(map[string]struct{})
	if len(routesData) > 0 {
		models, err := parseAIGatewayRouteModelsJSON(routesData)
		if err != nil {
			return nil, err
		}
		for _, m := range models {
			seen[m] = struct{}{}
		}
	}
	if len(poolsData) > 0 {
		models, err := parseInferencePoolModelsJSON(poolsData)
		if err != nil {
			return nil, err
		}
		for _, m := range models {
			seen[m] = struct{}{}
		}
	}

	result := make([]string, 0, len(seen))
	for m := range seen {
		result = append(result, m)
	}
	sort.Strings(result)
	return result, nil
}

// fetchNamespacedResource fetches a namespaced Kubernetes resource using the API server
// when bound in-cluster or via kubectl otherwise.
func (a *EndpointDiscoveryAdapter) fetchNamespacedResource(
	ctx context.Context,
	apiPath string,
	kubectlResource string,
) ([]byte, error) {
	apiBase := a.apiServerURL
	if apiBase == "" {
		apiBase = "https://kubernetes.default.svc"
	}
	tokenBytes, readErr := a.readToken()
	if a.forceAPIServer {
		if readErr != nil {
			return nil, fmt.Errorf("cluster %q token read failed: %w", a.clusterID, readErr)
		}
		token := strings.TrimSpace(string(tokenBytes))
		if token == "" {
			return nil, fmt.Errorf("cluster %q token is empty", a.clusterID)
		}
		return a.inClusterFetch(ctx, apiBase+apiPath, token)
	}
	if readErr != nil && !os.IsNotExist(readErr) {
		return nil, fmt.Errorf("in-cluster token read failed: %w", readErr)
	}
	if readErr == nil {
		token := strings.TrimSpace(string(tokenBytes))
		if token != "" {
			return a.inClusterFetch(ctx, apiBase+apiPath, token)
		}
	}
	if a.kubectlResourceFetch == nil {
		return a.defaultKubectlResourceFetch(ctx, kubectlResource, a.settings.Namespace)
	}
	return a.kubectlResourceFetch(ctx, kubectlResource, a.settings.Namespace)
}

// isMissingCRDError reports whether err indicates an absent CRD (HTTP 404 or kubectl
// "doesn't have a resource type" / "could not find the requested resource").
func isMissingCRDError(err error) bool {
	if err == nil {
		return false
	}
	var statusErr *k8sHTTPStatusError
	if errors.As(err, &statusErr) {
		return statusErr.StatusCode == http.StatusNotFound
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "doesn't have a resource type") ||
		strings.Contains(lower, "could not find the requested resource")
}

// parseAIGatewayRouteModelsJSON extracts non-terminating model names from an
// AIGatewayRoute list JSON payload.
func parseAIGatewayRouteModelsJSON(data []byte) ([]string, error) {
	var routeList struct {
		Items []struct {
			Metadata struct {
				DeletionTimestamp string            `json:"deletionTimestamp,omitempty"`
				Labels            map[string]string `json:"labels"`
			} `json:"metadata"`
			Spec struct {
				Rules []struct {
					Matches []struct {
						Headers []struct {
							Name  string `json:"name"`
							Value string `json:"value"`
						} `json:"headers"`
					} `json:"matches"`
				} `json:"rules"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &routeList); err != nil {
		return nil, fmt.Errorf("failed to unmarshal aigatewayroutes: %w", err)
	}

	var models []string
	for _, item := range routeList.Items {
		if item.Metadata.DeletionTimestamp != "" {
			continue
		}
		var itemModels []string
		for _, rule := range item.Spec.Rules {
			for _, match := range rule.Matches {
				for _, h := range match.Headers {
					if strings.EqualFold(strings.TrimSpace(h.Name), "x-ai-eg-model") {
						if val := strings.TrimSpace(h.Value); val != "" {
							itemModels = append(itemModels, val)
						}
					}
				}
			}
		}
		// Fall back to the oscar-inferencemesh.io/model label only when no x-ai-eg-model
		// header match rules exist on the route.
		if len(itemModels) == 0 {
			if labelModel := strings.TrimSpace(item.Metadata.Labels["oscar-inferencemesh.io/model"]); labelModel != "" {
				itemModels = append(itemModels, labelModel)
			}
		}
		models = append(models, itemModels...)
	}
	return models, nil
}

// parseInferencePoolModelsJSON extracts model names from non-terminating InferencePool
// objects managed by or targeting OSCAR InferenceMesh's shared EPP.
func parseInferencePoolModelsJSON(data []byte) ([]string, error) {
	var poolList struct {
		Items []struct {
			Metadata struct {
				DeletionTimestamp string            `json:"deletionTimestamp,omitempty"`
				Labels            map[string]string `json:"labels"`
			} `json:"metadata"`
			Spec struct {
				Selector struct {
					MatchLabels map[string]string `json:"matchLabels"`
				} `json:"selector"`
				EndpointPickerRef *struct {
					Name string `json:"name"`
				} `json:"endpointPickerRef"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &poolList); err != nil {
		return nil, fmt.Errorf("failed to unmarshal inferencepools: %w", err)
	}

	var models []string
	for _, item := range poolList.Items {
		if item.Metadata.DeletionTimestamp != "" {
			continue
		}
		// Ownership filter: only include pools labeled as part of oscar-inferencemesh or
		// explicitly referencing the shared oscar-inferencemesh-epp Service.
		managed := item.Metadata.Labels["app.kubernetes.io/part-of"] == "oscar-inferencemesh"
		targetsSharedEPP := item.Spec.EndpointPickerRef != nil &&
			strings.TrimSpace(item.Spec.EndpointPickerRef.Name) == "oscar-inferencemesh-epp"
		if !managed && !targetsSharedEPP {
			continue
		}
		model := strings.TrimSpace(item.Metadata.Labels["oscar-inferencemesh.io/model"])
		if model == "" {
			model = strings.TrimSpace(item.Spec.Selector.MatchLabels["app.kubernetes.io/name"])
		}
		if model != "" {
			models = append(models, model)
		}
	}
	return models, nil
}

// parsePodsJSON decodes a PodList JSON payload and returns ready WorkerEndpoints for modelName.
func (a *EndpointDiscoveryAdapter) parsePodsJSON(
	data []byte,
	modelName string,
) ([]domain.WorkerEndpoint, error) {
	var podList k8sPodList
	if err := json.Unmarshal(data, &podList); err != nil {
		return nil, fmt.Errorf("failed to unmarshal pod list: %w", err)
	}

	var endpoints []domain.WorkerEndpoint
	for _, item := range podList.Items {
		if item.Metadata.DeletionTimestamp != "" {
			continue
		}
		if !isMatchingWorkerPod(item.Metadata.Name, item.Metadata.Labels, modelName) {
			continue
		}
		if item.Status.Phase != "Running" || item.Status.PodIP == "" {
			continue
		}
		if !hasPodReadyCondition(item.Status.Conditions) {
			continue
		}

		addr := item.Status.PodIP
		if a.routableAddress != "" && a.routableAddress != "pod_ip" {
			addr = a.routableAddress
		}
		port := a.settings.DefaultBackendPort
		if a.routablePort > 0 {
			port = a.routablePort
		}

		endpoints = append(endpoints, domain.WorkerEndpoint{
			ClusterID: a.clusterID,
			Name:      item.Metadata.Name,
			Address:   addr,
			Port:      port,
			Namespace: a.settings.Namespace,
			ModelName: modelName,
			Ready:     true,
			Labels:    item.Metadata.Labels,
		})
	}

	return endpoints, nil
}

// ObserveLifecycle inspects all matching worker pods and classifies them into
// absent, provisioning, model_loading, ready, and failed lifecycle states.
func (a *EndpointDiscoveryAdapter) ObserveLifecycle(
	ctx context.Context,
	modelName string,
) (domain.WorkerLifecycleSnapshot, error) {
	targetModel := modelName
	if targetModel == "" {
		targetModel = a.settings.ModelName
	}

	var data []byte
	var err error
	apiBase := a.apiServerURL
	if apiBase == "" {
		apiBase = "https://kubernetes.default.svc"
	}
	tokenBytes, readErr := a.readToken()
	escNS := url.PathEscape(a.settings.Namespace)
	if a.forceAPIServer {
		if readErr != nil {
			return domain.WorkerLifecycleSnapshot{
				State:      domain.WorkerLifecycleAbsent,
				ObservedAt: time.Now().UTC(),
				Error:      readErr.Error(),
			}, fmt.Errorf("cluster %q token read failed: %w", a.clusterID, readErr)
		}
		token := strings.TrimSpace(string(tokenBytes))
		if token == "" {
			err := fmt.Errorf("cluster %q token is empty", a.clusterID)
			return domain.WorkerLifecycleSnapshot{
				State:      domain.WorkerLifecycleAbsent,
				ObservedAt: time.Now().UTC(),
				Error:      err.Error(),
			}, err
		}
		targetURL := fmt.Sprintf("%s/api/v1/namespaces/%s/pods", apiBase, escNS)
		data, err = a.inClusterFetch(ctx, targetURL, token)
		if err != nil {
			return domain.WorkerLifecycleSnapshot{
				State:      domain.WorkerLifecycleAbsent,
				ObservedAt: time.Now().UTC(),
				Error:      err.Error(),
			}, fmt.Errorf("cluster %q lifecycle observation failed: %w", a.clusterID, err)
		}
		return parseLifecycleJSON(data, targetModel)
	}
	if readErr != nil && !os.IsNotExist(readErr) {
		return domain.WorkerLifecycleSnapshot{
			State:      domain.WorkerLifecycleAbsent,
			ObservedAt: time.Now().UTC(),
			Error:      readErr.Error(),
		}, fmt.Errorf("in-cluster token read failed: %w", readErr)
	}
	if readErr == nil {
		token := strings.TrimSpace(string(tokenBytes))
		if token != "" {
			targetURL := fmt.Sprintf("%s/api/v1/namespaces/%s/pods", apiBase, escNS)
			data, err = a.inClusterFetch(ctx, targetURL, token)
			if err != nil {
				return domain.WorkerLifecycleSnapshot{
					State:      domain.WorkerLifecycleAbsent,
					ObservedAt: time.Now().UTC(),
					Error:      err.Error(),
				}, fmt.Errorf("in-cluster lifecycle observation failed: %w", err)
			}
			return parseLifecycleJSON(data, targetModel)
		}
	}

	data, err = a.kubectlFetch(ctx, a.settings.Namespace)
	if err != nil {
		return domain.WorkerLifecycleSnapshot{
			State:      domain.WorkerLifecycleAbsent,
			ObservedAt: time.Now().UTC(),
			Error:      err.Error(),
		}, fmt.Errorf("kubectl lifecycle observation failed: %w", err)
	}
	return parseLifecycleJSON(data, targetModel)
}

// parseLifecycleJSON decodes a PodList JSON payload and aggregates per-pod counts into
// a single WorkerLifecycleSnapshot state.
func parseLifecycleJSON(data []byte, modelName string) (domain.WorkerLifecycleSnapshot, error) {
	var podList k8sPodList
	if err := json.Unmarshal(data, &podList); err != nil {
		return domain.WorkerLifecycleSnapshot{
			ObservedAt: time.Now().UTC(),
			Error:      err.Error(),
		}, fmt.Errorf("failed to unmarshal pod list: %w", err)
	}

	snap := domain.WorkerLifecycleSnapshot{
		State:      domain.WorkerLifecycleAbsent,
		ObservedAt: time.Now().UTC(),
	}
	for _, item := range podList.Items {
		if item.Metadata.DeletionTimestamp != "" {
			continue
		}
		if !isMatchingWorkerPod(item.Metadata.Name, item.Metadata.Labels, modelName) {
			continue
		}
		snap.TotalCount++
		switch {
		case item.Status.Phase == "Running" && item.Status.PodIP != "" && hasPodReadyCondition(item.Status.Conditions):
			snap.ReadyCount++
		case isPodFailed(item):
			snap.FailedCount++
		case item.Status.Phase == "Running":
			snap.ModelLoadingCount++
		default:
			snap.ProvisioningCount++
		}
	}

	// Lifecycle state priority cascade: ready > model_loading > provisioning > failed > absent.
	switch {
	case snap.ReadyCount > 0:
		snap.State = domain.WorkerLifecycleReady
	case snap.ModelLoadingCount > 0:
		snap.State = domain.WorkerLifecycleModelLoading
	case snap.ProvisioningCount > 0:
		snap.State = domain.WorkerLifecycleProvisioning
	case snap.FailedCount > 0:
		snap.State = domain.WorkerLifecycleFailed
	default:
		snap.State = domain.WorkerLifecycleAbsent
	}
	return snap, nil
}

// isPodFailed reports whether a pod is in Failed phase or has a container stuck in a
// terminal/backoff error waiting reason or non-zero exit code.
func isPodFailed(item k8sPodItem) bool {
	if item.Status.Phase == "Failed" {
		return true
	}
	for _, cs := range item.Status.ContainerStatuses {
		if cs.State.Waiting != nil {
			switch cs.State.Waiting.Reason {
			case "CrashLoopBackOff", "ErrImagePull", "ImagePullBackOff", "CreateContainerConfigError":
				return true
			}
		}
		if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
			return true
		}
	}
	return false
}

// hasPodReadyCondition reports whether conditions includes Ready=True.
func hasPodReadyCondition(conditions []k8sPodCondition) bool {
	for _, cond := range conditions {
		if cond.Type == "Ready" && cond.Status == "True" {
			return true
		}
	}
	return false
}

// isMatchingWorkerPod verifies via explicit workload and model labels that a pod is a
// worker serving modelName, rejecting non-worker control-plane pods and similarly named models.
func isMatchingWorkerPod(podName string, labels map[string]string, modelName string) bool {
	if len(labels) == 0 || modelName == "" {
		return false
	}

	// Exclude control-plane, router-scheduler, and EPP pods explicitly.
	appComp := labels["app.kubernetes.io/component"]
	kserveComp := labels["kserve.io/component"]
	if appComp == "llminferenceservice-router-scheduler" ||
		kserveComp == "router-scheduler" ||
		labels["app.kubernetes.io/name"] == "oscar-inferencemesh-epp" ||
		labels["app.kubernetes.io/part-of"] == "oscar-inferencemesh" ||
		strings.Contains(podName, "router-scheduler") {
		return false
	}

	// If a workload component label is present, require it to denote an inference worker.
	if kserveComp != "" && kserveComp != "workload" && kserveComp != "predictor" {
		return false
	}
	if appComp != "" &&
		appComp != "llminferenceservice-workload" &&
		appComp != "workload" &&
		appComp != "predictor" {
		return false
	}

	// Match model identity strictly by explicit label equality (never pod-name substrings).
	modelLabels := []string{
		"app.kubernetes.io/name",
		"serving.kserve.io/inferenceservice",
		"model",
		"oscar-app",
	}
	for _, key := range modelLabels {
		if labels[key] == modelName {
			return true
		}
	}
	return false
}
