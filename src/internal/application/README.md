# EPP Application Layer (`src/internal/application`)

This package implements the core use-case orchestrators and decision policies for request routing (`PassThroughSelector` and `ActiveSelector`) and OSCAR autoscaling.

## Files

| File                                                                                                                       | Type      | Description                                                                                                                                                            |
| :------------------------------------------------------------------------------------------------------------------------- | :-------- | :--------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`picker_service.go`](picker_service.go)           | Go Source | Implements `EndpointPickerService`, `PassThroughSelector`, and `ActiveSelector` (`composite_score` with configurable `CompositeWeights` / `NewActiveSelectorWithWeights`, `least_kv_cache`, `least_queue_depth`, and round-robin fallback). Prefix-cache radix affinity (`prefix-cache-scorer`) is intentionally deferred to future work because vLLM `/metrics` exposes only aggregate hit/query counters. |
| [`autoscaler_service.go`](autoscaler_service.go)   | Go Source | Implements `AutoscalerOrchestrator` and `NoOpAutoscalerPolicy` (aggregates pool KV-cache and queue depth and verifies OSCAR service registration without scaling yet). |
| [`picker_service_test.go`](picker_service_test.go) | Go Test   | Unit tests verifying pass-through and active endpoint selection, custom/invalid composite weights, telemetry freshness/validity, deterministic ties, discovery error propagation, and autoscaler no-op. |
| [`worker_wait_test.go`](worker_wait_test.go)       | Go Test   | Unit tests verifying bounded `WaitForReadyEndpoints` polling and `503` behavior when no ready workers appear. |
