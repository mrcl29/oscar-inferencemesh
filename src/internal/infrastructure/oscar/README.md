# EPP OSCAR Control Plane Adapter (`src/internal/infrastructure/oscar`)

This package implements `domain.OscarClientPort` using a native Go REST client targeting the **OSCAR v4** control plane API (verified against OSCAR `v4.4.0`, commit `d7053064`).

## Verified REST Contract

- `GET /system/info` — connectivity check and server version validation.
- `GET /system/services` — service listing and cluster identity check (`cluster_id`).
- `GET /system/services/{name}` — service lookup (`404` returns `(nil, nil)`), extracting live `min_scale`/`max_scale` bounds from `kserve` (primary OSCAR v4.4.0 schema, with `min_scale`/`max_scale` directly under `kserve` and OSCAR `omitempty` defaults), legacy `model_serving.llm_inference`/`inference`, `expose`, or `synchronous` (skipping OSCAR's always-present `0/0` `expose`/`synchronous` defaults when both exist without `kserve`), while resolving the user's true floor via `oscar-inferencemesh.io/base-min-scale` and `oscar-inferencemesh.io/last-applied-min-scale` annotations (with automatic hot-reload whenever `min_scale`, `max_scale`, or annotations are changed in OSCAR).
- `PUT /system/services` — idempotent scaling update preserving existing service fields (`token`, `script`, `clusters`, `storage_providers`, `model_serving`, user annotations, etc.). Updates only `min_scale` and tracking annotations inside the live OSCAR `[min_scale, max_scale]` bounds; **never modifies `max_scale`** and fails closed with 0 `PUT`s when bounds are missing or exceeded.

Authentication supports Bearer token (`OSCAR_AUTH_TOKEN`, takes precedence) or HTTP Basic Auth (`OSCAR_AUTH_USER` / `OSCAR_AUTH_PASSWORD`). Credentials are never logged or included in error messages.

## Files

| File                                           | Type      | Description                                                                                                                                                                                                                             |
| :--------------------------------------------- | :-------- | :-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`oscar_client.go`](oscar_client.go)           | Go Source | Native Go HTTP/TLS REST client (`ControlPlaneAdapter`) with explicit cluster binding (`cluster_id`), `OSCAR_VERIFY_SSL` control, bounded timeouts/body limits, and idempotent `ApplyScalingDecision`.                                   |
| [`oscar_client_test.go`](oscar_client_test.go) | Go Test   | `httptest` unit tests covering Basic/Bearer auth precedence, TLS verification (`true`/`false`/custom CA), cluster mismatch detection, `404`/HTTP errors without credential leakage, field preservation, and idempotent scaling retries. |
