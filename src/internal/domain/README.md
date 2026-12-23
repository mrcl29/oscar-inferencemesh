# EPP Domain Layer (`src/internal/domain`)

This package contains the pure domain models and Hexagonal Architecture port interfaces for the Endpoint Picker (EPP) and OSCAR autoscaler. It has zero external dependencies.

## Files

| File                                                                                        | Type      | Description                                                                                                                                                          |
| :------------------------------------------------------------------------------------------ | :-------- | :------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`models.go`](models.go) | Go Source | Core domain entities and value objects (`WorkerEndpoint` with `ClusterID`/`Key()`, `FederatedDiscoveryResult`, `ClusterDiscoveryStatus`, `EndpointMetrics`, `InferenceRequestContext`, `RoutingDecision`, `ScalingDecision`, `OscarClusterStatus`). |
| [`ports.go`](ports.go)   | Go Source | Hexagonal interface contracts (`EndpointDiscoveryPort`, `FederatedDiscoveryPort`, `WorkerLifecycleObserverPort`, `MetricsCollectorPort`, `EndpointSelectorPort`, `AutoscalerPolicyPort`, `OscarClientPort`).                  |
