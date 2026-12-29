// Package domain defines the Hexagonal Architecture ports (interfaces) that
// decouple the core application orchestrators from external infrastructure adapters.
package domain

import "context"

// EndpointDiscoveryPort discovers active vLLM worker endpoints in the Kubernetes cluster.
type EndpointDiscoveryPort interface {
	ListEndpoints(ctx context.Context, modelName string) ([]WorkerEndpoint, error)
}

// ConnectedModelDiscoveryPort discovers distinct LLM model names currently
// connected to Envoy Gateway / InferencePool routes in the cluster.
type ConnectedModelDiscoveryPort interface {
	ListConnectedModels(ctx context.Context) ([]string, error)
}

// WorkloadScalerPort scales the live inference workload (for example, a KServe
// LLMInferenceService) to a desired replica count within OSCAR's live scale bounds.
type WorkloadScalerPort interface {
	ScaleWorkload(ctx context.Context, serviceName string, desiredReplicas int) error
}

// FederatedDiscoveryPort is an optional extension of EndpointDiscoveryPort that exposes
// per-cluster partial-failure outcomes alongside discovered ready endpoints.
type FederatedDiscoveryPort interface {
	DiscoverFederated(ctx context.Context, modelName string) (FederatedDiscoveryResult, error)
}

// WorkerLifecycleObserverPort is an optional port for observing absent, provisioning,
// model-loading, ready, and failed worker pods independently of ready routing candidates.
type WorkerLifecycleObserverPort interface {
	ObserveLifecycle(ctx context.Context, modelName string) (WorkerLifecycleSnapshot, error)
}

// MetricsCollectorPort scrapes real-time saturation metrics from vLLM worker replicas.
type MetricsCollectorPort interface {
	CollectAll(ctx context.Context, endpoints []WorkerEndpoint) map[string]EndpointMetrics
}

// EndpointSelectorPort selects an optimal worker replica for an incoming inference request.
type EndpointSelectorPort interface {
	SelectEndpoint(
		reqCtx InferenceRequestContext,
		endpoints []WorkerEndpoint,
		metrics map[string]EndpointMetrics,
	) RoutingDecision
}

// AutoscalerPolicyPort evaluates whether the OSCAR worker pool should scale up or down.
type AutoscalerPolicyPort interface {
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
	GetClusterInfo(ctx context.Context) OscarClusterStatus
	GetService(ctx context.Context, serviceName string) (*OscarServiceSummary, error)
	ApplyScalingDecision(ctx context.Context, decision ScalingDecision) error
}
