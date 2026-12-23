# OSCAR InferenceMesh — Master Development Roadmap & TODO

This document centralizes, details, and prioritizes all remaining engineering, verification, benchmarking, and documentation work needed to bring **OSCAR InferenceMesh** from its current `dev` baseline (`f1e1c0f`) to the final Master's Thesis (TFM) deliverable: *Malla de servicios serverless para la inferencia distribuida y elástica de modelos de inteligencia artificial generativa*.

It consolidates:
- All inline `TODO(FG-xx)` and `TODO(RB-xx)` markers across the codebase.
- Existing scoped notes in [`src/internal/application/TODO.md`](src/internal/application/TODO.md), [`src/internal/infrastructure/k8s/TODO.md`](src/internal/infrastructure/k8s/TODO.md), and [`benchmarks/TODO.md`](benchmarks/TODO.md).
- Hidden integration, security, container, manifest, and CI/CD gaps identified by auditing the repository against the TFM proposal and thesis outline (`TFM_MUCNAP_Llobera_Marc_2026-2027_v01`).

> [!NOTE]
> Subdirectory `TODO.md` files and inline `TODO(FG-xx / RB-xx)` markers remain in place as local design contracts until their corresponding phase is implemented and verified.

---

## Baseline: What Is Already Implemented

Before tackling open work, the following components and earlier gaps are already in place on `dev` (`f1e1c0f`):

| Area | Implemented Capability | Status |
| :--- | :--- | :--- |
| **Architecture & CLI** | Hexagonal Go layers (`domain`, `application`, `config`, `infrastructure`) and `oscar-im` CLI (`init`, `model`, `status`/`info`/`check`, `remove`, `restart`, `config`). | Done |
| **Active Endpoint Selection (`FG-01`)** | `ActiveSelector` (`composite_score`, `least_kv_cache`, `least_queue_depth`) alongside `PassThroughSelector` in [`src/cmd/epp/main.go`](src/cmd/epp/main.go), telemetry freshness checks (`isMetricValidAndFresh`), deterministic tie-breaking with round-robin fallback, and bounded `WaitForReadyEndpoints` returning `503` instead of a fabricated endpoint. | Core done (telemetry hardening & live routing proof open) |
| **Ready-Pod Discovery (`FG-03`)** | `EndpointDiscoveryAdapter` in [`src/internal/infrastructure/k8s/endpoint_discovery.go`](src/internal/infrastructure/k8s/endpoint_discovery.go) filters by explicit workload/model labels, excludes `router-scheduler`/EPP/terminating pods, requires `Phase=Running`, `PodIP`, and `Ready=True`, and surfaces discovery errors. | Done (single-cluster ready pods) |
| **gRPC `ext_proc` & `InferencePool` (`RB-02`, partial `FG-02`)** | `GrpcExtProcServer` in [`src/internal/infrastructure/extproc/grpc_server.go`](src/internal/infrastructure/extproc/grpc_server.go) handles all 6 `ext_proc` phases, extracts `Value` and `RawValue` headers, serves TLS with `h2` ALPN, injects `x-gateway-destination-endpoint` + `envoy.lb` dynamic metadata, strips spoofed caller destination headers, and [`src/internal/infrastructure/k8s/manifests/aigateway-route.yaml`](src/internal/infrastructure/k8s/manifests/aigateway-route.yaml) binds `AIGatewayRoute` to `InferencePool`. | Server & manifest wired (live end-to-end proof open) |

---

## Recommended Development Order

The phases below are ordered by dependency and risk: first harden security, configuration, and manifest consistency; then prove real data-plane routing on bounded telemetry; next connect real OSCAR control-plane actions and lifecycle-aware autoscaling; then layer multi-cluster federation; and finally execute reproducible benchmarks and thesis/CI alignment.

```mermaid
flowchart LR
    P1["Phase 1: Security, Config & Drift"] --> P2["Phase 2: Telemetry & Data Plane Proof"]
    P2 --> P3["Phase 3: OSCAR Transport & Container Wiring"]
    P3 --> P4["Phase 4: Active Autoscaling & Lifecycle Loop"]
    P4 --> P5["Phase 5: Multi-Cluster Discovery & Federation"]
    P2 --> P6["Phase 6: Streaming TTFT Benchmarks"]
    P4 --> P6
    P5 --> P6
    P6 --> P7["Phase 7: CI/CD, Coverage & Thesis Sync"]
```

