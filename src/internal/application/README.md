# EPP Application Layer (`src/internal/application`)

This package implements the core use-case orchestrators and decision policies for request routing (`PassThroughSelector` and `ActiveSelector`) and OSCAR autoscaling.

## Files

| File                                                                                                                       | Type      | Description                                                                                                                                                            |
| :------------------------------------------------------------------------------------------------------------------------- | :-------- | :--------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`picker_service.go`](picker_service.go) | Go Source | Implements `EndpointPickerService`, `PassThroughSelector`, and `ActiveSelector` (`composite_score` with configurable `CompositeWeights` / `NewActiveSelectorWithWeights`, `least_kv_cache`, `least_queue_depth`, and round-robin fallback), plus cold-start trigger wiring when 0 ready workers exist. Prefix-cache radix affinity (`prefix-cache-scorer`) is intentionally deferred to future work because vLLM `/metrics` exposes only aggregate hit/query counters. |
| [`autoscaler_service.go`](autoscaler_service.go) | Go Source | Implements `AutoscalerOrchestrator`, `ActiveAutoscalerPolicy` (thresholds, hysteresis, cooldowns, stale telemetry guard), and `NoOpAutoscalerPolicy` baseline with explicit discovery/apply error surfacing and lifecycle suppression. |
| [`worker_lifecycle.go`](worker_lifecycle.go) | Go Source | Implements `ColdStartCoordinator` to coalesce concurrent cold-start demand at 0 ready workers into a single provisioning action with cooldown and retry bounds. |
| [`reconciliation_controller.go`](reconciliation_controller.go) | Go Source | Implements `ReconciliationController` running `ReconcileOnce` on a bounded interval independently of HTTP traffic, with clean context cancellation. |
| [`picker_service_test.go`](picker_service_test.go) | Go Test | Unit tests verifying pass-through and active endpoint selection, custom/invalid composite weights, telemetry freshness/validity, deterministic ties, discovery error propagation, and autoscaler no-op. |
| [`autoscaler_service_test.go`](autoscaler_service_test.go) | Go Test | Unit tests verifying active policy scale-up/down, cooldowns, stale telemetry blocking, error surfacing, provisioning suppression, cold-start coalescing, and autonomous controller lifecycle. |
| [`worker_wait_test.go`](worker_wait_test.go) | Go Test | Unit tests verifying bounded `WaitForReadyEndpoints` polling and `503` behavior when no ready workers appear. |
