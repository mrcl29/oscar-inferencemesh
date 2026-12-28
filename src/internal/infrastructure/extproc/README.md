# EPP gRPC `ext_proc` & Verification Server (`src/internal/infrastructure/extproc`)

This package implements the TLS gRPC Envoy `ext_proc` ExternalProcessor server and the HTTP health, verification, and pass-through simulation server for the Endpoint Picker (EPP).

## Files

| File | Type | Description |
| :--- | :--- | :--- |
| [`grpc_server.go`](grpc_server.go) | Go Source | Implements `GrpcExtProcServer` over TLS (`h2` ALPN): handles all 6 `ext_proc` phases (`FULL_DUPLEX_STREAMED` body pass-through), injects `x-gateway-destination-endpoint` and `envoy.lb` dynamic metadata, overrides/removes spoofed caller destination headers, echoes `x-oscar-epp-*` headers on `ResponseHeaders` via `RawValue`, logs structured routing/`503` decisions, and returns HTTP `503` on `no_ready_workers` or `discovery_error:`. |
| [`server.go`](server.go) | Go Source | Implements `GET /livez`, `GET /readyz` (reflecting gRPC `ext_proc` readiness, returning `503` when not ready), backwards-compatible `GET /healthz`, strictly read-only `GET /verify` (dynamic `ok`/`degraded`/`error` status plus leadership state), `POST /v1/ext_proc/simulate` (or `POST /pick`), autonomous `ReconciliationController` startup with optional Kubernetes `Lease` leader election, cold-start trigger wiring, gRPC serve error propagation, and graceful `SIGINT`/`SIGTERM` shutdown. |
| [`grpc_server_test.go`](grpc_server_test.go) | Go Test | Unit tests verifying `RawValue` header parsing/mutations, all 6 negotiated `ext_proc` phases, TLS gRPC `InferencePool` connectivity, spoofed header override/removal, `discovery_error:` → `503`, and `ResponseHeaders` echo. |
| [`no_capacity_test.go`](no_capacity_test.go) | Go Test | Unit tests verifying `no_ready_workers` produces `ImmediateResponse` HTTP `503` and canceled requests do not fabricate a `503`. |
| [`server_test.go`](server_test.go) | Go Test | Unit tests verifying `/livez`, `/readyz` (`503` vs `200`), `/healthz`, `405` responses, and `GET /verify` redaction of `OscarAuthUser`, `OscarAuthPassword`, and `OscarAuthToken`. |
