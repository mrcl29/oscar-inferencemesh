package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
)

// llmInferenceServiceVersions lists serving.kserve.io API versions probed in order
// (newest first: v1alpha2 -> v1alpha1) when reading or patching LLMInferenceService CRDs.
var llmInferenceServiceVersions = []string{"v1alpha2", "v1alpha1"}

// KServeWorkloadScaler scales KServe LLMInferenceService CRDs via a surgical
// JSON Merge Patch touching only spec.replicas, leaving baseRefs, router.scheduler,
// template, and labels intact.
type KServeWorkloadScaler struct {
	settings        config.Settings
	apiServerURL    string
	httpClientCache caHTTPClient
	readToken       func() ([]byte, error)
	readCACert      func() ([]byte, error)
	inClusterDo     func(ctx context.Context, method, rawURL, token, contentType string, body []byte) (int, []byte, error)
	runKubectl      func(ctx context.Context, args ...string) ([]byte, error)
}

// NewKServeWorkloadScaler constructs a KServeWorkloadScaler bound to settings.Namespace.
func NewKServeWorkloadScaler(settings config.Settings) *KServeWorkloadScaler {
	scaler := &KServeWorkloadScaler{
		settings:     settings,
		apiServerURL: "https://kubernetes.default.svc",
		readToken: func() ([]byte, error) {
			return os.ReadFile(serviceAccountTokenPath)
		},
		readCACert: func() ([]byte, error) {
			return os.ReadFile(serviceAccountCAPath)
		},
	}
	scaler.inClusterDo = scaler.defaultInClusterDo
	scaler.runKubectl = scaler.defaultRunKubectl
	return scaler
}

// llmInferenceServiceReplicas captures only spec.replicas from an LLMInferenceService JSON body.
type llmInferenceServiceReplicas struct {
	Spec struct {
		Replicas *int `json:"replicas"`
	} `json:"spec"`
}

// ScaleWorkload idempotently sets spec.replicas on the model's KServe LLMInferenceService
// using a surgical merge patch ({"spec":{"replicas":N}}).
func (s *KServeWorkloadScaler) ScaleWorkload(ctx context.Context, serviceName string, desiredReplicas int) error {
	trimmed := strings.TrimSpace(serviceName)
	if trimmed == "" {
		return errors.New("workload service name must not be empty")
	}
	if desiredReplicas < 0 {
		return fmt.Errorf("desired replicas must be non-negative, got %d", desiredReplicas)
	}
	namespace := strings.TrimSpace(s.settings.Namespace)
	if namespace == "" {
		return errors.New("workload namespace must not be empty")
	}

	if s.readToken != nil {
		tokenBytes, err := s.readToken()
		if err != nil {
			if !os.IsNotExist(err) {
				return fmt.Errorf("in-cluster token read failed: %w", err)
			}
		} else {
			token := strings.TrimSpace(string(tokenBytes))
			if token != "" {
				return s.scaleInCluster(ctx, namespace, trimmed, desiredReplicas, token)
			}
		}
	}
	return s.scaleViaKubectl(ctx, namespace, trimmed, desiredReplicas)
}