| Phase | Scope / Domain | Gap IDs | Priority & Rationale | TFM Alignment |
| :--- | :--- | :--- | :--- | :--- |
| **Phase 1** | Security, startup validation & repo consistency | `RB-01`, `RB-03`, drift | **Done.** In-cluster TLS verification, startup validation, env propagation, and manifest/doc drift cleanup completed. | Sec. 3.1–3.2, baseline reliability |
| **Phase 2** | Bounded metrics scraping & end-to-end routing proof | `FG-04`, `FG-02` | **Mostly done.** Phase 2.2 (`FG-02`) E2E routing & configurable weights completed; Phase 2.1 GPU pod metrics verification remains open. | Obj. 2 (EPP + Gateway), Ch. 3.2 |
| **Phase 3** | OSCAR control-plane transport & container secret wiring | `FG-06`, container gap | **Done.** Native Go OSCAR v4.4.0 REST client, Secret credential wiring, and live in-cluster verification completed. | Obj. 3 (OSCAR integration), Ch. 3.3 |
| **Phase 4** | Active elastic autoscaling & lifecycle reconciliation | `FG-05`, `FG-07` | **Done.** Active threshold policy, cooldowns, read-only `/verify`, background controller, lifecycle observation, and cold-start coalescing completed. | Obj. 3 (cold-start & elasticity), Ch. 3.3 |
| **Phase 5** | Multi-cluster discovery & cross-cluster routing | `FG-08` | **Done.** `ClusterID`, collision-safe keys, partial-failure discovery, isolated per-cluster K8s access, reachability check, and E2E-08 completed. | Proposal core goal, Ch. 2.1.4 & 3.1 |
| **Phase 6** | Experimental evaluation & streaming TTFT harness | `FG-09`, `EA1` | **Harness done.** `streaming_ttft.py`, `run_matrix.py`, fixture tests, and `E2E-09` complete; live Chapter 4 campaign execution pending target hardware. | Obj. 4 (experimental eval), Ch. 4 |
| **Phase 7** | CI/CD quality gates, test coverage & thesis sync | CI, docs | **Final.** Automates verification and ensures 1:1 honesty between code and Chapters 3–5. | Ch. 3, 4, 5 & Annex A |

---

## Phase 1: Security, Configuration Validation & Repo Consistency

