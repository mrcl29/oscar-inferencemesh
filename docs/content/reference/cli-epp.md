---
title: "CLI & Runtime Reference: epp"
description: Complete reference for the epp binary flags, all environment variables, defaults, Settings.Validate() bounds, Dockerfile.epp build, security context, ports, and shutdown order.
weight: 20
---

The `epp` binary (`src/cmd/epp/main.go`) is the Endpoint Picker and OSCAR Elastic Autoscaler runtime. It serves an Envoy `ext_proc` gRPC TLS server and an HTTP health/verification/simulation server from a single static Go binary.

## Command-Line Flags

| Flag           | Type | Default | Behavior                                                                                                                                                                                                      |
| :------------- | :--- | :------ | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `--self-check` | bool | `false` | Runs one `autoscaler.ReconcileOnce(ctx)` (`10s` timeout), builds `VerificationReport`, runs one `SimulateRequest` (`request_id: "self-check-001"`), prints indented JSON to stdout, cleans up, and exits `0`. |
| `--port`       | int  | `0`     | Overrides `HTTPPort` (from env/file/default) when `> 0`.                                                                                                                                                      |

## Complete Environment Variable Reference

Precedence: **Environment Variable > `config.yaml` (read-only) > Built-in Default**.

### Server, Identity & Backend Defaults

| Env Var                    | Type   | Default                                              | `Settings.Validate()` Bound    | Runtime Effect                                                                                           |
| :------------------------- | :----- | :--------------------------------------------------- | :----------------------------- | :------------------------------------------------------------------------------------------------------- |
| `EPP_HTTP_HOST`            | string | `"0.0.0.0"`                                          | —                              | HTTP verification server bind address.                                                                   |
| `EPP_HTTP_PORT`            | int    | `9091`                                               | `1..65535`, `!= EPP_GRPC_PORT` | HTTP server port (`/healthz`, `/livez`, `/readyz`, `/verify`, `/v1/ext_proc/simulate`, `/pick`).         |
| `EPP_GRPC_PORT`            | int    | `9002`                                               | `1..65535`, `!= EPP_HTTP_PORT` | gRPC TLS+ALPN (`h2`) `ext_proc` listener port.                                                           |
| `EPP_MODEL_NAME`           | string | `"qwen2-5-05b-instruct"`                             | —                              | Default target model name when request lacks `x-ai-eg-model`/`x-model-name`.                             |
| `EPP_NAMESPACE`            | string | `"oscar-svc"`                                        | non-empty                      | Kubernetes namespace for discovery, `AIGatewayRoute` watch, `Lease`, and `LLMInferenceService` patching. |
| `EPP_DEFAULT_BACKEND_FQDN` | string | `<model>-kserve-workload-svc.<ns>.svc.cluster.local` | —                              | Fallback observed target in `pass_through` mode.                                                         |
| `EPP_DEFAULT_BACKEND_PORT` | int    | `8000`                                               | `1..65535`                     | Default vLLM worker container port for discovery and Prometheus scraping.                                |
| `POD_NAME`                 | string | `os.Hostname()`                                      | —                              | Holder identity used for Kubernetes `Lease` leader election.                                             |

### Routing & Telemetry

| Env Var                       | Type   | Default             | `Settings.Validate()` Bound                                                 | Runtime Effect                                                                                      |
| :---------------------------- | :----- | :------------------ | :-------------------------------------------------------------------------- | :-------------------------------------------------------------------------------------------------- |
| `EPP_ROUTING_MODE`            | string | `"composite_score"` | `pass_through`, `composite_score`, `least_kv_cache`, or `least_queue_depth` | Selects `PassThroughSelector` or `ActiveSelector`.                                                  |
| `EPP_WEIGHT_KV`               | float  | `1.0`               | finite, `>= 0`                                                              | KV-cache weight for `composite_score`.                                                              |
| `EPP_WEIGHT_WAITING`          | float  | `0.5`               | finite, `>= 0`                                                              | Waiting-queue weight for `composite_score`.                                                         |
| `EPP_WEIGHT_RUNNING`          | float  | `0.1`               | finite, `>= 0`                                                              | Running-request weight for `composite_score`.                                                       |
| _(invariant)_                 | —      | —                   | sum `> 0` when `routing_mode == "composite_score"`                          | Prevents degenerate zero-weight scoring.                                                            |
| `EPP_METRICS_TIMEOUT_SEC`     | float  | `1.5`               | finite, `> 0`                                                               | Per-worker Prometheus `/metrics` scrape timeout.                                                    |
| `EPP_METRICS_MAX_AGE_SEC`     | float  | `10.0`              | finite, `> 0`                                                               | Max telemetry cache age before falling back to round-robin (`fallback_rr`).                         |
| `EPP_WORKER_WAIT_TIMEOUT_SEC` | int    | `30`                | `>= 0`                                                                      | Seconds a request waits for a worker during cold start before returning `no_ready_workers` (`503`). |

