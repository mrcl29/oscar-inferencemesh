# OSCAR InferenceMesh — Final-State Verification & E2E Test Plan

This document specifies **every test a user should run to verify the complete, final-state OSCAR InferenceMesh platform**, covering all CLI commands, configuration layers, security guarantees, routing modes, OSCAR REST integration, elastic autoscaling, background lifecycle reconciliation, multi-cluster federation, and streaming TTFT benchmarking.

> [!IMPORTANT]
> This plan describes the **target final state** after all roadmap phases in [`TODO.md`](TODO.md) are implemented—not only what exists today.
> The matching executable suite lives in [`src/e2e/`](src/e2e/) under the `e2e` build tag (`//go:build e2e`).
> **All automated E2E suites (`E2E-01`–`E2E-09`) pass against the current codebase.**

---

## Quick Path

```bash
# 1. Default unit & race suite (always green; excludes //go:build e2e)
go test -C src -race ./...

# 2. Full final-state E2E suite (offline subprocess + loopback TLS/gRPC/HTTP)
go test -C src -tags=e2e -v ./e2e/...

# 3. Single E2E suite (example: OSCAR control plane & security)
go test -C src -tags=e2e -v ./e2e/... -run TestE2E_05

# 4. Live-cluster E2E suite (requires active Kind/Kubernetes cluster + Envoy AI Gateway + OSCAR)
E2E_LIVE_CLUSTER=1 go test -C src -tags=e2e -v ./e2e/... -run TestE2E_LiveClusterSuite

# 5. Standalone live-cluster FG-02 routing & outage script
./scripts/development/verify-fg02-e2e.sh

# 6. Streaming TTFT benchmark fixture tests (stdlib Python 3)
PYTHONPATH=benchmarks python3 -m unittest discover -s benchmarks -p 'test_*.py' -v
```

---

## Test Suite Matrix

| Suite ID     | Domain                                             | Roadmap / Gap IDs         | Automated Test                                          | Mode                            | Current Expectation              |
| :----------- | :------------------------------------------------- | :------------------------ | :------------------------------------------------------ | :------------------------------ | :------------------------------- |
| **`E2E-01`** | CLI, Config Precedence, Validation & Redaction     | `RB-03`, `FG-02`          | `TestE2E_01_CLIConfigAndValidation`                     | Subprocess (`oscar-im` & `epp`) | PASS                             |
| **`E2E-02`** | Mesh Lifecycle & Deployer Contract                 | `RB-02`, `FG-06`          | `TestE2E_02_MeshLifecycleDeployerContract`              | Deployer + CLI                  | PASS                             |
| **`E2E-03`** | Telemetry Hardening & Bounded Scraping             | `FG-04`                   | `TestE2E_03_TelemetryHardeningAndBoundedScraping`       | Loopback HTTP                   | PASS                             |
| **`E2E-04`** | Data-Plane Routing, Modes, Anti-Spoof & Failures   | `FG-01`, `FG-02`, `FG-03` | `TestE2E_04_DataPlaneRoutingModesSpoofAndFailures`      | Real TLS gRPC `ext_proc` + HTTP | PASS                             |
| **`E2E-05`** | OSCAR Control Plane REST & Security                | `RB-01`, `FG-06`          | `TestE2E_05_OscarControlPlaneAndSecurity`               | Loopback TLS/HTTP               | PASS                             |
| **`E2E-06`** | Active Elastic Autoscaling & Cooldown              | `FG-05`                   | `TestE2E_06_ActiveAutoscalingAndCooldown`               | Loopback HTTP + Subprocess      | PASS                             |
| **`E2E-07`** | Background Reconciliation & Cold-Start Coalescing  | `FG-07`                   | `TestE2E_07_BackgroundControllerAndColdStartCoalescing` | Real `extproc.Server` + gRPC    | PASS                             |
| **`E2E-08`** | Multi-Cluster Discovery & Cross-Cluster Federation | `FG-08`                   | `TestE2E_08_MultiClusterDiscoveryAndFederation`         | Loopback TLS/gRPC/HTTP + Domain | PASS                             |
| **`E2E-09`** | Streaming TTFT & Interception Overhead Harness     | `FG-09`, `EA1`            | `TestE2E_09_StreamingTTFTBenchmarkHarness`              | Loopback SSE + Harness CLI      | PASS                             |
| **`LIVE`**   | Full In-Cluster Routing, Outage/Recovery & vLLM    | `FG-02`, `FG-06`          | `TestE2E_LiveClusterSuite`                              | Live Kubernetes Cluster         | SKIP unless `E2E_LIVE_CLUSTER=1` |

