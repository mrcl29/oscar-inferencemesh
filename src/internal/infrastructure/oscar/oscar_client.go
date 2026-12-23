// Package oscar implements the native Go REST client adapter for the OSCAR v4 control plane.
package oscar

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

const (
	defaultRequestTimeout = 10 * time.Second
	defaultInfoTimeout    = 5 * time.Second
	maxResponseBodyBytes  = 2 * 1024 * 1024
	maxErrorBodyBytes     = 512
	adapterModeREST       = "oscar-rest"
	adapterModeRESTErr    = "oscar-rest-error"
	adapterModeMismatch   = "oscar-rest-cluster-mismatch"
)

// ControlPlaneAdapter implements domain.OscarClientPort over the OSCAR v4 REST API.
type ControlPlaneAdapter struct {
	settings   config.Settings
	endpoint   string
	httpClient *http.Client
}

type oscarSystemInfo struct {
	Version           string `json:"version"`
	GitCommit         string `json:"git_commit"`
	Architecture      string `json:"architecture"`
	KubernetesVersion string `json:"kubernetes_version"`
}

type oscarServiceDTO struct {
	Name      string `json:"name"`
	ClusterID string `json:"cluster_id"`
	Image     string `json:"image"`
	CPU       string `json:"cpu"`
	Memory    string `json:"memory"`
}

// NewControlPlaneAdapter creates a new OSCAR REST ControlPlaneAdapter configured from settings.
func NewControlPlaneAdapter(settings config.Settings) *ControlPlaneAdapter {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: !settings.OscarVerifySSL, // #nosec G402 -- explicitly controlled by OSCAR_VERIFY_SSL
	}
	client := &http.Client{
		Timeout:   defaultRequestTimeout,
		Transport: transport,
	}
	return NewControlPlaneAdapterWithHTTPClient(settings, client)
}

// NewControlPlaneAdapterWithHTTPClient creates a ControlPlaneAdapter with an injected HTTP client.
func NewControlPlaneAdapterWithHTTPClient(settings config.Settings, client *http.Client) *ControlPlaneAdapter {
	if client == nil {
		client = &http.Client{Timeout: defaultRequestTimeout}
	}
	return &ControlPlaneAdapter{
		settings:   settings,
		endpoint:   strings.TrimRight(strings.TrimSpace(settings.OscarEndpoint), "/"),
		httpClient: client,
	}
}

func (a *ControlPlaneAdapter) applyAuth(req *http.Request) {
	if token := strings.TrimSpace(a.settings.OscarAuthToken); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
		return
	}
	if user := a.settings.OscarAuthUser; user != "" {
		req.SetBasicAuth(user, a.settings.OscarAuthPassword)
	}
}

