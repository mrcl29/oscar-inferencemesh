// Package domain defines the Hexagonal Architecture ports (interfaces) that
// decouple the core application orchestrators from external infrastructure adapters.
package domain

import "context"

// EndpointDiscoveryPort discovers active vLLM worker endpoints in the Kubernetes cluster.
type EndpointDiscoveryPort interface {
	// ListEndpoints returns worker endpoints matching modelName.
	ListEndpoints(ctx context.Context, modelName string) ([]WorkerEndpoint, error)
}

// ConnectedModelDiscoveryPort discovers distinct LLM model names currently
// connected to Envoy Gateway / InferencePool routes in the cluster.
type ConnectedModelDiscoveryPort interface {
	// ListConnectedModels returns the deduplicated model names attached to Gateway routes.
	ListConnectedModels(ctx context.Context) ([]string, error)
}

// WorkloadScalerPort scales the live inference workload (for example, a KServe
// LLMInferenceService) to a desired replica count within OSCAR's live scale bounds.
type WorkloadScalerPort interface {
	// ScaleWorkload updates the target workload for serviceName to desiredReplicas.
	ScaleWorkload(ctx context.Context, serviceName string, desiredReplicas int) error
}

// FederatedDiscoveryPort is an optional extension of EndpointDiscoveryPort that exposes
// per-cluster partial-failure outcomes alongside discovered ready endpoints.
type FederatedDiscoveryPort interface {
	// DiscoverFederated queries all configured clusters and returns aggregated endpoints
	// along with per-cluster health statuses.
	DiscoverFederated(ctx context.Context, modelName string) (FederatedDiscoveryResult, error)
}

// WorkerLifecycleObserverPort is an optional port for observing absent, provisioning,
// model-loading, ready, and failed worker pods independently of ready routing candidates.
type WorkerLifecycleObserverPort interface {
	// ObserveLifecycle inspects all worker pods for modelName and summarizes their lifecycle counts.
	ObserveLifecycle(ctx context.Context, modelName string) (WorkerLifecycleSnapshot, error)
}

// MetricsCollectorPort scrapes real-time saturation metrics from vLLM worker replicas.
type MetricsCollectorPort interface {
	// CollectAll scrapes telemetry for endpoints and returns metrics keyed by endpoint identity.
	CollectAll(ctx context.Context, endpoints []WorkerEndpoint) map[string]EndpointMetrics
}

// EndpointSelectorPort selects an optimal worker replica for an incoming inference request.
type EndpointSelectorPort interface {
	// SelectEndpoint evaluates endpoints and metrics for reqCtx and returns the chosen routing decision.
	SelectEndpoint(
		reqCtx InferenceRequestContext,
		endpoints []WorkerEndpoint,
		metrics map[string]EndpointMetrics,
	) RoutingDecision
}

// AutoscalerPolicyPort evaluates whether the OSCAR worker pool should scale up or down.
type AutoscalerPolicyPort interface {
	// Evaluate computes a scaling decision for serviceName constrained by bounds.
	Evaluate(
		serviceName string,
		endpoints []WorkerEndpoint,
		metrics map[string]EndpointMetrics,
		bounds ScaleBounds,
	) ScalingDecision
}

// OscarClientPort interacts with the OSCAR serverless platform control plane.
// Note: multi-cluster OSCAR write routing remains future work; discovery and routing federation
// are implemented via FederatedDiscoveryPort and WorkerEndpoint.ClusterID.
type OscarClientPort interface {
	// GetClusterInfo probes connectivity to the configured OSCAR control plane and lists services.
	GetClusterInfo(ctx context.Context) OscarClusterStatus
	// GetService fetches metadata and scale bounds for serviceName.
	// Returns (nil, nil) when the service does not exist (HTTP 404).
	GetService(ctx context.Context, serviceName string) (*OscarServiceSummary, error)
	// ApplyScalingDecision persists a scaling mutation to the OSCAR control plane.
	ApplyScalingDecision(ctx context.Context, decision ScalingDecision) error
}
