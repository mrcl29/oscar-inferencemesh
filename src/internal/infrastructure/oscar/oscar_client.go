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
	// defaultRequestTimeout bounds mutating/service-level OSCAR REST requests.
	defaultRequestTimeout = 10 * time.Second
	// defaultInfoTimeout bounds read-only discovery/health OSCAR REST requests.
	defaultInfoTimeout = 5 * time.Second
	// maxResponseBodyBytes caps the response body read from OSCAR REST calls.
	maxResponseBodyBytes = 2 * 1024 * 1024
	// maxErrorBodyBytes truncates error response snippets included in returned errors.
	maxErrorBodyBytes = 512
	// adapterModeREST identifies a healthy OSCAR REST connection.
	adapterModeREST = "oscar-rest"
	// adapterModeRESTErr identifies an OSCAR REST connectivity or decode failure.
	adapterModeRESTErr = "oscar-rest-error"
	// adapterModeMismatch identifies a remote cluster_id mismatch against configuration.
	adapterModeMismatch = "oscar-rest-cluster-mismatch"
	// annotationBaseMinScale stores the user's original min_scale while the autoscaler overrides it.
	annotationBaseMinScale = "oscar-inferencemesh.io/base-min-scale"
	// annotationLastAppliedMinScale records the last min_scale written by the autoscaler so
	// external user edits to min_scale are detected instead of clobbered.
	annotationLastAppliedMinScale = "oscar-inferencemesh.io/last-applied-min-scale"
)

// ControlPlaneAdapter implements domain.OscarClientPort over the OSCAR v4 REST API.
type ControlPlaneAdapter struct {
	settings   config.Settings
	endpoint   string
	httpClient *http.Client
}

// oscarSystemInfo models the JSON payload returned by GET /system/info.
type oscarSystemInfo struct {
	Version           string `json:"version"`
	GitCommit         string `json:"git_commit"`
	Architecture      string `json:"architecture"`
	KubernetesVersion string `json:"kubernetes_version"`
}

// oscarServiceDTO models the summary fields decoded from OSCAR /system/services responses.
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

// applyAuth attaches OSCAR credentials to req. Bearer token takes precedence over Basic auth.
func (a *ControlPlaneAdapter) applyAuth(req *http.Request) {
	if token := strings.TrimSpace(a.settings.OscarAuthToken); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
		return
	}
	if user := a.settings.OscarAuthUser; user != "" {
		req.SetBasicAuth(user, a.settings.OscarAuthPassword)
	}
}

// doJSON executes an authenticated JSON HTTP request against the OSCAR API and returns
// the HTTP status code and capped response bytes.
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

