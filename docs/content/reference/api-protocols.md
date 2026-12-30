---
title: API & Protocols Reference
description: HTTP server endpoints, gRPC ext_proc TLS+ALPN 6-phase contract, headers and envoy.lb dynamic metadata, 503/cancel behavior, and OSCAR v4 REST API contract.
weight: 40
---

Complete wire-level specification for the EPP HTTP server (`src/internal/infrastructure/extproc/server.go`), gRPC `ext_proc` server (`grpc_server.go`), and OSCAR v4 REST client adapter (`src/internal/infrastructure/oscar/oscar_client.go`).

## EPP HTTP Verification & Probe Endpoints

Bound to `EPP_HTTP_HOST:EPP_HTTP_PORT` (default `0.0.0.0:9091`, `ReadHeaderTimeout: 5s`). Unsupported HTTP methods return `405 Method Not Allowed` with `{"error": "method_not_allowed"}`.

| Method & Path                | Mode                                                           | Status Codes                           | Response Payload                                                                                                                                                                                                        |
| :--------------------------- | :------------------------------------------------------------- | :------------------------------------- | :---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------- | ---------------------------------- |
| `GET /healthz`               | Read-only                                                      | `200`                                  | `{"status":"healthy","mode":"<routing_mode>","model":"<model_or_dynamic>"}`                                                                                                                                             |
| `GET /livez`                 | Read-only                                                      | `200`                                  | `{"status":"alive","mode":"<routing_mode>","model":"<model_or_dynamic>"}`                                                                                                                                               |
| `GET /readyz`                | Read-only                                                      | `200` (gRPC ready) / `503` (not ready) | `{"status":"ready                                                                                                                                                                                                       | not_ready","grpc_ready":true | false,"mode":"...","model":"..."}` |
| `GET /verify`                | Read-only                                                      | `200`                                  | `VerificationReport` JSON (`component`, `status` [`ok`/`degraded`/`error`], `mode`, `config` with secrets redacted, `picker`, `autoscaler`, `latest_reconciliation`). Does **not** trigger mutations or reconciliation. |
| `POST /v1/ext_proc/simulate` | Mutating (updates picker history/metrics/cold-start callbacks) | `200`                                  | Runs `SimulateRequestPayload` (max `64 KiB` body) through `EndpointPickerService.ProcessRequest`. Returns `RoutingDecision` JSON and sets `decision.ResponseHeaders` as HTTP response headers.                          |
| `POST /pick`                 | Mutating (alias of `/v1/ext_proc/simulate`)                    | `200`                                  | Identical to `POST /v1/ext_proc/simulate`.                                                                                                                                                                              |

### `SimulateRequestPayload` Schema

```json
{
  "request_id": "sim-123456",
  "model": "qwen2-5-05b-instruct",
  "prompt": "Ping verification prompt",
  "headers": { "x-ai-eg-model": "qwen2-5-05b-instruct" }
}
```

Empty `request_id` generates `sim-<unix_nano%1000000>`; empty `model` falls back to `settings.ModelName`; `prompt` is truncated to `80` bytes.

---

## EPP gRPC `ext_proc` Server Contract

Implements `envoy.service.ext_proc.v3.ExternalProcessor/Process` (bidirectional streaming) on `:EPP_GRPC_PORT` (default `:9002`).

### Transport Security (TLS + ALPN)

Envoy Gateway's `InferencePool` reconciler configures `UpstreamTlsContext` on the endpoint picker cluster. `StartGrpcServer` generates an in-memory self-signed ECDSA P-256 certificate valid for 365 days (`NotBefore: -1h`) with:

- **TLS min version:** `TLS 1.2`
- **ALPN `NextProtos`:** `["h2"]`
- **SAN DNS names:** `oscar-inferencemesh-epp`, `oscar-inferencemesh-epp.<ns>`, `oscar-inferencemesh-epp.<ns>.svc`, `oscar-inferencemesh-epp.<ns>.svc.cluster.local`, `localhost`
- **SAN IPs:** `127.0.0.1`, `::1`

### All 6 Bidirectional Stream Phases

| #   | `ProcessingRequest` Phase | EPP Action                                                                                                                                                     | Response                                                                                                                |
| :-- | :------------------------ | :------------------------------------------------------------------------------------------------------------------------------------------------------------- | :---------------------------------------------------------------------------------------------------------------------- |
| 1   | `RequestHeaders`          | Extracts `x-request-id`, `x-ai-eg-model` (fallback `x-model-name`, then `settings.ModelName`). Calls `picker.ProcessRequest`. Checks `ctx.Err()` cancellation. | `ImmediateResponse` (`503`) on error/no workers; otherwise `HeadersResponse` with `HeaderMutation` + `DynamicMetadata`. |
| 2   | `RequestBody`             | Streams body unchanged (`BodyMutation_StreamedResponse`).                                                                                                      | `BodyResponse` echoing `body` and `end_of_stream`.                                                                      |
| 3   | `RequestTrailers`         | Pass-through.                                                                                                                                                  | Empty `TrailersResponse`.                                                                                               |
| 4   | `ResponseHeaders`         | Copies only `x-oscar-epp-*` headers from `lastDecision.ResponseHeaders` (explicitly excluding `x-gateway-destination-endpoint`).                               | `HeadersResponse` with `OVERWRITE_IF_EXISTS_OR_ADD`.                                                                    |
| 5   | `ResponseBody`            | Streams body unchanged (`BodyMutation_StreamedResponse`).                                                                                                      | `BodyResponse` echoing `body` and `end_of_stream`.                                                                      |
| 6   | `ResponseTrailers`        | Pass-through.                                                                                                                                                  | Empty `TrailersResponse`.                                                                                               |