func (a *ControlPlaneAdapter) doJSON(
	ctx context.Context,
	method string,
	path string,
	timeout time.Duration,
	body any,
) (int, []byte, error) {
	if a.endpoint == "" {
		return 0, nil, errors.New("OSCAR endpoint is not configured")
	}

	reqCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("failed to serialize OSCAR request body: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}

	targetURL := a.endpoint + path
	req, err := http.NewRequestWithContext(reqCtx, method, targetURL, reader)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to build OSCAR request %s %s: %w", method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	a.applyAuth(req)

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("OSCAR %s %s request failed: %w", method, path, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("failed to read OSCAR %s %s response: %w", method, path, err)
	}
	return resp.StatusCode, data, nil
}

func formatErrorSnippet(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if len(trimmed) > maxErrorBodyBytes {
		trimmed = trimmed[:maxErrorBodyBytes]
	}
	return trimmed
}

// GetClusterInfo verifies OSCAR REST connectivity, cluster identity, and lists registered services.
func (a *ControlPlaneAdapter) GetClusterInfo(ctx context.Context) domain.OscarClusterStatus {
	if a.endpoint == "" {
		return domain.OscarClusterStatus{
			Connected:   false,
			ClusterID:   a.settings.OscarClusterID,
			Endpoint:    a.endpoint,
			AdapterMode: adapterModeRESTErr,
			Error:       "OSCAR endpoint is not configured",
		}
	}

	statusCode, infoBody, err := a.doJSON(ctx, http.MethodGet, "/system/info", defaultInfoTimeout, nil)
	if err != nil {
		return domain.OscarClusterStatus{
			Connected:   false,
			ClusterID:   a.settings.OscarClusterID,
			Endpoint:    a.endpoint,
			AdapterMode: adapterModeRESTErr,
			Error:       err.Error(),
		}
	}
	if statusCode != http.StatusOK {
		return domain.OscarClusterStatus{
			Connected:   false,
			ClusterID:   a.settings.OscarClusterID,
			Endpoint:    a.endpoint,
			AdapterMode: adapterModeRESTErr,
			Error:       fmt.Sprintf("GET /system/info returned HTTP %d: %s", statusCode, formatErrorSnippet(infoBody)),
		}
	}

	var info oscarSystemInfo
	if err := json.Unmarshal(infoBody, &info); err != nil || strings.TrimSpace(info.Version) == "" {
		return domain.OscarClusterStatus{
			Connected:   false,
			ClusterID:   a.settings.OscarClusterID,
			Endpoint:    a.endpoint,
			AdapterMode: adapterModeRESTErr,
			Error:       "GET /system/info returned invalid JSON or missing version",
		}
	}

	svcStatus, svcBody, err := a.doJSON(ctx, http.MethodGet, "/system/services", defaultInfoTimeout, nil)
	if err != nil {
		return domain.OscarClusterStatus{
			Connected:   false,
			ClusterID:   a.settings.OscarClusterID,
			Endpoint:    a.endpoint,
			AdapterMode: adapterModeRESTErr,
			Error:       err.Error(),
		}
	}
	if svcStatus != http.StatusOK {
		return domain.OscarClusterStatus{
			Connected:   false,
			ClusterID:   a.settings.OscarClusterID,
			Endpoint:    a.endpoint,
			AdapterMode: adapterModeRESTErr,
			Error:       fmt.Sprintf("GET /system/services returned HTTP %d: %s", svcStatus, formatErrorSnippet(svcBody)),
		}
	}

	var services []oscarServiceDTO
	if err := json.Unmarshal(svcBody, &services); err != nil {
		return domain.OscarClusterStatus{
			Connected:   false,
			ClusterID:   a.settings.OscarClusterID,
			Endpoint:    a.endpoint,
			AdapterMode: adapterModeRESTErr,
			Error:       fmt.Sprintf("failed to decode /system/services: %v", err),
		}
	}

	var rows []string
	matchedConfigured := false
	seenForeign := ""
	expectedCluster := strings.TrimSpace(a.settings.OscarClusterID)
	for _, svc := range services {
		cid := strings.TrimSpace(svc.ClusterID)
		if expectedCluster != "" && cid != "" {
			if cid == expectedCluster {
				matchedConfigured = true
			} else if seenForeign == "" {
				seenForeign = cid
			}
		}
		rows = append(rows, strings.TrimSpace(fmt.Sprintf("%s %s %s %s", svc.Name, svc.Image, svc.CPU, svc.Memory)))
	}

	if expectedCluster != "" && !matchedConfigured && seenForeign != "" {
		return domain.OscarClusterStatus{
			Connected:   false,
			ClusterID:   a.settings.OscarClusterID,
			Endpoint:    a.endpoint,
			AdapterMode: adapterModeMismatch,
			Error:       fmt.Sprintf("configured cluster_id %q does not match remote OSCAR services (found %q)", expectedCluster, seenForeign),
		}
	}

	return domain.OscarClusterStatus{
		Connected:       true,
		ClusterID:       a.settings.OscarClusterID,
		Endpoint:        a.endpoint,
		AdapterMode:     adapterModeREST,
		RawServiceTable: rows,
	}
}

// GetService fetches serviceName from OSCAR and verifies its cluster identity.
// Returns (nil, nil) when OSCAR responds with HTTP 404.
func (a *ControlPlaneAdapter) GetService(
	ctx context.Context,
	serviceName string,
) (*domain.OscarServiceSummary, error) {
	if a.endpoint == "" {
		return nil, errors.New("OSCAR endpoint is not configured")
	}
	trimmed := strings.TrimSpace(serviceName)
	if trimmed == "" {
		return nil, errors.New("service name must not be empty")
	}

	path := "/system/services/" + url.PathEscape(trimmed)
	statusCode, body, err := a.doJSON(ctx, http.MethodGet, path, defaultInfoTimeout, nil)
	if err != nil {
		return nil, err
	}
	if statusCode == http.StatusNotFound {
		return nil, nil
	}
	if statusCode != http.StatusOK {
		return nil, fmt.Errorf("oscar GET service %q failed (HTTP %d): %s", trimmed, statusCode, formatErrorSnippet(body))
	}

	var svc oscarServiceDTO
	if err := json.Unmarshal(body, &svc); err != nil {
		return nil, fmt.Errorf("failed to decode OSCAR service %q: %w", trimmed, err)
	}

	expectedCluster := strings.TrimSpace(a.settings.OscarClusterID)
	actualCluster := strings.TrimSpace(svc.ClusterID)
	if expectedCluster != "" && actualCluster != "" && actualCluster != expectedCluster {
		return nil, fmt.Errorf("oscar cluster mismatch for service %q: expected %q, got %q", trimmed, expectedCluster, actualCluster)
	}
	if actualCluster == "" {
		actualCluster = expectedCluster
	}

	return &domain.OscarServiceSummary{
		Name:      svc.Name,
		Image:     defaultString(svc.Image, "unknown"),
		CPU:       defaultString(svc.CPU, "unknown"),
		Memory:    defaultString(svc.Memory, "unknown"),
		ClusterID: actualCluster,
	}, nil
}

// ApplyScalingDecision applies a scale_up or scale_down decision idempotently via PUT /system/services.
// ScalingActionNoOp returns nil without contacting OSCAR.
func (a *ControlPlaneAdapter) ApplyScalingDecision(
	ctx context.Context,
	decision domain.ScalingDecision,
) error {
	if decision.Action == domain.ScalingActionNoOp {
		return nil
	}
	if decision.Action != domain.ScalingActionScaleUp && decision.Action != domain.ScalingActionScaleDown {
		return fmt.Errorf("unsupported scaling action %q", decision.Action)
	}
	serviceName := strings.TrimSpace(decision.ServiceName)
	if serviceName == "" {
		return errors.New("scaling decision service_name must not be empty")
	}
	if decision.DesiredReplicas < 0 {
		return fmt.Errorf("scaling decision desired_replicas must be non-negative, got %d", decision.DesiredReplicas)
	}
	if a.endpoint == "" {
		return errors.New("OSCAR endpoint is not configured")
	}

	getPath := "/system/services/" + url.PathEscape(serviceName)
	statusCode, body, err := a.doJSON(ctx, http.MethodGet, getPath, defaultRequestTimeout, nil)
	if err != nil {
		return err
	}
	if statusCode != http.StatusOK {
		return fmt.Errorf("oscar GET service %q for scaling failed (HTTP %d): %s", serviceName, statusCode, formatErrorSnippet(body))
	}

	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return fmt.Errorf("failed to decode OSCAR service %q for scaling: %w", serviceName, err)
	}

	expectedCluster := strings.TrimSpace(a.settings.OscarClusterID)
	if cid, ok := raw["cluster_id"].(string); ok {
		actualCluster := strings.TrimSpace(cid)
		if expectedCluster != "" && actualCluster != "" && actualCluster != expectedCluster {
			return fmt.Errorf("oscar cluster mismatch for service %q: expected %q, got %q", serviceName, expectedCluster, actualCluster)
		}
	}

	changed, err := applyDesiredReplicasToServiceMap(raw, decision.DesiredReplicas)
	if err != nil {
		return fmt.Errorf("failed to prepare scaling update for %q: %w", serviceName, err)
	}
	if !changed {
		return nil
	}

	putStatus, putBody, err := a.doJSON(ctx, http.MethodPut, "/system/services", defaultRequestTimeout, raw)
	if err != nil {
		return err
	}
	if putStatus != http.StatusOK && putStatus != http.StatusNoContent {
		return fmt.Errorf("oscar PUT /system/services for %q failed (HTTP %d): %s", serviceName, putStatus, formatErrorSnippet(putBody))
	}
	return nil
}