---

## Detailed User Verification Checklists

### `E2E-01` — CLI & Configuration (`oscar-im`, `epp`, Precedence & Validation)

Verify every CLI entrypoint, configuration source, override order, and startup invariant.

- [ ] `oscar-im version` / `--version` / `-v` prints version metadata and exits `0`.
- [ ] `oscar-im help` / `--help` / `-h` documents `init`, `model`, `status` (`info`/`check`), `remove`, `restart`, and `config`.
- [ ] `oscar-im config path` prints the active config path honoring `OSCAR_IM_CONFIG`, `INFERENCEMESH_CONFIG`, and `XDG_CONFIG_HOME`.
- [ ] `oscar-im config view` displays the YAML configuration without crashing on a fresh directory.
- [ ] `oscar-im config set <key> <value>` persists every supported default: `model`, `namespace`, `http_port`, `grpc_port`, `worker_wait_timeout_sec`, `routing_mode`, `metrics_scrape_timeout_sec`, `metrics_max_age_sec`, `kv_cache_upscale_threshold`, `waiting_queue_upscale_threshold`, `min_replicas`, `max_replicas`, and `weight_kv`/`weight_waiting`/`weight_running`.
- [ ] `oscar-im config use <cluster>` switches `current_cluster` and fails on unknown clusters.
- [ ] `oscar-im config import` imports clusters from `~/.oscar-cli/config.yaml` and preserves `0600` file permissions.
- [ ] Interactive TUI (`oscar-im config` on a TTY) navigates cluster/default editors, saves cleanly, and exits on `q`/`esc`.
- [ ] 4-tier precedence holds: `CLI Flags > Environment Variables > Config YAML > Built-in Defaults`.
- [ ] Explicit zero values (`min_replicas: 0`, `weight_running: 0`, `waiting_queue_upscale_threshold: 0`) survive YAML save/load and env overrides.
- [ ] `epp` startup validation fails fast with a non-zero exit and clear error on:
  - equal `EPP_HTTP_PORT` and `EPP_GRPC_PORT`
  - out-of-range ports (`0`, `70000`)
  - invalid `EPP_ROUTING_MODE`
  - `NaN`/`+Inf`/non-positive `EPP_METRICS_TIMEOUT_SEC` or `EPP_METRICS_MAX_AGE_SEC`
  - negative `EPP_WORKER_WAIT_TIMEOUT_SEC`
  - `EPP_KV_CACHE_THRESHOLD` outside `(0, 1]`
  - `EPP_MIN_REPLICAS > EPP_MAX_REPLICAS` or negative `EPP_MIN_REPLICAS`
  - negative/`NaN`/`+Inf` `EPP_WEIGHT_*` or all-zero weights when `EPP_ROUTING_MODE=composite_score`
- [ ] `epp --self-check` and `GET /verify` never leak `OSCAR_AUTH_USER`, `OSCAR_AUTH_PASSWORD`, or `OSCAR_AUTH_TOKEN`.

### `E2E-02` — Mesh Lifecycle & Cluster Provisioning

Verify install, connect, inspect, restart, and clean teardown workflows.

