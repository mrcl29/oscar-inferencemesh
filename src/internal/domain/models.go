// Package domain contains pure domain entities and value objects for the
// OSCAR InferenceMesh Endpoint Picker (EPP). It has zero external dependencies.
package domain

import (
	"strings"
	"time"
)

// RoutingMode defines the strategy used by the EPP to select a target replica.
type RoutingMode string

const (
	// RoutingModePassThrough observes endpoints and metrics without overriding routing.
	RoutingModePassThrough RoutingMode = "pass_through"
	// RoutingModeLeastKVCache selects the replica with the lowest KV-cache saturation.
	RoutingModeLeastKVCache RoutingMode = "least_kv_cache"
	// RoutingModeLeastQueueDepth selects the replica with the shortest waiting queue.
	RoutingModeLeastQueueDepth RoutingMode = "least_queue_depth"
	// RoutingModeCompositeScore combines KV-cache and queue metrics into a weighted score.
	RoutingModeCompositeScore RoutingMode = "composite_score"
)

// ScalingAction represents the lifecycle operation to execute on the OSCAR control plane.
type ScalingAction string

const (
	// ScalingActionNoOp indicates no replica count mutation is required.
	ScalingActionNoOp ScalingAction = "no_op"
	// ScalingActionScaleUp provisions additional elastic worker replicas via OSCAR.
	ScalingActionScaleUp ScalingAction = "scale_up"
	// ScalingActionScaleDown decommissions idle worker replicas via OSCAR.
	ScalingActionScaleDown ScalingAction = "scale_down"
)

// WorkerLifecycleState describes the observed provisioning state of a model worker pool.
type WorkerLifecycleState string

const (
	// WorkerLifecycleAbsent indicates no matching worker pods exist.
	WorkerLifecycleAbsent WorkerLifecycleState = "absent"
	// WorkerLifecycleProvisioning indicates pods exist but are still pending/scheduling.
	WorkerLifecycleProvisioning WorkerLifecycleState = "provisioning"
	// WorkerLifecycleModelLoading indicates pods are running but not yet Ready.
	WorkerLifecycleModelLoading WorkerLifecycleState = "model_loading"
	// WorkerLifecycleReady indicates at least one worker pod is Ready to serve traffic.
	WorkerLifecycleReady WorkerLifecycleState = "ready"
	// WorkerLifecycleFailed indicates matching pods exist only in a failed/crashlooping state.
	WorkerLifecycleFailed WorkerLifecycleState = "failed"
)

// WorkerLifecycleSnapshot summarizes lifecycle counts for matching worker pods of a model.
type WorkerLifecycleSnapshot struct {
	State             WorkerLifecycleState `json:"state"`
	ReadyCount        int                  `json:"ready_count"`
	ProvisioningCount int                  `json:"provisioning_count"`
	ModelLoadingCount int                  `json:"model_loading_count"`
	FailedCount       int                  `json:"failed_count"`
	TotalCount        int                  `json:"total_count"`
	ObservedAt        time.Time            `json:"observed_at"`
	Error             string               `json:"error,omitempty"`
}

// HasPendingCapacity reports whether capacity is currently provisioning or loading.
func (s WorkerLifecycleSnapshot) HasPendingCapacity() bool {
	return s.ProvisioningCount > 0 ||
		s.ModelLoadingCount > 0 ||
		s.State == WorkerLifecycleProvisioning ||
		s.State == WorkerLifecycleModelLoading
}

// WorkerEndpoint represents a discoverable vLLM worker replica in the inference pool.
type WorkerEndpoint struct {
	// ClusterID identifies the owning cluster; empty denotes the local cluster.
	ClusterID string `json:"cluster_id,omitempty"`
	// Name is the pod or endpoint identifier within Namespace.
	Name string `json:"name"`
	// Address is the routable IP or hostname used to reach the worker.
	Address string `json:"address"`
	// Port is the worker's HTTP/OpenAI inference port.
	Port int `json:"port"`
	// Namespace is the Kubernetes namespace containing the worker.
	Namespace string `json:"namespace"`
	// ModelName is the logical LLM model served by this worker.
	ModelName string `json:"model_name"`
	// Ready indicates whether the worker can currently receive inference traffic.
	Ready bool `json:"ready"`
	// Labels holds optional Kubernetes metadata propagated from discovery.
	Labels map[string]string `json:"labels,omitempty"`
}

