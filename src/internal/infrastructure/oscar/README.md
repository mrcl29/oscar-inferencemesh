# EPP OSCAR Control Plane Adapter (`src/internal/infrastructure/oscar`)

This package implements `domain.OscarClientPort` using a native Go REST client targeting the **OSCAR v4** control plane API (verified against OSCAR `v4.4.0`, commit `d7053064`).

## Verified REST Contract

- `GET /system/info` — connectivity check and server version validation.
- `GET /system/services` — service listing and cluster identity check (`cluster_id`).
- `GET /system/services/{name}` — service lookup (`404` returns `(nil, nil)`).
- `PUT /system/services` — idempotent scaling update preserving existing service fields (`token`, `script`, `clusters`, `storage_providers`, `model_serving`, etc.). Updates `model_serving.llm_inference`/`inference` when present, otherwise `expose`, otherwise `synchronous`.

Authentication supports Bearer token (`OSCAR_AUTH_TOKEN`, takes precedence) or HTTP Basic Auth (`OSCAR_AUTH_USER` / `OSCAR_AUTH_PASSWORD`). Credentials are never logged or included in error messages.

## Files

| File | Type | Description |
| :--- | :--- | :--- |
| [`oscar_client.go`](oscar_client.go) | Go Source | Native Go HTTP/TLS REST client (`ControlPlaneAdapter`) with explicit cluster binding (`cluster_id`), `OSCAR_VERIFY_SSL` control, bounded timeouts/body limits, and idempotent `ApplyScalingDecision`. |
| [`oscar_client_test.go`](oscar_client_test.go) | Go Test | `httptest` unit tests covering Basic/Bearer auth precedence, TLS verification (`true`/`false`/custom CA), cluster mismatch detection, `404`/HTTP errors without credential leakage, field preservation, and idempotent scaling retries. |