- [ ] `oscar-im init` deploys Envoy Gateway, Envoy AI Gateway, `Secret/oscar-inferencemesh-epp-oscar-auth` (via stdin, never CLI args), optional `Secret/oscar-inferencemesh-epp-federation` (mounted read-only at `/etc/oscar-im/federation`, `defaultMode: 0440`), and `Deployment/oscar-inferencemesh-epp` as a hardened non-root (`65532:65532`), read-only Kubernetes Pod with `/livez` and `/readyz` probes.
- [ ] `oscar-im init --no-build --epp-image <ref>` skips local Docker build and uses the supplied image (pinned versioned registry tags recommended for non-Kind clusters).
- [ ] `oscar-im init --skip-gateway` / `--keep-gateway` skips Gateway installation/checks.
- [ ] `oscar-im init` always converges rendered manifests (`kubectl apply -f -`) and embeds SHA-256 Secret checksum annotations so env, port, image, and Secret changes roll out without `--force`; `--force` triggers an explicit `rollout restart`.
- [ ] Local image loading into Kind checks `kubectl config current-context` (`kind-<cluster>`) and never matches unrelated `oscar-test-*` clusters.
- [ ] `oscar-im init` supports `--replicas`, `--gateway`, `--gateway-port`, `--gateway-service-type` (`NodePort`/`LoadBalancer`/`ClusterIP`), `--gateway-node-port`, `--namespace`, `--model`, `--http-port`, `--grpc-port`, `--worker-wait-timeout`, `--oscar-endpoint`, and `--oscar-cluster`, and persists `http_port`, `grpc_port`, and `worker_wait_timeout_sec` to `config.yaml`.
- [ ] `oscar-im init --replicas 2` applies `PodDisruptionBudget/oscar-inferencemesh-epp` (`minAvailable: 1`) and enables Kubernetes `Lease` leader election for `ReconciliationController`; `--replicas 1` deletes the PDB so node drains are not blocked.
- [ ] In-cluster EPP receives all effective env vars (`EPP_ROUTING_MODE`, `EPP_WEIGHT_*`, `EPP_METRICS_*`, `EPP_KV_CACHE_THRESHOLD`, `EPP_QUEUE_THRESHOLD`, `EPP_MIN_REPLICAS`, `EPP_MAX_REPLICAS`, `EPP_WORKER_WAIT_TIMEOUT_SEC`, `EPP_HTTP_PORT`, `EPP_GRPC_PORT`, `EPP_LEADER_ELECTION`, `EPP_FEDERATED_CLUSTERS_FILE`, `POD_NAME`, normalized `OSCAR_ENDPOINT`, `OSCAR_CLUSTER_ID`, `OSCAR_VERIFY_SSL`) and `secretKeyRef` mounts.
- [ ] `oscar-im model add <name>` (with optional `--grpc-port`, `--backend-host`, `--backend-port`, `--gateway`, `--gateway-namespace`, `--force`) creates `InferencePool` + `AIGatewayRoute` targeting `oscar-inferencemesh-epp:<grpc-port>`.
- [ ] `oscar-im model list` lists connected and unconnected OSCAR/KServe models.
- [ ] `oscar-im model remove <name>` deletes the model's `InferencePool` and `AIGatewayRoute`.
- [ ] `oscar-im status` (and aliases `info`, `check`, with `--json`) accurately reports Kubernetes, OSCAR, KServe, worker discovery, Gateway/Route, and EPP `/verify` health (including `is_leader` / `leader_identity`).
- [ ] `oscar-im restart --keep-gateway` recreates EPP without removing Envoy Gateway (and passes through `--replicas` and other `init` flags cleanly).
- [ ] `oscar-im remove --keep-gateway` removes EPP, Service, PDB, RBAC, Lease, `Secret/oscar-inferencemesh-epp-oscar-auth`, and `Secret/oscar-inferencemesh-epp-federation` while keeping Envoy Gateway.
- [ ] `oscar-im remove` removes the full inference mesh stack including Envoy Gateway and Envoy AI Gateway Helm releases.

### `E2E-03` — Telemetry Hardening & Bounded Scraping (`FG-04`)

- [ ] Parses both vLLM v0 (`gpu_cache_usage_perc`, `num_requests_*`) and v1 (`kv_cache_usage_perc`, `num_requests_*`) Prometheus text gauges accurately.
- [ ] Marks empty, truncated, malformed, missing-gauge, `NaN`, `+Inf`, `-Inf`, and negative-gauge payloads as `Reachable: false` (never zero-load healthy).
- [ ] Scrapes workers concurrently with bounded concurrency (`maxConcurrency=8`) and coalesces simultaneous scrapes via singleflight.
- [ ] A slow or hung worker is bounded by `EPP_METRICS_TIMEOUT_SEC` and never blocks collection of healthy workers.
- [ ] Fresh snapshots are served from cache within `MetricsMaxAge`, and load changes are picked up after cache expiration/refresh.
- [ ] Request-queue vs token-queue semantics are explicitly documented (vLLM exports request counts for `num_requests_waiting`).

### `E2E-04` — Data-Plane Routing, Modes, Anti-Spoofing & Failures (`FG-01`, `FG-02`, `FG-03`)

- [ ] `GrpcExtProcServer` negotiates TLS with `h2` ALPN across all 6 `ext_proc` phases (`RequestHeaders`, `FULL_DUPLEX_STREAMED` `RequestBody`, `RequestTrailers`, `ResponseHeaders`, `FULL_DUPLEX_STREAMED` `ResponseBody`, `ResponseTrailers`).
- [ ] Header mutations use `RawValue` (empty `Value`) and `OVERWRITE_IF_EXISTS_OR_ADD`.
- [ ] Routing modes behave deterministically:
  - `pass_through`: observes candidates and returns `x-oscar-epp-mode: pass_through` without overriding destination in active selection.
  - `least_kv_cache`: selects the ready worker with lowest `KVCacheUsagePerc`.
  - `least_queue_depth`: selects the ready worker with fewest `WaitingRequests`.
  - `composite_score`: ranks by `kv*w_kv + waiting*w_waiting + running*w_running` using default (`1.0 / 0.5 / 0.1`) or custom `EPP_WEIGHT_*`.