// Key returns a collision-safe canonical identifier (<clusterID>/<namespace>/<name>)
// for indexing endpoints and metrics across federated clusters.
func (w WorkerEndpoint) Key() string {
	cluster := w.ClusterID
	if cluster == "" {
		cluster = "local"
	}
	ns := w.Namespace
	if ns == "" {
		ns = "default"
	}
	return cluster + "/" + ns + "/" + w.Name
}

// ClusterDiscoveryStatus captures the per-cluster outcome of a federated discovery query.
type ClusterDiscoveryStatus struct {
	ClusterID     string `json:"cluster_id"`
	Healthy       bool   `json:"healthy"`
	EndpointCount int    `json:"endpoint_count"`
	Error         string `json:"error,omitempty"`
}

// FederatedDiscoveryResult holds aggregated ready endpoints alongside per-cluster partial failures.
type FederatedDiscoveryResult struct {
	Endpoints []WorkerEndpoint         `json:"endpoints"`
	Clusters  []ClusterDiscoveryStatus `json:"clusters"`
}

// HasPartialFailure reports whether at least one cluster failed while at least one stayed healthy.
func (r FederatedDiscoveryResult) HasPartialFailure() bool {
	var hasHealthy, hasFailed bool
	for _, c := range r.Clusters {
		if c.Healthy {
			hasHealthy = true
		} else {
			hasFailed = true
		}
	}
	return hasHealthy && hasFailed
}

// AllFailed reports whether every queried cluster failed discovery.
func (r FederatedDiscoveryResult) AllFailed() bool {
	if len(r.Clusters) == 0 {
		return false
	}
	for _, c := range r.Clusters {
		if c.Healthy {
			return false
		}
	}
	return true
}

// FailedClusterSummary joins failed cluster IDs and errors for logging and status reporting.
func (r FederatedDiscoveryResult) FailedClusterSummary() string {
	var parts []string
	for _, c := range r.Clusters {
		if !c.Healthy {
			msg := c.Error
			if msg == "" {
				msg = "unknown discovery error"
			}
			parts = append(parts, c.ClusterID+": "+msg)
		}
	}
	return strings.Join(parts, "; ")
}

// SocketAddress returns the host:port target expected by Envoy routing headers.
func (w WorkerEndpoint) SocketAddress() string {
	addr := w.Address
	if strings.Contains(addr, ":") && !(strings.HasPrefix(addr, "[") && strings.HasSuffix(addr, "]")) {
		addr = "[" + addr + "]"
	}
	return addr + ":" + itoa(w.Port)
}

// EndpointMetrics holds real-time saturation and queue telemetry scraped from a vLLM worker.
type EndpointMetrics struct {
	ClusterID string `json:"cluster_id,omitempty"`
	// EndpointKey holds the canonical WorkerEndpoint.Key used to avoid cross-cluster collisions.
	EndpointKey  string `json:"endpoint_key,omitempty"`
	EndpointName string `json:"endpoint_name"`
	// KVCacheUsagePerc is the fraction of KV cache blocks currently in use (0.0 to 1.0).
	KVCacheUsagePerc float64 `json:"kv_cache_usage_perc"`
	// WaitingRequests is the number of requests queued awaiting scheduling on the worker.
	WaitingRequests int `json:"waiting_requests"`
	// RunningRequests is the number of requests currently executing on the worker.
	RunningRequests int `json:"running_requests"`
	// Reachable reports whether the most recent metrics scrape succeeded.
	Reachable bool `json:"reachable"`
	// ScrapedAt is the timestamp when this metrics snapshot was collected.
	ScrapedAt time.Time `json:"scraped_at"`
}

// InferenceRequestContext holds normalized metadata extracted from an incoming request.
type InferenceRequestContext struct {
	RequestID     string            `json:"request_id"`
	Model         string            `json:"model"`
	PromptPreview string            `json:"prompt_preview,omitempty"`
	Headers       map[string]string `json:"headers,omitempty"`
	ReceivedAt    time.Time         `json:"received_at"`
}