Unsupported phases return an error and close the stream.

### Headers & `envoy.lb` Dynamic Metadata

On `RequestHeaders`:

| Key                              | Location                                       | Value / Behavior                                                                                                                          |
| :------------------------------- | :--------------------------------------------- | :---------------------------------------------------------------------------------------------------------------------------------------- |
| `x-gateway-destination-endpoint` | Request header + `DynamicMetadata["envoy.lb"]` | `<ip>:<port>` of selected worker. **Removed** (`RemoveHeaders`) if no destination is selected so callers cannot spoof upstream selection. |
| `x-oscar-epp-mode`               | Request & Response header                      | `pass_through`, `composite_score`, `least_kv_cache`, or `least_queue_depth`.                                                              |
| `x-oscar-epp-verified`           | Request & Response header                      | `"true"` when routed, `"false"` on failure/no workers.                                                                                    |
| `x-oscar-epp-request-id`         | Request & Response header                      | Caller's `x-request-id` or generated `extproc-<unix_nano%1000000>`.                                                                       |
| `x-oscar-epp-candidates`         | Request & Response header                      | Count of ready candidate endpoints.                                                                                                       |
| `x-oscar-epp-observed-target`    | Request & Response header                      | Selected socket address (or default backend FQDN in `pass_through`).                                                                      |
| `x-oscar-epp-selected-worker`    | Request & Response header                      | Selected Pod name (active modes).                                                                                                         |
| `x-oscar-epp-selected-endpoint`  | Request & Response header                      | Selected `<ip>:<port>` (active modes).                                                                                                    |
| `x-oscar-epp-selected-cluster`   | Request & Response header                      | Emitted when `selected.ClusterID` is non-empty (federated routing).                                                                       |
| `x-oscar-epp-telemetry`          | Request & Response header                      | `"fresh"` or `"fallback_rr"` (active modes).                                                                                              |

### `503` ImmediateResponse & Context Cancellation

- If `ctx.Err() != nil` after `picker.ProcessRequest`, `processRequestHeaders` returns `nil` and the stream immediately returns `ctx.Err()` without sending a stale response.
- **`decision.Reason == "no_ready_workers"`:** returns `ImmediateResponse` HTTP **`503`** with body `no ready inference workers available`.
- **`strings.HasPrefix(decision.Reason, "discovery_error:")`:** returns `ImmediateResponse` HTTP **`503`** with body `inference endpoint discovery failed`.

---

## OSCAR v4 REST Control Plane Contract

Implemented in `src/internal/infrastructure/oscar/oscar_client.go`.

### Authentication Precedence & TLS

1. **Bearer Token** (`OSCAR_AUTH_TOKEN`): sets `Authorization: Bearer <token>`. Takes precedence over Basic Auth.
2. **Basic Auth** (`OSCAR_AUTH_USER` / `OSCAR_AUTH_PASSWORD`): sets HTTP Basic Auth when token is empty and user is non-empty.
3. **TLS:** `MinVersion: TLS 1.2`. `InsecureSkipVerify: !settings.OscarVerifySSL`.
4. **Limits:** `maxResponseBodyBytes = 2 MiB`, `maxErrorBodyBytes = 512 bytes`, `defaultInfoTimeout = 5s`, `defaultRequestTimeout = 10s`.

### Endpoints Used

| Method & Path                 | Timeout                   | Purpose & Validation                                                                                                                                                |
| :---------------------------- | :------------------------ | :------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `GET /system/info`            | `5s`                      | Verifies connectivity; requires HTTP `200` and non-empty JSON `version`.                                                                                            |
| `GET /system/services`        | `5s`                      | Lists services; checks `cluster_id` match against `OSCAR_CLUSTER_ID` (emits `oscar-rest-cluster-mismatch` if non-empty foreign `cluster_id`s exist and none match). |
| `GET /system/services/{name}` | `5s` (`10s` before `PUT`) | Fetches single service (`url.PathEscape`). Returns `(nil, nil)` on HTTP `404`. Rejects mismatched `cluster_id`. Extracts `[min_scale, max_scale]`.                  |
| `PUT /system/services`        | `10s`                     | Idempotently updates `min_scale` and annotations; expects HTTP `200` or `204`. Skipped if no change. Enforces `min_replicas <= desired_replicas <= max_replicas`.   |

### Scale Bounds Extraction Precedence

`findScaleTarget` inspects the raw OSCAR service JSON in order:

1. `kserve` block (preferred OSCAR v4 layout): checks `kserve` directly if `min_scale`/`max_scale` exist, then `kserve.llm_inference`, then `kserve.inference`, else falls back to `kserve` (defaults `min_scale=1` for `type: llm_inference` when absent, `max_scale=max(1, effectiveMin)`).
2. Legacy `model_serving.llm_inference` or `model_serving.inference`.
3. `expose` vs `synchronous` (prefers whichever has positive scale, avoiding OSCAR's always-present `0/0` defaults).

### `base-min-scale` Annotations

To scale up a serverless service (`min_scale: 0`) without losing its original lower bound, `updateMinScaleAndAnnotations` maintains two annotations on the OSCAR service JSON:

- `oscar-inferencemesh.io/base-min-scale`: original `min_scale` before temporary raise.
- `oscar-inferencemesh.io/last-applied-min-scale`: last `min_scale` written by EPP.

When reading bounds, if both annotations are valid non-negative ints and current `min_scale == last-applied-min-scale`, `effectiveMin` resolves to `base-min-scale`. When scaling back to `baseMin`, both annotations are deleted.