### Autoscaling & Reconciliation

| Env Var                            | Type   | Default    | `Settings.Validate()` Bound                                         | Runtime Effect                                                                                                                   |
| :--------------------------------- | :----- | :--------- | :------------------------------------------------------------------ | :------------------------------------------------------------------------------------------------------------------------------- |
| `EPP_AUTOSCALER_MODE`              | string | `"active"` | `active` or `no_op`                                                 | Selects `ActiveAutoscalerPolicy` (with `ActiveAutoscalerConfig`) or `NoOpAutoscalerPolicy` (also disables cold-start mutations). |
| `EPP_KV_CACHE_THRESHOLD`           | float  | `0.80`     | finite, `(0, 1]`                                                    | Avg KV-cache ratio threshold to trigger scale-up.                                                                                |
| `EPP_KV_CACHE_DOWNSCALE_THRESHOLD` | float  | `0.30`     | finite, `[0, kv_cache_upscale_threshold)`                           | Avg KV-cache ratio ceiling to allow scale-down (hysteresis).                                                                     |
| `EPP_QUEUE_THRESHOLD`              | int    | `5`        | `>= 0` (`0` disables queue-based upscale)                           | Waiting queue threshold to trigger scale-up.                                                                                     |
| `EPP_QUEUE_DOWNSCALE_THRESHOLD`    | int    | `0`        | `[0, waiting_queue_upscale_threshold)` (or `0` when upscale is `0`) | Waiting queue ceiling to allow scale-down (hysteresis).                                                                          |
| `EPP_SCALE_UP_COOLDOWN_SEC`        | int    | `30`       | `>= 0`                                                              | Minimum interval between scale-up decisions per service.                                                                         |
| `EPP_SCALE_DOWN_COOLDOWN_SEC`      | int    | `120`      | `>= 0`                                                              | Minimum interval between scale-down decisions per service.                                                                       |
| `EPP_RECONCILE_INTERVAL_SEC`       | int    | `10`       | `> 0`                                                               | Background `ReconciliationController` tick interval.                                                                             |

### OSCAR Control Plane

| Env Var               | Type   | Default                      | `Settings.Validate()` Bound | Runtime Effect                                                                                                                                     |
| :-------------------- | :----- | :--------------------------- | :-------------------------- | :------------------------------------------------------------------------------------------------------------------------------------------------- |
| `OSCAR_ENDPOINT`      | string | `"https://localhost.direct"` | —                           | OSCAR v4 REST base URL (`DeployEPP` normalizes loopback/`localhost.direct` to `http://oscar.oscar.svc.cluster.local:8080`).                        |
| `OSCAR_CLUSTER_ID`    | string | `"local"`                    | —                           | Expected `cluster_id` verified against OSCAR `/system/services`.                                                                                   |
| `OSCAR_VERIFY_SSL`    | bool   | `false`                      | —                           | Parsed via case-insensitive, trimmed `strconv.ParseBool` (invalid values fall back). When `false`, sets `InsecureSkipVerify: true` (TLS 1.2+ min). |
| `OSCAR_AUTH_USER`     | string | `""`                         | —                           | Basic Auth username (redacted from JSON serialization).                                                                                            |
| `OSCAR_AUTH_PASSWORD` | string | `""`                         | —                           | Basic Auth password (redacted from JSON serialization).                                                                                            |
| `OSCAR_AUTH_TOKEN`    | string | `""`                         | —                           | Bearer token (takes precedence over Basic Auth; redacted from JSON).                                                                               |