- [ ] Load flip redirects subsequent requests to the newly idle pod once cached metrics expire.
- [ ] Caller-supplied spoofed `x-gateway-destination-endpoint` is overwritten in active mode and stripped via `RemoveHeaders` when no destination is selected.
- [ ] `ResponseHeaders` echoes `x-oscar-epp-*` diagnostic headers (and never leaks `x-gateway-destination-endpoint` downstream).
- [ ] Discovery includes only `Phase=Running`, `PodIP != ""`, `Ready=True` worker pods matching explicit model labels; excludes `router-scheduler`, EPP, terminating, and unready pods.
- [ ] Mixed fresh/stale metrics prefer fresh candidates; all-stale/missing metrics fall back to deterministic sorted round-robin (`x-oscar-epp-telemetry: fallback_rr`).
- [ ] 0 ready workers returns immediate HTTP `503` (`no ready inference workers available`).
- [ ] Kubernetes discovery errors return immediate HTTP `503` (`inference endpoint discovery failed`).
- [ ] Canceled gRPC/HTTP requests never fabricate a `503` response.
- [ ] **Known upstream note (Envoy Gateway `v1.9.3` + AI Gateway `v1.2.0`):** `InferencePool.spec.endpointPickerRef.failureMode: FailOpen` is translated as an `ORIGINAL_DST` cluster without `failure_mode_allow: true`, so scaling EPP to `0` returns HTTP `500` until Envoy Gateway adds `FailOpen` translation; traffic must recover cleanly to HTTP `200` when EPP returns.

### `E2E-05` — OSCAR Control Plane REST & Security (`RB-01`, `FG-06`)

- [ ] In-cluster Kubernetes API discovery verifies the API server TLS certificate against the mounted ServiceAccount CA bundle (`RootCAs`, never `InsecureSkipVerify: true`).
- [ ] Untrusted/mismatched Kubernetes API certificates are rejected cleanly.
- [ ] Native Go `oscar.ControlPlaneAdapter` connects via `oscar-rest` (no `oscar-cli` binary needed inside the container).
- [ ] Bearer token (`OSCAR_AUTH_TOKEN`) takes precedence over Basic Auth (`OSCAR_AUTH_USER` / `OSCAR_AUTH_PASSWORD`).
- [ ] `OSCAR_VERIFY_SSL=true` rejects untrusted TLS certificates; `OSCAR_VERIFY_SSL=false` allows self-signed dev endpoints; custom trusted CA succeeds.
- [ ] `NormalizeInClusterOscarEndpoint` maps `localhost`, `127.0.0.1`, and `localhost.direct` to `http://oscar.oscar.svc.cluster.local:8080` while preserving explicit remote URLs.
- [ ] `cluster_id` mismatch between configured `OSCAR_CLUSTER_ID` and remote OSCAR service fails loudly on both read and write without mutating the service.
- [ ] `GetService` returns `(nil, nil)` on HTTP `404` and an observable error on HTTP `5xx` or auth failures.
- [ ] `ApplyScalingDecision` preserves all existing OSCAR service fields (`token`, `script`, `clusters`, `storage_providers`, `model_serving`, etc.), updates `model_serving.llm_inference`/`inference` → `expose` → `synchronous`, accepts `200`/`204`, and skips redundant `PUT`s when already at desired replicas (idempotency).
- [ ] HTTP/transport errors never embed passwords, tokens, or `Authorization` headers.

### `E2E-06` — Active Elastic Autoscaling & Cooldown (`FG-05`) _(Target: Phase 4.1)_

- [ ] Active policy selectable via config (keeping `no_op` available as experimental baseline).
- [ ] Emits `scale_up` when average KV-cache usage exceeds `EPP_KV_CACHE_THRESHOLD` or waiting queue exceeds `EPP_QUEUE_THRESHOLD`, bounded by `EPP_MAX_REPLICAS`.
- [ ] Emits `scale_down` when load stays below scale-down hysteresis thresholds, bounded by `EPP_MIN_REPLICAS` (including scale-to-zero `0`).
- [ ] Enforces cooldown windows between consecutive scaling mutations to prevent flapping.
- [ ] Blocks unsafe `scale_down` when telemetry is missing, stale, or unreachable.
- [ ] Handles `0`-replica scale-up triggers explicitly.
- [ ] `AutoscalerOrchestrator.ReconcileOnce` surfaces `ListEndpoints`, `GetService`, and `ApplyScalingDecision` errors explicitly in `ScalingDecision` / `AutoscalerVerificationState` instead of discarding them.