// RoutingDecision represents the result of an endpoint picking evaluation.
type RoutingDecision struct {
	RequestID       string      `json:"request_id"`
	Model           string      `json:"model"`
	Mode            RoutingMode `json:"mode"`
	SelectedCluster string      `json:"selected_cluster,omitempty"`
	// SelectedEndpoint is the chosen host:port target; empty in pass-through or error decisions.
	SelectedEndpoint string `json:"selected_endpoint,omitempty"`
	Reason           string `json:"reason"`
	CandidateCount   int    `json:"candidate_count"`
	// ResponseHeaders contains diagnostic x-oscar-epp-* headers emitted to the caller/Envoy.
	ResponseHeaders map[string]string `json:"response_headers"`
	DecidedAt       time.Time         `json:"decided_at"`
}

// ScalingDecision represents the result of evaluating pool saturation against OSCAR thresholds.
type ScalingDecision struct {
	ServiceName          string        `json:"service_name"`
	Action               ScalingAction `json:"action"`
	CurrentReplicas      int           `json:"current_replicas"`
	DesiredReplicas      int           `json:"desired_replicas"`
	AvgKVCachePerc       float64       `json:"avg_kv_cache_perc"`
	TotalWaitingRequests int           `json:"total_waiting_requests"`
	Reason               string        `json:"reason"`
	// Applied is true only when a non-no-op mutation succeeded against the scaler or OSCAR.
	Applied     bool      `json:"applied,omitempty"`
	Error       string    `json:"error,omitempty"`
	EvaluatedAt time.Time `json:"evaluated_at"`
}

// OscarClusterStatus summarizes connectivity with the OSCAR control plane.
type OscarClusterStatus struct {
	Connected       bool     `json:"connected"`
	ClusterID       string   `json:"cluster_id"`
	Endpoint        string   `json:"endpoint"`
	AdapterMode     string   `json:"adapter_mode"`
	RawServiceTable []string `json:"raw_service_table,omitempty"`
	Error           string   `json:"error,omitempty"`
}

// ScaleBounds holds the live minimum and maximum worker replica bounds reported by OSCAR.
type ScaleBounds struct {
	MinReplicas int `json:"min_replicas"`
	MaxReplicas int `json:"max_replicas"`
	// Configured is true when OSCAR explicitly defines min_scale/max_scale for the service.
	Configured bool `json:"configured,omitempty"`
}

// OscarServiceSummary represents a registered OSCAR service entry.
type OscarServiceSummary struct {
	Name        string `json:"name"`
	Image       string `json:"image"`
	CPU         string `json:"cpu"`
	Memory      string `json:"memory"`
	ClusterID   string `json:"cluster_id"`
	MinReplicas int    `json:"min_replicas"`
	MaxReplicas int    `json:"max_replicas"`
	// CurrentMinScale reflects the live min_scale field if it differs from the configured bound.
	CurrentMinScale       int  `json:"current_min_scale,omitempty"`
	ScaleBoundsConfigured bool `json:"scale_bounds_configured,omitempty"`
	// ScaleSource identifies which OSCAR service schema field supplied the scaling bounds.
	ScaleSource string `json:"scale_source,omitempty"`
}

// ScaleBounds returns the live scaling bounds extracted from the OSCAR service definition.
func (s OscarServiceSummary) ScaleBounds() ScaleBounds {
	return ScaleBounds{
		MinReplicas: s.MinReplicas,
		MaxReplicas: s.MaxReplicas,
		Configured:  s.ScaleBoundsConfigured,
	}
}

// itoa formats v as a base-10 integer without importing strconv so package domain
// stays minimal with zero unnecessary dependencies.
func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	var u uint64
	if neg {
		// Compute magnitude via -(v+1)+1 to avoid signed overflow at math.MinInt.
		u = uint64(-(v + 1)) + 1
	} else {
		u = uint64(v)
	}
	var buf [20]byte
	i := len(buf)
	for u > 0 {
		i--
		buf[i] = byte('0' + u%10)
		u /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
