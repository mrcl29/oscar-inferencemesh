// Package k8s implements the Kubernetes endpoint discovery adapter for the EPP.
package k8s

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

const (
	serviceAccountTokenPath = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	serviceAccountCAPath    = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
)

// EndpointDiscoveryAdapter discovers ready vLLM worker pods in the Kubernetes cluster.
type EndpointDiscoveryAdapter struct {
	settings       config.Settings
	readToken      func() ([]byte, error)
	readCACert     func() ([]byte, error)
	inClusterFetch func(ctx context.Context, url, token string) ([]byte, error)
	kubectlFetch   func(ctx context.Context, namespace string) ([]byte, error)
}

// NewEndpointDiscoveryAdapter creates a new Kubernetes EndpointDiscoveryAdapter.
func NewEndpointDiscoveryAdapter(settings config.Settings) *EndpointDiscoveryAdapter {
	adapter := &EndpointDiscoveryAdapter{
		settings: settings,
		readToken: func() ([]byte, error) {
			return os.ReadFile(serviceAccountTokenPath)
		},
		readCACert: func() ([]byte, error) {
			return os.ReadFile(serviceAccountCAPath)
		},
	}
	adapter.inClusterFetch = adapter.defaultInClusterFetch
	adapter.kubectlFetch = adapter.defaultKubectlFetch
	return adapter
}

type k8sPodList struct {
	Items []k8sPodItem `json:"items"`
}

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

	// 1. If running inside a Kubernetes Pod, query the API server using the mounted ServiceAccount token.
	if tokenBytes, err := a.readToken(); err == nil {
		token := strings.TrimSpace(string(tokenBytes))
		if token != "" {
			url := fmt.Sprintf("https://kubernetes.default.svc/api/v1/namespaces/%s/pods", a.settings.Namespace)
			data, err := a.inClusterFetch(ctx, url, token)
			if err != nil {
				return nil, fmt.Errorf("in-cluster pod discovery failed: %w", err)
			}
			return a.parsePodsJSON(data, targetModel)
		}
	}

	// 2. Otherwise (host/developer machine), query via kubectl.
	data, err := a.kubectlFetch(ctx, a.settings.Namespace)
	if err != nil {
		return nil, fmt.Errorf("kubectl pod discovery failed: %w", err)
	}
	return a.parsePodsJSON(data, targetModel)
}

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

func (a *EndpointDiscoveryAdapter) defaultInClusterFetch(
	ctx context.Context,
	url, token string,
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
	tlsCfg, err := buildInClusterTLSConfig(caBytes)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	tr := &http.Transport{
		TLSClientConfig: tlsCfg,
	}
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("kubernetes API returned HTTP %d", resp.StatusCode)
	}

	return io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
}

func (a *EndpointDiscoveryAdapter) defaultKubectlFetch(
	ctx context.Context,
	namespace string,
) ([]byte, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(
		cmdCtx,
		"kubectl",
		"get",
		"pods",
		"-n",
		namespace,
		"-o",
		"json",
	)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return out, nil
}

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

		endpoints = append(endpoints, domain.WorkerEndpoint{
			Name:      item.Metadata.Name,
			Address:   item.Status.PodIP,
			Port:      a.settings.DefaultBackendPort,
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
	if tokenBytes, readErr := a.readToken(); readErr == nil {
		token := strings.TrimSpace(string(tokenBytes))
		if token != "" {
			url := fmt.Sprintf("https://kubernetes.default.svc/api/v1/namespaces/%s/pods", a.settings.Namespace)
			data, err = a.inClusterFetch(ctx, url, token)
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