### `E2E-07` — Background Reconciliation & Cold-Start Coalescing (`FG-07`) _(Target: Phase 4.2)_

- [ ] `GET /verify` is **strictly read-only**: repeated reads do not invoke `ReconcileOnce` or mutate cluster state.
- [ ] `VerificationReport.Status` reflects real health (`ok` / `degraded` / `error`) derived from discovery, OSCAR, and controller status—never hardcoded `"ok"`.
- [ ] Dedicated background reconciliation loop ticks autonomously without incoming HTTP traffic and cancels cleanly on `SIGINT`/`SIGTERM`.
- [ ] Lifecycle observations distinguish `absent`, `provisioning`, `model_loading`, `ready`, and `failed` worker states while keeping routing candidates strictly `ready`.
- [ ] Concurrent cold-start requests hitting 0 ready workers coalesce into **exactly one** provisioning action in OSCAR, suppressing duplicate scale-ups while capacity is `provisioning`/`model_loading`.
- [ ] Bounded readiness waits return `503` cleanly if provisioning times out or fails.

### `E2E-08` — Multi-Cluster Discovery & Cross-Cluster Federation (`FG-08`) _(Target: Phase 5.1)_

- [ ] `WorkerEndpoint` and `EndpointMetrics` carry explicit `ClusterID` and collision-safe keys (`<clusterID>/<namespace>/<name>`).
- [ ] Identical pod names (e.g., `worker-0`) in two distinct clusters keep independent metrics and never overwrite each other during scraping or selection.
- [ ] Partial cluster outages return healthy cluster endpoints alongside per-cluster errors—never masking healthy clusters or reporting transport failure as zero replicas.
- [ ] Context cancellation stops all in-flight per-cluster queries promptly.
- [ ] Per-cluster Kubernetes credentials and routing destinations stay strictly isolated.
- [ ] Envoy Gateway reachability to remote cluster worker endpoints is verified explicitly in an integration check.

### `E2E-09` — Streaming TTFT & Interception Overhead Harness (`FG-09`, `EA1`) _(Target: Phase 6.1)_

- [ ] Benchmark harness accepts explicit endpoint URL, model, prompt/output sizes, concurrency, repetitions, random seed, warmup count, and request timeout.
- [ ] SSE parser measures **TTFT** at the **first generated token chunk**, ignoring HTTP headers, role-only deltas, and usage-only frames.
- [ ] Reports TTFT, end-to-end latency, TPOT/inter-token latency, throughput, HTTP/stream error counts (counting failures, never dropping them), and selected-worker evidence (`x-oscar-epp-*`).
- [ ] Handles truncated streams and client timeouts deterministically.
- [ ] Saves reproducible run metadata (hardware, versions, routing mode, workload parameters) and raw per-request JSON/CSV samples.
- [ ] Executes the comparison matrix under identical workloads:
  1. Direct vLLM worker baseline
  2. Envoy AI Gateway + EPP (`pass_through`)
  3. Envoy AI Gateway + EPP (`composite_score` / `least_kv_cache` / `least_queue_depth`)
  4. Elastic autoscaling & cold-start transitions (separated from warm steady-state)
  5. Multi-cluster load distribution (when available)

---

## Live-Cluster Execution Guide

1. Ensure the cluster has OSCAR, KServe, Envoy Gateway, Envoy AI Gateway, and `oscar-inferencemesh-epp` deployed (see [`scripts/development/README.md`](scripts/development/README.md)).
2. Run the full FG-02 routing proof (supports `--fail-open-mode observe|strict` and `--skip-live-model`):
   ```bash
   ./scripts/development/verify-fg02-e2e.sh
   ```
3. Run the Go live-cluster suite wrapper:
   ```bash
   E2E_LIVE_CLUSTER=1 go test -C src -tags=e2e -v ./e2e/... -run TestE2E_LiveClusterSuite
   ```
4. For the `mock_vllm_worker.py` offline tests:
   ```bash
   PYTHONPATH=scripts/development/utils python3 -m unittest discover -s scripts/development/utils -p 'test_mock_vllm_worker.py' -v
   ```