### 1.1 Verify Kubernetes API Server TLS Certificate In-Cluster (`RB-01`)
- **Current state & root gap:** In [`src/internal/infrastructure/k8s/endpoint_discovery.go`](src/internal/infrastructure/k8s/endpoint_discovery.go#L107), `defaultInClusterFetch` uses `TLSClientConfig: &tls.Config{InsecureSkipVerify: true}`, bypassing Kubernetes API server certificate verification inside the cluster.
- **Affected files:**
  - `src/internal/infrastructure/k8s/endpoint_discovery.go`
  - `src/internal/infrastructure/k8s/endpoint_discovery_test.go`
- **Tasks:**
  - [x] Read the mounted service-account CA bundle (`/var/run/secrets/kubernetes.io/serviceaccount/ca.crt`) and configure `RootCAs` via `x509.CertPool` instead of `InsecureSkipVerify: true`.
  - [x] Inject the CA reader/path into `EndpointDiscoveryAdapter` so unit tests can verify TLS handshake behavior against an `httptest.NewTLSServer` (both trusted CA and untrusted cert rejection).
  - [x] Ensure any HTTP response body handling on non-`200` status closes cleanly without leaking connections.
- **Acceptance criteria:** In-cluster discovery fails on untrusted/mismatched API certificates and succeeds with the mounted CA in unit tests and live cluster runs.

### 1.2 Validate Effective Startup Settings & Propagate Runtime Env Vars (`RB-03`)
- **Current state & root gap:** [`src/internal/config/settings.go`](src/internal/config/settings.go#L36) loads `Settings` via numeric fallbacks without validating bounds or invariants, and several `Settings` fields (`EPP_ROUTING_MODE`, `EPP_METRICS_TIMEOUT_SEC`, `EPP_METRICS_MAX_AGE_SEC`, `EPP_KV_CACHE_THRESHOLD`, `EPP_QUEUE_THRESHOLD`, `EPP_MIN_REPLICAS`, `EPP_MAX_REPLICAS`) are neither persisted in [`src/internal/config/file_config.go`](src/internal/config/file_config.go) nor propagated by [`src/internal/infrastructure/k8s/deployer.go`](src/internal/infrastructure/k8s/deployer.go) into [`src/internal/infrastructure/k8s/manifests/epp-deployment.yaml`](src/internal/infrastructure/k8s/manifests/epp-deployment.yaml).
- **Affected files:**
  - `src/internal/config/settings.go`
  - `src/internal/config/file_config.go`
  - `src/cmd/epp/main.go`
  - `src/cmd/oscar-im/main.go`
  - `src/internal/infrastructure/k8s/deployer.go`
  - `src/internal/infrastructure/k8s/manifests/epp-deployment.yaml`
- **Tasks:**
  - [x] Implement `Settings.Validate() error` enforcing: `HTTPPort` and `GRPCExtProcPort` in `1..65535` and non-equal; `DefaultBackendPort` in `1..65535`; positive finite `MetricsScrapeTimeout` and `MetricsMaxAge`; non-negative `WorkerWaitTimeout`; finite `KVCacheUpscaleThreshold` in `(0, 1]`; non-negative `WaitingQueueUpscaleThresh`; `0 <= MinReplicas <= MaxReplicas`; and valid `RoutingMode` (`pass_through`, `composite_score`, `least_kv_cache`, `least_queue_depth`).
  - [x] Call `settings.Validate()` in [`src/cmd/epp/main.go`](src/cmd/epp/main.go) before starting servers and fail fast with a clear error message.
  - [x] Propagate routing mode, scrape/freshness settings, and scaling thresholds/bounds through `DefaultsConfig`, `oscar-im`, `EPPDeployOptions`, and `epp-deployment.yaml` (plus upcoming autoscaler mode/cooldown variables in Phase 4).
  - [x] Add unit tests in `src/internal/config/` covering valid and invalid boundary combinations.
- **Acceptance criteria:** Invalid env/config values fail startup cleanly with unit-tested error messages, and deployed EPP pods receive the full effective configuration.

### 1.3 Clean Up Manifest & Documentation Drift
- **Current state & root gap:** [`examples/gateways/aigateway-route.yaml`](examples/gateways/aigateway-route.yaml) still defines legacy `Backend` and `AIServiceBackend` resources whereas [`src/internal/infrastructure/k8s/manifests/aigateway-route.yaml`](src/internal/infrastructure/k8s/manifests/aigateway-route.yaml) has already migrated to `InferencePool`. [`src/cmd/oscar-im/README.md`](src/cmd/oscar-im/README.md) still references `Backend`/`AIServiceBackend` and `EnvoyExtensionPolicy`, and [`README.md`](README.md) contains hardcoded absolute local paths (`/home/marc/Projects/...`).
- **Affected files:**
  - `examples/gateways/aigateway-route.yaml`
  - `src/internal/infrastructure/k8s/manifests/envoy-extension-policy.yaml`
  - `src/cmd/oscar-im/README.md`
  - `README.md`
- **Tasks:**
  - [x] Update `examples/gateways/aigateway-route.yaml` to match the `InferencePool` + `AIGatewayRoute` contract in `src/internal/infrastructure/k8s/manifests/aigateway-route.yaml`.
  - [x] Explicitly decide whether `envoy-extension-policy.yaml` is retired (since `InferencePool` `endpointPickerRef` owns `ext_proc`) or retained only as a documented fallback for non-`InferencePool` gateways, and keep `oscar-im` help/docs consistent.
  - [x] Replace hardcoded `/home/marc/Projects/...` links in [`README.md`](README.md) (and package READMEs where present) with relative repository links.
- **Acceptance criteria:** Examples, embedded manifests, and CLI docs describe one consistent `InferencePool`-based routing topology with valid links.

---

## Phase 2: Bounded Telemetry & End-to-End Data Plane Proof

### 2.1 Harden Prometheus Parsing & Bound Telemetry Collection (`FG-04`)
- **Current state & root gap:** In [`src/internal/infrastructure/metrics/vllm_metrics_scraper.go`](src/internal/infrastructure/metrics/vllm_metrics_scraper.go#L35), `CollectAll` scrapes every worker **serially on the request path**, creating head-of-line blocking under slow/unreachable pods. In `ParsePrometheusText` (line 88), `scanner.Err()` is unchecked, missing metrics default to `0`, and empty/malformed responses return `Reachable: true` with zero load — causing broken workers to look completely idle. Additionally, `WaitingRequests` counts queued **requests**, not queued **tokens**. Note that `src/internal/infrastructure/metrics/` currently has **zero unit tests**.
- **Affected files:**
  - `src/internal/infrastructure/metrics/vllm_metrics_scraper.go`
  - New: `src/internal/infrastructure/metrics/vllm_metrics_scraper_test.go`
  - `src/internal/domain/models.go` (if adding token-backlog or prefix-cache fields)
- **Tasks:**
  - [x] Harden `ParsePrometheusText`: check `scanner.Err()`, verify required vLLM gauges were actually parsed, reject `NaN`/`Inf`/negative values, and mark empty, malformed, or incomplete payloads as `Reachable: false` (never zero-load healthy).
  - [x] Move repeated serial request-path scraping out of the critical per-request path into bounded concurrent collection and/or a background freshness-aware snapshot cache honoring `MetricsScrapeTimeout` and `MetricsMaxAge`.
  - [ ] Verify the exact Prometheus metrics exposed by the target vLLM runtime (`ghcr.io/grycap/kserve-vllm-openai-cpu` and GPU images) on a live pod; request-queue vs. token-queue semantics are explicitly scoped and documented in code and README.
  - [x] Create `vllm_metrics_scraper_test.go` testing valid payloads, empty/malformed payloads, `NaN`/`Inf`/negative values, missing gauges, HTTP errors, context cancellation, concurrency bounds, and cache freshness.
- **Acceptance criteria:** Request-path latency is decoupled from slow worker scrapes, malformed `/metrics` responses never score as zero load, and `go test ./internal/infrastructure/metrics/...` passes thoroughly.

### 2.2 Prove Effective Selected-Worker Routing & Fail-Open Behavior (`FG-02`)
- **Current state & root gap:** [`src/internal/infrastructure/extproc/grpc_server.go`](src/internal/infrastructure/extproc/grpc_server.go) injects `x-gateway-destination-endpoint` and `envoy.lb` dynamic metadata into `ProcessingResponse`, and `InferencePool` is configured in [`src/internal/infrastructure/k8s/manifests/aigateway-route.yaml`](src/internal/infrastructure/k8s/manifests/aigateway-route.yaml). However, as noted in [`src/internal/infrastructure/k8s/manifests/envoy-extension-policy.yaml`](src/internal/infrastructure/k8s/manifests/envoy-extension-policy.yaml#L10) and [`src/internal/application/picker_service_test.go`](src/internal/application/picker_service_test.go#L57), actual Envoy data-plane delivery to the chosen worker pod (and `FailOpen` fallback when EPP is down) has not yet been proven end-to-end against real pods. Also verify alignment between `ActiveSelector` and Thesis Sections 2.3.1 / 3.2.2 (which mention configurable weights and `prefix-cache-scorer`).
- **Affected files:**
  - `src/internal/infrastructure/extproc/grpc_server.go`
  - `src/internal/infrastructure/k8s/manifests/aigateway-route.yaml`
  - `src/internal/infrastructure/k8s/manifests/envoy-extension-policy.yaml`
  - `src/internal/application/picker_service.go`
  - `src/internal/application/picker_service_test.go`
  - `scripts/development/deploy-qwen-two-pods.sh`
- **Tasks:**
  - [x] Validate `InferencePool` + `AIGatewayRoute` + TLS `GrpcExtProcServer` phase negotiation against a deployed Envoy AI Gateway with 2+ worker replicas (verified via [`scripts/development/verify-fg02-e2e.sh`](scripts/development/verify-fg02-e2e.sh)).
  - [x] Prove real traffic reaches the exact worker pod selected by EPP (telemetry steering, load flip, spoofed `x-gateway-destination-endpoint` override, `x-oscar-epp-*` response headers echoed via `RawValue`, and live `qwen2-5-05b-instruct` `vllm:prompt_tokens_total` + access log correlation).
  - [x] Verify `503 Service Unavailable` behavior when 0 workers are ready (HTTP `503` in `30s` with EPP body `no ready inference workers available`) and EPP outage/recovery behavior. **Verified upstream limitation:** Envoy Gateway v1.9.3 + AI Gateway v1.2.0 translates `InferencePool.spec.endpointPickerRef.failureMode: FailOpen` as an `ORIGINAL_DST` cluster with `ext_proc` lacking `failure_mode_allow: true`, so scaling EPP to `0` returns HTTP `500` (`ext_proc_error_gRPC_error_14`) and recovers cleanly to HTTP `200` once EPP is restored.
  - [x] Decide on routing scorer completeness vs. thesis scope: configurable `composite_score` weights (`EPP_WEIGHT_KV`, `EPP_WEIGHT_WAITING`, `EPP_WEIGHT_RUNNING`; defaults `1.0`, `0.5`, `0.1`) implemented and propagated end-to-end; `prefix-cache-scorer` explicitly deferred to Thesis Chapter 5 (Future Work) because vLLM `/metrics` exposes only aggregate prefix-cache counters rather than per-pod prefix radix trees.
  - [x] Add `ActiveSelector` and `GrpcExtProcServer` tests in `picker_service_test.go` and `grpc_server_test.go` covering readiness filtering, stale/missing/mixed metrics fallback, discovery errors (`503`), spoofed header override/removal, `ResponseHeaders` echo with `RawValue`, tie-breaking, and composite/KV/queue modes.
- **Acceptance criteria:** Real inference requests land on the EPP-selected pod across multi-pod runs, `0`-worker `503` and EPP outage/recovery behaviors are documented and verified (upstream Envoy Gateway v1.9.3 does not honor `FailOpen` without `failure_mode_allow: true`), and `ActiveSelector` + `GrpcExtProcServer` behavior is covered by unit tests.

---

## Phase 3: OSCAR Control Plane Integration & Container Wiring

### 3.1 Implement Verified OSCAR Transport, Explicit Cluster Binding & Real Scaling (`FG-06`)
- **Current state & root gap:** [`src/internal/infrastructure/oscar/oscar_client.go`](src/internal/infrastructure/oscar/oscar_client.go) has two major blockers:
  1. `GetClusterInfo` (line 40) shells out to `oscar-cli service list` without binding `settings.OscarClusterID` or `settings.OscarEndpoint`, relying on ambient CLI defaults.
  2. `ApplyScalingDecision` (line 119) is a stub that returns `nil` for `scale_up` and `scale_down`, performing no action.
  3. **Critical container gap:** [`deploy/Dockerfile.epp`](deploy/Dockerfile.epp) builds a minimal `alpine:3.20` image containing only `/usr/local/bin/epp` and **no `oscar-cli` binary**, so in-cluster EPP always degrades to `AdapterMode: "stub-no-cli"`. Additionally, OSCAR auth credentials (`AuthUser`, `AuthPassword`, `AuthToken` in `file_config.go`) are not propagated into `epp-deployment.yaml` via Kubernetes `Secret`. Note that `src/internal/infrastructure/oscar/` currently has **zero unit tests**.
- **Affected files:**
  - `src/internal/infrastructure/oscar/oscar_client.go`
  - New: `src/internal/infrastructure/oscar/oscar_client_test.go`
  - `deploy/Dockerfile.epp`
  - `src/internal/infrastructure/k8s/manifests/epp-deployment.yaml`
  - `src/internal/infrastructure/k8s/deployer.go`
  - `src/internal/config/settings.go`
  - `src/internal/infrastructure/extproc/server.go`
- **Tasks:**
  - [x] Verify the target OSCAR REST API contract for cluster info, service inspection, and replica/FDL updates (`GET /system/info`, `GET /system/services`, `GET /system/services/{name}`, `PUT /system/services`) against the deployed OSCAR `v4.4.0` (`d7053064`).
  - [x] Implement a native Go **OSCAR REST client** (`ControlPlaneAdapter`) bound explicitly to `settings.OscarEndpoint`, `settings.OscarClusterID`, and `settings.OscarVerifySSL`, verifying the returned cluster identity (`adapter_mode: "oscar-rest"`).
  - [x] Pass OSCAR authentication credentials into the in-cluster EPP via Kubernetes `Secret/oscar-inferencemesh-epp-oscar-auth` referenced by `epp-deployment.yaml` (with `NormalizeInClusterOscarEndpoint` mapping host-local aliases to `http://oscar.oscar.svc.cluster.local:8080`); mark secret fields `json:"-"` in `config.Settings` so `GET /verify` never leaks credentials.
  - [x] Implement idempotent `ApplyScalingDecision` for `scale_up` and `scale_down` via `GET` + `PUT /system/services` preserving all unrelated fields, verifying `cluster_id`, skipping redundant `PUT`s when unchanged, and surfacing observable errors without leaking credentials.
  - [x] Add `oscar_client_test.go` using `httptest.Server` / `httptest.NewTLSServer` (covering Basic/Bearer auth precedence, TLS verification, cluster mismatch, FDL/service update payloads, idempotency, and HTTP error surfacing) and `extproc/server_test.go` (non-leakage on `/verify`).
- **Acceptance criteria:** In-cluster EPP connects to OSCAR with verified identity (`adapter_mode: "oscar-rest"`, `connected: true`, `oscar_service_registered: true`), executes idempotent scaling mutations against OSCAR, never leaks credentials in `/verify`, and passes unit tests.

---

## Phase 4: Active Elastic Autoscaling & Lifecycle-Aware Reconciliation

### 4.1 Implement Active Threshold Autoscaling Policy with Cooldown & Error Surfacing (`FG-05`)
- **Current state & root gap:** [`src/cmd/epp/main.go`](src/cmd/epp/main.go#L44) still wires `NewNoOpAutoscalerPolicy()`, leaving configured `KVCacheUpscaleThreshold`, `WaitingQueueUpscaleThresh`, `MinReplicas`, and `MaxReplicas` unused. In [`src/internal/application/autoscaler_service.go`](src/internal/application/autoscaler_service.go#L110), `ReconcileOnce` discards both `discovery.ListEndpoints` and `oscarClient.ApplyScalingDecision` errors with `_`, recording decisions as if reconciliation succeeded.
- **Affected files:**
  - `src/internal/application/autoscaler_service.go`
  - New: `src/internal/application/autoscaler_service_test.go`
  - `src/cmd/epp/main.go`
  - `src/internal/config/settings.go`
- **Tasks:**
  - [x] Implement an active threshold autoscaler policy alongside `NoOpAutoscalerPolicy` (selectable via `EPP_AUTOSCALER_MODE=active|no_op` so `no_op` remains available as an experimental baseline).
  - [x] Drive `scale_up` / `scale_down` / `no_op` from `KVCacheUpscaleThreshold`, `WaitingQueueUpscaleThresh`, `MinReplicas` (allowing `0` when scale-to-zero is enabled), and `MaxReplicas`, adding scale-down thresholds, hysteresis, and cooldown windows to prevent flapping.
  - [x] Block unsafe scale-down when telemetry is missing, stale, or unreachable; handle 0-replica scale-up triggers explicitly.
  - [x] Surface `ListEndpoints`, `GetService`, and `ApplyScalingDecision` errors in `ScalingDecision` / `AutoscalerVerificationState` rather than ignoring them with `_`.
  - [x] Wire the active policy in [`src/cmd/epp/main.go`](src/cmd/epp/main.go).
  - [x] Add unit tests covering upscale/downscale threshold boundaries, min/max bounds, cooldown enforcement, missing/stale telemetry, and discovery/apply failures.
- **Acceptance criteria:** Active policy emits deterministic, cooldown-protected scaling decisions bounded by `[MinReplicas, MaxReplicas]`, and failures are visibly tracked instead of swallowed.

### 4.2 Decouple Background Lifecycle Reconciliation & Coordinate Cold Starts (`FG-07`)
- **Current state & root gap:** As documented in [`src/internal/application/TODO.md`](src/internal/application/TODO.md) and [`src/internal/infrastructure/extproc/server.go`](src/internal/infrastructure/extproc/server.go#L61), `AutoscalerOrchestrator.ReconcileOnce` is currently **only invoked inside `BuildVerificationReport`** (`GET /verify`), meaning the HTTP verification endpoint acts as the controller clock and mutates cluster state. Moreover, there is no lifecycle state distinction (`absent`, `provisioning`, `model_loading`, `ready`, `failed`) or cold-start demand coalescing when `WaitForReadyEndpoints` faces 0 ready pods.
- **Affected files:**
  - `src/internal/application/TODO.md`
  - `src/internal/domain/ports.go` (line 38)
  - `src/internal/domain/models.go`
  - `src/internal/infrastructure/k8s/endpoint_discovery.go`
  - `src/internal/infrastructure/extproc/server.go`
  - `src/internal/application/picker_service.go`
  - Provisional new files in `application`: `reconciliation_controller.go`, `worker_lifecycle.go`
- **Tasks:**
  - [x] Extend domain models and discovery/OSCAR observations to distinguish `absent`, `provisioning`, `model_loading`, `ready`, and `failed` worker states while keeping routing candidates strictly `ready`.
  - [x] Implement a dedicated background reconciliation controller (`reconciliation_controller.go` / `worker_lifecycle.go`) running on a bounded interval independent of HTTP traffic, with clean `SIGINT`/`SIGTERM` cancellation in `Server.ListenAndServe()`.
  - [x] Make `GET /verify` strictly **read-only** (observing controller state without invoking `ReconcileOnce`), and compute `VerificationReport.Status` (`ok` / `degraded` / `error`) dynamically from dependency and controller health rather than hardcoding `"ok"`.
  - [x] Coalesce concurrent cold-start demand when 0 workers are ready into a single pending provisioning action, suppress duplicate provisioning while capacity is `provisioning`/`model_loading`, bound readiness wait/retries, and return `503` cleanly on timeout.
  - [x] Add fake-clock/autonomous tests driving reconciliation without HTTP traffic, verifying shutdown cancellation, concurrent cold-start coalescing, cooldown, bounded retries, and failure visibility.
- **Acceptance criteria:** Reconciliation runs autonomously on its own ticker, `/verify` never mutates state or masks failures as `"ok"`, and cold-start demand triggers exactly one scale-up while remaining requests wait boundedly or fail with `503`.

---

## Phase 5: Multi-Cluster Discovery & Cross-Cluster Federation

### 5.1 Add Cluster Identity, Partial-Failure Discovery & Cross-Cluster Routing (`FG-08`)
- **Current state & root gap:** [`src/internal/domain/models.go`](src/internal/domain/models.go#L34), [`src/internal/domain/ports.go`](src/internal/domain/ports.go#L8), and [`src/internal/infrastructure/k8s/TODO.md`](src/internal/infrastructure/k8s/TODO.md) highlight that `WorkerEndpoint` has no `ClusterID`, metrics maps are keyed by `ep.Name` alone (causing collisions if two clusters run identically named pods), and `EndpointDiscoveryPort` has no partial-failure semantics. In addition, an OSCAR cluster endpoint alone does not supply Kubernetes credentials or routable cross-cluster Pod IPs.
- **Affected files:**
  - `src/internal/domain/models.go`
  - `src/internal/domain/ports.go`
  - `src/internal/config/file_config.go`
  - `src/internal/infrastructure/k8s/endpoint_discovery.go`
  - `src/internal/infrastructure/k8s/TODO.md`
  - `src/internal/infrastructure/metrics/vllm_metrics_scraper.go`
  - `src/internal/application/picker_service.go`
  - `src/internal/application/autoscaler_service.go`
  - Provisional new file: `src/internal/infrastructure/k8s/multi_cluster_discovery.go`
- **Tasks:**
  - [x] Add `ClusterID` (and a collision-safe `Key()` such as `<clusterID>/<namespace>/<name>`) to `WorkerEndpoint` and `EndpointMetrics`; update `CollectAll`, `ActiveSelector`, and `AutoscalerOrchestrator` to key metrics by unique endpoint key rather than `ep.Name`.
  - [x] Evolve `EndpointDiscoveryPort` (or add cluster-scoped result wrappers) to return discovered endpoints alongside per-cluster errors, ensuring a transport error in one cluster never masks healthy clusters or reads as zero replicas.
  - [x] Define and validate the per-cluster Kubernetes access & reachability contract (explicit kubeconfig/context or cluster API endpoint + routable worker/ingress address per cluster), keeping credentials strictly isolated between clusters.
  - [x] Implement bounded concurrent multi-cluster querying with context cancellation (`multi_cluster_discovery.go`), reusing the hardened single-cluster adapter per target cluster.
  - [x] Add unit tests (identical pod names across two clusters, partial-failure cluster isolation, cancellation, unready worker exclusion, credential non-leakage) and an integration check verifying Envoy gateway reachability to remote cluster endpoints.
- **Acceptance criteria:** Multi-cluster pools route without pod-name/metric collisions, partial cluster outages degrade gracefully without triggering false scale-ups/downs, and gateway-to-remote-worker reachability is explicitly verified.

---

## Phase 6: Experimental Evaluation & Streaming TTFT Benchmarks

### 6.1 Build Reproducible Streaming TTFT & Interception Overhead Harness (`FG-09`, `EA1`)
- **Current state & root gap:** Only a single smoke-test script exists ([`examples/requests/curl-inference.sh`](examples/requests/curl-inference.sh)). As specified in [`benchmarks/TODO.md`](benchmarks/TODO.md) and Thesis Chapter 4, there is no automated benchmark harness to measure true streaming **TTFT** (*Time to First Token*), throughput/TPOT, interception layer overhead, or cold-start latency with reproducible raw data.
- **Affected files:**
  - `benchmarks/TODO.md`
  - `examples/requests/curl-inference.sh` (keep as simple smoke test)
  - New harness & tests under `benchmarks/` (e.g., `benchmarks/streaming_ttft.py` or Go benchmark CLI + local stream fixture tests)
- **Tasks:**
  - [x] Implement a streaming benchmark harness accepting explicit endpoint URL, model, prompt/output token sizes, concurrency, repetitions, random seed, warmup count, and request timeout (`benchmarks/streaming_ttft.py`, `benchmarks/run_matrix.py`).
  - [x] Parse OpenAI-compatible SSE streams (`data: {...}`) so **TTFT** is measured at the **first generated token chunk** (distinguishing HTTP headers, role-only frames, or usage/metadata-only events from actual token output), alongside end-to-end latency, inter-token latency/TPOT, throughput, HTTP/stream error counts (counting failures, never dropping them), and selected-worker evidence (`x-oscar-epp-*` / pod identity).
  - [x] Automate metadata capture per run (hardware specs, cluster/software versions, routing mode, workload parameters, and raw per-request samples) to satisfy experimental reproducibility requirements (`EA1`).
  - [x] Add deterministic local SSE stream fixture tests covering metadata-only chunks, normal first-token arrival, truncated/failed streams, and client timeouts (`benchmarks/test_streaming_ttft.py`).
  - [ ] Execute and record the Chapter 4 comparison matrix using identical workloads across paths:
    1. **Direct vLLM worker** baseline.
    2. **Envoy AI Gateway + EPP (`pass_through`)** to isolate `ext_proc` interception overhead (Thesis Sec. 4.2.2).
    3. **Envoy AI Gateway + EPP (`composite_score` / `least_kv_cache` / `least_queue_depth`)** under heterogeneous concurrent load across 2+ replicas (Thesis Sec. 4.2.1).
    4. **Elastic autoscaling & cold-start mitigation** separating warm steady-state latency from measured cold-start transitions.
    5. **Multi-cluster load distribution** across 2+ clusters (if Phase 5 testbed is available).
- **Acceptance criteria:** Fixture tests pass deterministically in CI/local runs, and reproducible JSON/CSV raw samples + summary tables exist for every scenario reported in Thesis Chapter 4.

---

## Phase 7: CI/CD Quality Gates, Test Coverage & Thesis Delivery Polish

### 7.1 Complete CI Pipeline & Test Coverage
- **Current state & root gap:** [`.github/workflows/format.yml`](.github/workflows/format.yml) only checks formatting. There is no automated CI workflow running `go test`, `go vet`, builds, or shell tests, and several Go packages (`metrics`, `oscar`, `autoscaler_service`, `extproc/server`) have partial or zero unit tests.
- **Affected files:**
  - `.github/workflows/` (add `ci.yml` or extend workflows)
  - `src/internal/infrastructure/metrics/vllm_metrics_scraper_test.go` (from Phase 2)
  - `src/internal/infrastructure/oscar/oscar_client_test.go` (from Phase 3)
  - `src/internal/application/autoscaler_service_test.go` (from Phase 4)
  - `src/internal/infrastructure/extproc/server_test.go`
  - `src/internal/config/settings_test.go`
- **Tasks:**
  - [ ] Add a GitHub Actions CI workflow executing `go vet ./...`, `go test -race ./...`, `go build ./cmd/epp ./cmd/oscar-im`, [`scripts/development/install-oscar-im.test.sh`](scripts/development/install-oscar-im.test.sh), and benchmark stream fixture tests on every PR/push.
  - [ ] Add unit tests for `extproc/server.go` (`/healthz`, read-only `/verify`, degraded/error status, `/v1/ext_proc/simulate`) and `config/settings.go` (`Validate()`).
- **Acceptance criteria:** All Go unit/race tests, builds, shell tests, and benchmark fixture tests pass automatically in CI.

### 7.2 Synchronize Repository Docs & Thesis Memory (`Ch. 3–5`, `Annex A`)
- **Current state & root gap:** Thesis Chapters 3 (*Diseño e Implementación*), 4 (*Evaluación Experimental*), and 5 (*Conclusiones y trabajos futuros*) plus Annex A (ODS table justifications) are still outlined in `TFM_MUCNAP_Llobera_Marc_2026-2027_v01` and must reflect **only** verified implemented behavior and measured results.
- **Affected files:**
  - `README.md`, `docs/README.md`, `src/**/README.md`
  - Subdirectory `TODO.md` files and inline `TODO(FG-xx / RB-xx)` comments (remove/archive only as each task is completed)
  - External thesis document (`TFM_MUCNAP_Llobera_Marc_2026-2027_v01`)
- **Tasks:**
  - [ ] Update package READMEs and root [`README.md`](README.md) with final architecture diagrams, config reference, autoscaling flags, multi-cluster configuration, and benchmark reproduction steps.
  - [ ] Close out completed `TODO(FG-xx / RB-xx)` markers and retire [`src/internal/application/TODO.md`](src/internal/application/TODO.md), [`src/internal/infrastructure/k8s/TODO.md`](src/internal/infrastructure/k8s/TODO.md), and [`benchmarks/TODO.md`](benchmarks/TODO.md) once verified.
  - [ ] Write Thesis Chapter 3 from the implemented Go architecture, Chapter 4 from Phase 6 raw benchmark artifacts (hardware/software platform, confidence/repetitions, TTFT, overhead, cold-start curves), Chapter 5 honestly scoping any deferred items (e.g., prefix-cache radix trees if not implemented in Phase 2), and complete the Annex A ODS justifications.
- **Acceptance criteria:** Zero stale `TODO` markers remain for closed work, and every architectural claim and metric in the thesis maps 1:1 to repository code and benchmark outputs.

---

## TFM Traceability Matrix

| TFM Objective (Proposal / Thesis Ch.) | Gap IDs | Phase | Primary Files | Current Status |
| :--- | :--- | :--- | :--- | :--- |
| Architecture & Gateway API Inference Extension decoupling (Ch. 2, 3.1) | `RB-02`, `FG-02` | Phases 1–2 | `grpc_server.go`, `aigateway-route.yaml`, `deployer.go`, `verify-fg02-e2e.sh` | Done (E2E verified; EG v1.9.3 `FailOpen` limitation & Ch. 5 prefix-cache future work documented) |
| Intelligent real-time EPP routing by KV-cache & queue saturation (Ch. 3.2) | `FG-01`, `FG-03`, `FG-04` | Phase 2 | `picker_service.go`, `endpoint_discovery.go`, `vllm_metrics_scraper.go` | Partial (`ActiveSelector` & ready-pod discovery done; bounded/strict telemetry pending) |
| Security & startup config hardening | `RB-01`, `RB-03` | Phase 1 | `endpoint_discovery.go`, `settings.go`, `epp-deployment.yaml` | Done |
| OSCAR control-plane lifecycle & FDL elastic autoscaling (Ch. 3.3) | `FG-06`, `FG-05`, `FG-07` | Phases 3–4 | `oscar_client.go`, `epp-deployment.yaml`, `deployer.go`, `autoscaler_service.go`, `worker_lifecycle.go`, `reconciliation_controller.go`, `server.go` | Done (`FG-06` REST + Secret, `FG-05` active autoscaling/cooldown, and `FG-07` background controller + read-only `/verify` + cold-start coalescing complete) |
| Cross-cluster inference federation (Proposal, Ch. 2.1.4, 3.1) | `FG-08` | Phase 5 | `models.go`, `ports.go`, `settings.go`, `multi_cluster_discovery.go` | Done |
| Experimental TTFT, interception overhead & cold-start evaluation (Ch. 4) | `FG-09`, `EA1` | Phase 6 | `benchmarks/streaming_ttft.py`, `benchmarks/run_matrix.py`, `benchmarks/test_streaming_ttft.py` | Harness done (live Ch. 4 runs pending target hardware) |
| CI quality gates, documentation & thesis completion (Ch. 3–5, Annex A) | CI, Docs | Phase 7 | `.github/workflows/`, `README.md`, `docs/` | Pending |