// scaleInCluster reads and merge-patches spec.replicas over the in-cluster Kubernetes API,
// probing serving.kserve.io v1alpha2 before falling back to v1alpha1 on 404.
func (s *KServeWorkloadScaler) scaleInCluster(
	ctx context.Context,
	namespace string,
	serviceName string,
	desiredReplicas int,
	token string,
) error {
	apiBase := strings.TrimRight(strings.TrimSpace(s.apiServerURL), "/")
	if apiBase == "" {
		apiBase = "https://kubernetes.default.svc"
	}
	escNS := url.PathEscape(namespace)
	escName := url.PathEscape(serviceName)
	patchBody := []byte(fmt.Sprintf(`{"spec":{"replicas":%d}}`, desiredReplicas))

	do := s.inClusterDo
	if do == nil {
		do = s.defaultInClusterDo
	}

	for _, version := range llmInferenceServiceVersions {
		targetURL := fmt.Sprintf("%s/apis/serving.kserve.io/%s/namespaces/%s/llminferenceservices/%s",
			apiBase, version, escNS, escName)

		statusCode, body, err := do(ctx, http.MethodGet, targetURL, token, "", nil)
		if err != nil {
			return fmt.Errorf("LLMInferenceService %s/%s GET (%s) failed: %w", namespace, serviceName, version, err)
		}
		if statusCode == http.StatusNotFound {
			continue
		}
		if statusCode != http.StatusOK {
			return fmt.Errorf("LLMInferenceService %s/%s GET (%s) returned HTTP %d", namespace, serviceName, version, statusCode)
		}

		var current llmInferenceServiceReplicas
		if err := json.Unmarshal(body, &current); err != nil {
			return fmt.Errorf("failed to decode LLMInferenceService %s/%s (%s): %w", namespace, serviceName, version, err)
		}
		// Idempotency guard: skip PATCH only when spec.replicas is explicitly set and already
		// matches desiredReplicas. A nil pointer must still be patched so explicit replicas are persisted.
		if current.Spec.Replicas != nil && *current.Spec.Replicas == desiredReplicas {
			return nil
		}

		patchStatus, _, err := do(ctx, http.MethodPatch, targetURL, token, "application/merge-patch+json", patchBody)
		if err != nil {
			return fmt.Errorf("LLMInferenceService %s/%s PATCH (%s) failed: %w", namespace, serviceName, version, err)
		}
		if patchStatus < 200 || patchStatus >= 300 {
			return fmt.Errorf("LLMInferenceService %s/%s PATCH (%s) returned HTTP %d", namespace, serviceName, version, patchStatus)
		}
		return nil
	}

	return fmt.Errorf("LLMInferenceService %s/%s not found (checked serving.kserve.io v1alpha2, v1alpha1)", namespace, serviceName)
}

// scaleViaKubectl reads and merge-patches spec.replicas via kubectl when running outside a cluster.
func (s *KServeWorkloadScaler) scaleViaKubectl(
	ctx context.Context,
	namespace string,
	serviceName string,
	desiredReplicas int,
) error {
	run := s.runKubectl
	if run == nil {
		run = s.defaultRunKubectl
	}

	getOut, err := run(ctx, "get", "llminferenceservice", serviceName, "-n", namespace, "-o", "json")
	if err != nil {
		return fmt.Errorf("kubectl get LLMInferenceService %s/%s failed: %w", namespace, serviceName, err)
	}

	var current llmInferenceServiceReplicas
	if err := json.Unmarshal(getOut, &current); err != nil {
		return fmt.Errorf("failed to decode LLMInferenceService %s/%s: %w", namespace, serviceName, err)
	}
	// Idempotency guard: skip patch only when spec.replicas is explicitly set and already
	// matches desiredReplicas. A nil pointer must still be patched so explicit replicas are persisted.
	if current.Spec.Replicas != nil && *current.Spec.Replicas == desiredReplicas {
		return nil
	}

	patch := fmt.Sprintf(`{"spec":{"replicas":%d}}`, desiredReplicas)
	if _, err := run(ctx, "patch", "llminferenceservice", serviceName, "-n", namespace, "--type=merge", "-p", patch); err != nil {
		return fmt.Errorf("kubectl patch LLMInferenceService %s/%s failed: %w", namespace, serviceName, err)
	}
	return nil
}

// defaultInClusterDo executes a Bearer-authenticated HTTPS request against the Kubernetes
// API server using the pod's mounted service-account CA certificate.
func (s *KServeWorkloadScaler) defaultInClusterDo(
	ctx context.Context,
	method string,
	rawURL string,
	token string,
	contentType string,
	body []byte,
) (int, []byte, error) {
	readCA := s.readCACert
	if readCA == nil {
		readCA = func() ([]byte, error) {
			return os.ReadFile(serviceAccountCAPath)
		}
	}
	caBytes, err := readCA()
	if err != nil {
		return 0, nil, fmt.Errorf("read kubernetes service-account CA: %w", err)
	}
	client, err := s.httpClientCache.get(caBytes, 5*time.Second)
	if err != nil {
		return 0, nil, err
	}

	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, nil, nil
	}
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, respBody, nil
}

// defaultRunKubectl executes kubectl with a 5s timeout and surfaces stderr on failure.
func (s *KServeWorkloadScaler) defaultRunKubectl(ctx context.Context, args ...string) ([]byte, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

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