### High Availability & Multi-Cluster Federation

| Env Var                          | Type   | Default                            | `Settings.Validate()` Bound                        | Runtime Effect                                                                                |
| :------------------------------- | :----- | :--------------------------------- | :------------------------------------------------- | :-------------------------------------------------------------------------------------------- |
| `EPP_LEADER_ELECTION`            | bool   | `true`                             | —                                                  | Enables in-cluster Kubernetes `Lease` election when running inside a Pod (`"true"` or `"1"`). |
| `EPP_LEADER_ELECTION_LEASE_NAME` | string | `"oscar-inferencemesh-epp-leader"` | non-empty when leader election enabled             | Name of the `coordination.k8s.io/v1` `Lease` object.                                          |
| `EPP_FEDERATED_CLUSTERS_FILE`    | string | `""`                               | YAML list validated by `validateFederatedClusters` | Path to YAML array of `FederatedClusterConfig` (overrides `config.yaml`).                     |
| `EPP_FEDERATED_CLUSTERS_JSON`    | string | `""`                               | JSON list validated by `validateFederatedClusters` | Inline JSON array of `FederatedClusterConfig` (overrides file env and `config.yaml`).         |

### Config File Discovery (Read by Both `oscar-im` and `epp`)

| Env Var                | Purpose                                              |
| :--------------------- | :--------------------------------------------------- |
| `OSCAR_IM_CONFIG`      | Highest-priority explicit path to `config.yaml`.     |
| `INFERENCEMESH_CONFIG` | Legacy explicit path fallback.                       |
| `XDG_CONFIG_HOME`      | Resolves to `$XDG_CONFIG_HOME/oscar-im/config.yaml`. |

{{< callout type="note" >}}
`envBoolOrDefault` returns `true` only when the env value is literally `"true"` or `"1"`; any other non-empty string evaluates to `false`. Empty strings fall back to the next tier.
{{< /callout >}}

## `deploy/Dockerfile.epp`

Multi-stage static build (`deploy/Dockerfile.epp`):

- **Builder stage:** `golang:alpine`, `GOTOOLCHAIN=auto`, builds with `CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /bin/epp ./cmd/epp`.
- **Runner stage:** `alpine:3.20` with `ca-certificates`, `curl`, and `tzdata`. Creates non-root user/group `epp` (`65532:65532`, home `/nonexistent`, shell `/sbin/nologin`).
- **Exposed ports:** `9002` (gRPC `ext_proc` TLS) and `9091` (HTTP verification/health).
- **Entrypoint:** `["/usr/local/bin/epp"]` running as `USER 65532:65532`.

## Pod Security Context & Probes

Applied by `src/internal/infrastructure/k8s/manifests/epp-deployment.yaml`:

- **Pod `securityContext`:** `runAsNonRoot: true`, `runAsUser: 65532`, `runAsGroup: 65532`, `fsGroup: 65532`, `seccompProfile.type: RuntimeDefault`.
- **Container `securityContext`:** `allowPrivilegeEscalation: false`, `readOnlyRootFilesystem: true`, `capabilities.drop: ["ALL"]`.
- **Resources:** requests `cpu: 50m`, `memory: 64Mi`; limits `cpu: 250m`, `memory: 256Mi`.
- **Liveness probe:** `HTTP GET /livez` on `http-verify` (`initialDelaySeconds: 2`, `periodSeconds: 10`).
- **Readiness probe:** `HTTP GET /readyz` on `http-verify` (`initialDelaySeconds: 2`, `periodSeconds: 5`).

## Graceful Shutdown Sequence

1. `SIGINT`/`SIGTERM` cancels `runCtx`.
2. `grpcReady` flips to `false` (`/readyz` immediately returns HTTP `503`).
3. HTTP server shuts down with a `5s` timeout.
4. `grpcServer.GracefulStop()` drains active `ext_proc` streams.
5. `ReconciliationController.Stop()` stops the autoscaler loop.
6. `metricsCollector.Close()` closes HTTP scrape connections.
