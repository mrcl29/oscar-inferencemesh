# Application Lifecycle & Controller Status

Phase 4 (`FG-05`, `FG-07`) has been implemented in this package:

- [`autoscaler_service.go`](autoscaler_service.go): `ActiveAutoscalerPolicy` (thresholds, hysteresis, live OSCAR `[min_scale, max_scale]` bounds with floor/ceiling guards, cooldowns, stale/missing telemetry guard), `NoOpAutoscalerPolicy` baseline, and error-surfacing `AutoscalerOrchestrator` with lifecycle suppression.
- [`worker_lifecycle.go`](worker_lifecycle.go): `ColdStartCoordinator` coalescing concurrent cold-start demand into a single provisioning action with retry bounds and cooldown.
- [`reconciliation_controller.go`](reconciliation_controller.go): `ReconciliationController` driving `ReconcileOnce` autonomously on a bounded interval with clean context cancellation.
- [`autoscaler_service_test.go`](autoscaler_service_test.go): unit tests covering thresholds, bounds, cooldown, stale telemetry, error surfacing, provisioning suppression, cold-start coalescing, and autonomous controller shutdown.

See the root [`TODO.md`](../../../TODO.md) for remaining roadmap items (Phases 5–7).