// formatErrorSnippet trims and truncates an HTTP error response body for error messages.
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

	// Fail with cluster mismatch only when expectedCluster is configured, no listed
	// service matches it, and at least one service reports a foreign cluster_id.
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
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("failed to decode raw OSCAR service %q: %w", trimmed, err)
	}

	expectedCluster := strings.TrimSpace(a.settings.OscarClusterID)
	actualCluster := strings.TrimSpace(svc.ClusterID)
	if expectedCluster != "" && actualCluster != "" && actualCluster != expectedCluster {
		return nil, fmt.Errorf("oscar cluster mismatch for service %q: expected %q, got %q", trimmed, expectedCluster, actualCluster)
	}
	if actualCluster == "" {
		actualCluster = expectedCluster
	}

	bounds := extractServiceScaleBounds(raw)
	return &domain.OscarServiceSummary{
		Name:                  svc.Name,
		Image:                 defaultString(svc.Image, "unknown"),
		CPU:                   defaultString(svc.CPU, "unknown"),
		Memory:                defaultString(svc.Memory, "unknown"),
		ClusterID:             actualCluster,
		MinReplicas:           bounds.minReplicas,
		MaxReplicas:           bounds.maxReplicas,
		CurrentMinScale:       bounds.currentMinScale,
		ScaleBoundsConfigured: bounds.configured,
		ScaleSource:           bounds.source,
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

	bounds := extractServiceScaleBounds(raw)
	if !bounds.configured || bounds.target == nil {
		return fmt.Errorf("oscar service %q has no min_scale/max_scale configured", serviceName)
	}
	if decision.DesiredReplicas > bounds.maxReplicas {
		return fmt.Errorf("desired_replicas %d exceeds OSCAR max_scale %d for service %q", decision.DesiredReplicas, bounds.maxReplicas, serviceName)
	}
	if decision.DesiredReplicas < bounds.minReplicas {
		return fmt.Errorf("desired_replicas %d is below OSCAR min_scale %d for service %q", decision.DesiredReplicas, bounds.minReplicas, serviceName)
	}

	changed := updateMinScaleAndAnnotations(raw, bounds.target, decision.DesiredReplicas, bounds.minReplicas)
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

// parsedScaleBounds holds the resolved scaling target map and effective min/max bounds
// extracted from an OSCAR service JSON document.
type parsedScaleBounds struct {
	target          map[string]any
	source          string
	minReplicas     int
	maxReplicas     int
	currentMinScale int
	configured      bool
}

// hasScaleKey reports whether m explicitly defines a non-null min_scale or max_scale.
func hasScaleKey(m map[string]any) bool {
	if m == nil {
		return false
	}
	if v, ok := m["min_scale"]; ok && v != nil {
		return true
	}
	if v, ok := m["max_scale"]; ok && v != nil {
		return true
	}
	return false
}

// hasNonEmptyStringField reports whether m[key] is a non-empty, non-whitespace string.
func hasNonEmptyStringField(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	s, ok := m[key].(string)
	return ok && strings.TrimSpace(s) != ""
}

// hasPositiveScale reports whether m sets min_scale or max_scale to a value greater than zero.
func hasPositiveScale(m map[string]any) bool {
	if m == nil {
		return false
	}
	return toInt(m["min_scale"]) > 0 || toInt(m["max_scale"]) > 0
}

// findScaleTarget locates the sub-object owning min_scale/max_scale inside a raw OSCAR
// service definition, returning the target map, dotted source path, and whether one was found.
func findScaleTarget(raw map[string]any) (map[string]any, string, bool) {
	if raw == nil {
		return nil, "", false
	}

	// 1. Prefer real OSCAR v4 kserve block (min_scale/max_scale live directly under kserve).
	// Ignore an empty "kserve": {} placeholder so it never shadows model_serving/expose/synchronous.
	if ks, ok := raw["kserve"].(map[string]any); ok {
		if hasScaleKey(ks) {
			return ks, "kserve", true
		}
		if llm, ok := ks["llm_inference"].(map[string]any); ok && hasScaleKey(llm) {
			return llm, "kserve.llm_inference", true
		}
		if inf, ok := ks["inference"].(map[string]any); ok && hasScaleKey(inf) {
			return inf, "kserve.inference", true
		}
		if hasNonEmptyStringField(ks, "type") || hasNonEmptyStringField(ks, "storage_uri") {
			return ks, "kserve", true
		}
	}

	// 2. Legacy model_serving block compatibility.
	if ms, ok := raw["model_serving"].(map[string]any); ok {
		if llm, ok := ms["llm_inference"].(map[string]any); ok && hasScaleKey(llm) {
			return llm, "model_serving.llm_inference", true
		}
		if inf, ok := ms["inference"].(map[string]any); ok && hasScaleKey(inf) {
			return inf, "model_serving.inference", true
		}
	}

	// 3. expose vs synchronous (avoid treating OSCAR's always-present 0/0 defaults as configured bounds).
	expose, hasExpose := raw["expose"].(map[string]any)
	syncMap, hasSync := raw["synchronous"].(map[string]any)
	if hasExpose && hasPositiveScale(expose) {
		return expose, "expose", true
	}
	if hasSync && hasPositiveScale(syncMap) {
		return syncMap, "synchronous", true
	}
	if hasExpose && hasScaleKey(expose) && !hasSync {
		return expose, "expose", true
	}
	if hasSync && hasScaleKey(syncMap) && !hasExpose {
		return syncMap, "synchronous", true
	}

	return nil, "", false
}

// parseNonNegIntAnnotation parses a non-negative integer string from annotations[key].
func parseNonNegIntAnnotation(annotations map[string]any, key string) (int, bool) {
	if annotations == nil {
		return 0, false
	}
	val, exists := annotations[key]
	if !exists || val == nil {
		return 0, false
	}
	var str string
	switch v := val.(type) {
	case string:
		str = strings.TrimSpace(v)
	default:
		return 0, false
	}
	if str == "" {
		return 0, false
	}
	parsed, err := strconv.Atoi(str)
	if err != nil || parsed < 0 {
		return 0, false
	}
	return parsed, true
}

// extractServiceScaleBounds resolves the effective min/max replica bounds for a raw
// OSCAR service definition, honoring implicit defaults and autoscaler tracking annotations.
func extractServiceScaleBounds(raw map[string]any) parsedScaleBounds {
	target, source, ok := findScaleTarget(raw)
	if !ok {
		return parsedScaleBounds{}
	}

	minVal, minExists := target["min_scale"]
	hasMin := minExists && minVal != nil
	maxVal, maxExists := target["max_scale"]
	hasMax := maxExists && maxVal != nil

	curMin := toInt(target["min_scale"])
	if curMin < 0 {
		curMin = 0
	}
	// OSCAR treats kserve llm_inference services without explicit min_scale/max_scale as 1/1.
	if source == "kserve" && !hasMin && !hasMax {
		if t, _ := target["type"].(string); strings.EqualFold(strings.TrimSpace(t), "llm_inference") {
			curMin = 1
		}
	}

	// Recover the user's original floor from annotations only when min_scale still matches
	// last-applied-min-scale, preserving manual out-of-band min_scale changes.
	effectiveMin := curMin
	if annotations, ok := raw["annotations"].(map[string]any); ok {
		baseMin, hasBase := parseNonNegIntAnnotation(annotations, annotationBaseMinScale)
		lastAppliedMin, hasLast := parseNonNegIntAnnotation(annotations, annotationLastAppliedMinScale)
		if hasBase && hasLast && curMin == lastAppliedMin {
			effectiveMin = baseMin
		}
	}

	effectiveMax := effectiveMin
	if hasMax {
		effectiveMax = toInt(target["max_scale"])
		if effectiveMax < 0 {
			effectiveMax = 0
		}
	} else if source == "kserve" {
		effectiveMax = 1
		if effectiveMin > effectiveMax {
			effectiveMax = effectiveMin
		}
	}
	if effectiveMin > effectiveMax {
		effectiveMin = effectiveMax
	}

	return parsedScaleBounds{
		target:          target,
		source:          source,
		minReplicas:     effectiveMin,
		maxReplicas:     effectiveMax,
		currentMinScale: curMin,
		configured:      true,
	}
}

// updateMinScaleAndAnnotations mutates target["min_scale"] to desired and keeps the
// base-min-scale / last-applied-min-scale annotations in sync. It returns true when raw changed.
func updateMinScaleAndAnnotations(raw, target map[string]any, desired, baseMin int) bool {
	curMin := toInt(target["min_scale"])
	minVal, hasMinKey := target["min_scale"]
	changed := !hasMinKey || minVal == nil || curMin != desired

	annotations, hasAnnMap := raw["annotations"].(map[string]any)

	if desired == baseMin {
		// Returning to the user's base floor clears autoscaler tracking annotations.
		if hasAnnMap && annotations != nil {
			if _, exists := annotations[annotationBaseMinScale]; exists {
				delete(annotations, annotationBaseMinScale)
				changed = true
			}
			if _, exists := annotations[annotationLastAppliedMinScale]; exists {
				delete(annotations, annotationLastAppliedMinScale)
				changed = true
			}
		}
	} else {
		// Scaling away from baseMin records both the original floor and our applied value.
		baseStr := strconv.Itoa(baseMin)
		desiredStr := strconv.Itoa(desired)
		if !hasAnnMap || annotations == nil {
			annotations = map[string]any{}
			raw["annotations"] = annotations
		}
		curBase, _ := annotations[annotationBaseMinScale].(string)
		curLast, _ := annotations[annotationLastAppliedMinScale].(string)
		if curBase != baseStr || curLast != desiredStr {
			annotations[annotationBaseMinScale] = baseStr
			annotations[annotationLastAppliedMinScale] = desiredStr
			changed = true
		}
	}

	if changed {
		target["min_scale"] = desired
	}
	return changed
}

// toInt converts loosely typed JSON numbers or numeric strings to int, returning 0 on mismatch.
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

// defaultString returns fallback when val is empty or whitespace-only.
func defaultString(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}