func applyDesiredReplicasToServiceMap(raw map[string]any, desired int) (bool, error) {
	if raw == nil {
		return false, errors.New("service definition is nil")
	}

	// 1. Prefer KServe model_serving.llm_inference or model_serving.inference if present.
	if ms, ok := raw["model_serving"].(map[string]any); ok {
		if llm, ok := ms["llm_inference"].(map[string]any); ok {
			return updateScaleBounds(llm, desired), nil
		}
		if inf, ok := ms["inference"].(map[string]any); ok {
			return updateScaleBounds(inf, desired), nil
		}
	}

	// 2. Otherwise update expose scaling when already configured.
	if expose, ok := raw["expose"].(map[string]any); ok {
		if toInt(expose["min_scale"]) > 0 || toInt(expose["max_scale"]) > 0 {
			return updateScaleBounds(expose, desired), nil
		}
	}

	// 3. Fallback to synchronous scaling bounds.
	syncMap, ok := raw["synchronous"].(map[string]any)
	if !ok || syncMap == nil {
		syncMap = map[string]any{}
		raw["synchronous"] = syncMap
	}
	return updateScaleBounds(syncMap, desired), nil
}

func updateScaleBounds(target map[string]any, desired int) bool {
	curMin := toInt(target["min_scale"])
	curMax := toInt(target["max_scale"])
	newMax := curMax
	if newMax < desired {
		newMax = desired
	}
	if curMin == desired && curMax == newMax {
		return false
	}
	target["min_scale"] = desired
	target["max_scale"] = newMax
	return true
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		parsed, err := n.Int64()
		if err == nil {
			return int(parsed)
		}
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(n))
		if err == nil {
			return parsed
		}
	}
	return 0
}

func defaultString(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}
