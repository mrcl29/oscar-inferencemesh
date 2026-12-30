# OSCAR InferenceMesh

**OSCAR InferenceMesh** is an intelligent, low-latency AI Gateway and Endpoint Picker (EPP) control plane that integrates **OSCAR** serverless AI computing with **KServe** `LLMInferenceService` workloads, **Envoy Gateway**, and **Envoy AI Gateway**.

It replaces blind round-robin forwarding with real-time, vLLM-telemetry-aware routing over TLS gRPC `ext_proc`, pairs dynamic multi-model Gateway discovery with surgical scale-to-zero elastic autoscaling bounded live by OSCAR, and packages the entire Kubernetes deployment workflow into a standalone Go CLI (`oscar-im`) with embedded manifests.

## Core Capabilities

- **Telemetry-aware inference routing:** Selects the healthiest, least-saturated vLLM worker pod using `composite_score` (default), `least_kv_cache`, `least_queue_depth`, or `pass_through`, with strict Prometheus validation, bounded singleflight scraping, and deterministic round-robin fallback.
- **Standards-based `InferencePool` + TLS gRPC `ext_proc`:** Attaches the in-cluster EPP (`oscar-inferencemesh-epp:9002`) via Gateway API Inference Extension (`InferencePool.spec.endpointPickerRef`) with full-duplex streamed bodies, `RawValue` header mutations, `envoy.lb` dynamic metadata, and anti-spoofing override/removal of caller-supplied destination headers.
- **OSCAR-bounded elastic autoscaling & scale-to-zero:** Reads live `[min_scale, max_scale]` bounds from the OSCAR v4.4+ REST API (read-only) and surgically patches KServe `LLMInferenceService` `spec.replicas` via `application/merge-patch+json`, with hysteresis thresholds, three-timer `ScaleDownCooldown` idle protection, and concurrent cold-start coalescing.
- **Dynamic multi-model discovery:** Shares a single EPP deployment across every connected model by watching `AIGatewayRoute` (`x-ai-eg-model`) and `InferencePool` resources in Kubernetes.
- **High availability & multi-cluster federation:** Supports multi-replica EPP deployments with a conditional `PodDisruptionBudget` and Kubernetes `Lease` leader election (`--replicas 2`), plus isolated, partial-failure-tolerant multi-cluster discovery using collision-safe `<clusterID>/<namespace>/<name>` keys.
- **Standalone CLI & interactive TUI:** Ships `oscar-im` with `//go:embed` Kubernetes manifests, dynamic Gateway endpoint discovery (including Kind port mappings), SHA-256 Secret checksum rollouts, and a Bubble Tea configuration TUI (`oscar-im config`).
- **Reproducible streaming benchmarks:** Includes a Python 3 stdlib-only SSE benchmark harness (`benchmarks/`) measuring true first-token TTFT, TPOT, end-to-end latency, throughput, routing headers, and error counts.

## Architecture & Ecosystem

```mermaid
flowchart TD
    Client["Client / Application"] -->|"HTTP /v1/chat/completions"| Envoy["Envoy AI Gateway (dynamic port)"]
    Envoy <-->|"TLS gRPC ext_proc (:9002)"| EPP["Endpoint Picker (EPP Pod)"]
    EPP -.->|"Scrape /metrics (bounded cache)"| Replicas["vLLM Worker Pods (:8000)"]
    EPP -.->|"Read [min_scale, max_scale]"| OSCAR["OSCAR v4.4+ REST API"]
    EPP -.->|"Merge-patch spec.replicas"| KServe["KServe LLMInferenceService"]
    EPP -.->|"Discover pods, routes & pools"| K8s["Kubernetes API (Local / Federated)"]
    Envoy -->|"Dynamic routing (x-gateway-destination-endpoint)"| Replicas
```

| Component                                                  | Role                                                                                                                                                                                                           |
| :--------------------------------------------------------- | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Envoy Gateway (`v1.9.3`) & Envoy AI Gateway (`v1.2.0`)** | Ingress data plane handling `Gateway`, `AIGatewayRoute`, `InferencePool`, API schema routing (`x-ai-eg-model`), and dynamic forwarding to the selected worker pod.                                             |
| **Endpoint Picker (`epp`)**                                | Hardened non-root (`65532:65532`), read-only Kubernetes Pod serving TLS gRPC `ext_proc` (`:9002`) and HTTP probes/verification (`:9091`: `/healthz`, `/livez`, `/readyz`, `/verify`, `/v1/ext_proc/simulate`). |
| **OSCAR Control Plane (`v4.4+`)**                          | Live single source of truth for per-service `[min_scale, max_scale]` bounds and serverless model metadata (`GET /system/info`, `GET /system/services`, `GET /system/services/{name}`).                         |
| **KServe (`LLMInferenceService`)**                         | Manages vLLM worker pods and `router-scheduler`; patched surgically on `spec.replicas` (`serving.kserve.io/v1alpha2`, fallback `v1alpha1`) by EPP's `KServeWorkloadScaler`.                                    |
| **vLLM Workers (`:8000`)**                                 | Serve OpenAI-compatible `/v1/chat/completions` inference and expose v0/v1 Prometheus gauges on `/metrics`.                                                                                                     |
| **`oscar-im` CLI**                                         | Operator CLI (`v0.1.0`) managing Gateway/EPP lifecycle, model route attachment, cluster inspection, and YAML/TUI configuration.                                                                                |

> [!NOTE] > **Upstream Envoy Gateway `v1.9.3` `FailOpen` note:** `InferencePool` declares `failureMode: FailOpen`, but Envoy Gateway `v1.9.3` + AI Gateway `v1.2.0` translates `InferencePool` to an `ORIGINAL_DST` cluster without `failure_mode_allow: true`. Scaling EPP to `0` returns HTTP `500` until Envoy Gateway adds translation support; traffic recovers cleanly to HTTP `200` when EPP returns.

## Prerequisites & Minimum Versions

Run `./scripts/production/install-dependencies.sh --check-only` to audit installed host tools and versions.

### Host & Build Dependencies

| Dependency                 | Minimum Version                              | Requirement       | Purpose                                                             |
| :------------------------- | :------------------------------------------- | :---------------- | :------------------------------------------------------------------ |
| `kubectl`                  | `>= v1.31` (installer default `v1.31.2`)     | Required          | Kubernetes cluster management and manifest reconciliation           |
| `helm`                     | `>= v3.8` (`v3` and `v4` supported)          | Required          | OCI chart deployment (`--force-conflicts` auto-enabled on Helm v4+) |
| `envsubst` (`gettext`)     | Any modern release                           | Required          | Manifest templating in shell scripts                                |
| `curl` & `ca-certificates` | Any modern release                           | Required          | Downloads, HTTPS/OCI checks, and inference smoke tests              |
| `bash`                     | `>= 4.0`                                     | Required          | Production and development automation scripts                       |
| `Go`                       | `>= 1.26.0` (per [`src/go.mod`](src/go.mod)) | Build from source | Compiling `oscar-im` and `epp`                                      |
| `Docker`                   | `>= 20.10` (BuildKit)                        | Optional          | Local EPP image builds (skip with `--no-build --epp-image <image>`) |
| `kind`                     | `>= v0.27.0` (installer default `v0.27.0`)   | Optional          | Local Kubernetes development clusters                               |
| `Hugo`                     | Recent release (`v0.110+`)                   | Optional          | Previewing or building the `docs/` website                          |

### Cluster Platform Components

| Component          | Version                                         | Notes                                                                                     |
| :----------------- | :---------------------------------------------- | :---------------------------------------------------------------------------------------- |
| `Kubernetes`       | `>= v1.31`                                      | Target cluster hosting OSCAR and KServe                                                   |
| `OSCAR`            | `v4.4+`                                         | Reachable REST endpoint providing service definitions and `[min_scale, max_scale]` bounds |
| `KServe`           | `LLMInferenceService` (`v1alpha2` / `v1alpha1`) | Worker lifecycle CRD patched surgically by EPP                                            |
| `Envoy Gateway`    | `v1.9.3`                                        | Provisioned automatically by `oscar-im init`                                              |
| `Envoy AI Gateway` | `v1.2.0`                                        | Provisioned automatically by `oscar-im init` (CRDs + controller)                          |

## Quick Start

### 1. Install Host Dependencies

```bash
./scripts/production/install-dependencies.sh
```

### 2. Build or Install `oscar-im`

```bash
# Build into src/bin/oscar-im
go build -C src -o bin/oscar-im ./cmd/oscar-im

# Or install into ~/.local/bin/oscar-im and add it to PATH
./scripts/development/install-oscar-im.sh
```

### 3. Initialize the Mesh

`oscar-im init` provisions Envoy Gateway + Envoy AI Gateway via Helm and deploys EPP natively as a hardened Kubernetes Pod & Service with `/livez` and `/readyz` probes and SHA-256 Secret checksum reconciliation:

```bash
# Local development (builds deploy/Dockerfile.epp; loads into Kind only when current-context is kind-<cluster>)
oscar-im init

# Production without local Docker (use a pinned registry image)
oscar-im init --no-build --epp-image <registry>/oscar-inferencemesh-epp:v0.2.0

# High availability (2 replicas + PodDisruptionBudget + Kubernetes Lease leader election)
oscar-im init --replicas 2 --no-build --epp-image <registry>/oscar-inferencemesh-epp:v0.2.0

# Optional fixed NodePort (default 0 lets Kubernetes auto-assign and oscar-im discovers the endpoint dynamically)
oscar-im init --gateway-service-type NodePort --gateway-node-port 30880
```

### 4. Attach a Model & Verify Status

```bash
# Connect a deployed OSCAR/KServe model via InferencePool + AIGatewayRoute
oscar-im model add qwen2-5-05b-instruct

# Inspect Kubernetes, OSCAR, workers, Gateway, routes, and EPP /verify health
oscar-im status
# Machine-readable JSON output
oscar-im status --json
```

### 5. Send a Test Request

```bash
# Smoke test against the Gateway endpoint printed by `oscar-im init` / `model add`
./examples/requests/curl-inference.sh "Explain hexagonal architecture in two sentences."

# Live-cluster FG-02 routing, anti-spoofing, flip, outage/recovery, and 0-worker 503 suite
./scripts/development/verify-fg02-e2e.sh
```

### 6. Restart or Tear Down

```bash
# Recreate EPP while keeping Envoy Gateway and AI Gateway installed
oscar-im restart --keep-gateway

# Remove EPP, model routes, Gateway data plane, and Helm releases
oscar-im remove
```

## CLI & Configuration At a Glance

### `oscar-im` Commands

| Command               | Aliases            | Purpose                                                                                                          |
| :-------------------- | :----------------- | :--------------------------------------------------------------------------------------------------------------- |
| `init`                | —                  | Provision Envoy Gateway, Envoy AI Gateway, Gateway data plane, and hardened EPP Pod/Service/RBAC/Secrets.        |
| `model add [name]`    | `connect`          | Create `InferencePool` + `AIGatewayRoute` attaching a model to `oscar-inferencemesh-epp`.                        |
| `model remove [name]` | `disconnect`, `rm` | Delete the model's `InferencePool`, `AIGatewayRoute`, and any legacy backends.                                   |
| `model list`          | `ls`               | List connected models and warn about unconnected OSCAR/KServe models.                                            |
| `status`              | `info`, `check`    | Print 6-section health/diagnostic report (or `--json` `MeshStatusReport`).                                       |
| `remove`              | —                  | Tear down legacy policy, EPP resources, and (unless `--keep-gateway`/`--skip-gateway`) routes and Gateway stack. |
| `restart`             | —                  | Run `remove` followed by `init` with the same flags.                                                             |
| `config [subcommand]` | —                  | Launch the interactive Bubble Tea TUI (no args) or run `view`, `path`, `use`, `import`, `set`, `help`.           |
| `version`             | `-v`, `--version`  | Print `oscar-im CLI version 0.1.0`.                                                                              |
| `help`                | `-h`, `--help`     | Print top-level usage and command list.                                                                          |

### `epp` Binary Flags

| Flag           | Default | Purpose                                                                                                  |
| :------------- | :------ | :------------------------------------------------------------------------------------------------------- |
| `--self-check` | `false` | Run one-shot reconciliation, verification report, and simulated routing decision as JSON, then exit `0`. |
| `--port <int>` | `0`     | Override `EPP_HTTP_PORT` (when `> 0`) before startup validation.                                         |

### Configuration Precedence & OSCAR Scale Bounds

1. **CLI flags** (highest precedence)
2. **Environment variables** (`EPP_*`, `OSCAR_*`, `GATEWAY_*`)
3. **Persistent YAML file** (`$OSCAR_IM_CONFIG` > `$INFERENCEMESH_CONFIG` > `$XDG_CONFIG_HOME/oscar-im/config.yaml` > `~/.config/oscar-im/config.yaml` > legacy `~/.config/inferencemesh/config.yaml`, written with `0600` permissions)
4. **Built-in defaults** (lowest precedence)

`oscar-im config set <key> <value>` supports **10 keys**: `model`, `namespace`, `http_port`, `grpc_port`, `worker_wait_timeout_sec`, `routing_mode`, `metrics_scrape_timeout_sec`, `metrics_max_age_sec`, `kv_cache_upscale_threshold`, and `waiting_queue_upscale_threshold`.

> [!IMPORTANT] > `min_replicas` and `max_replicas` are **not** configured in `oscar-im` or `epp-deployment.yaml`. Setting them via `oscar-im config set` is intentionally rejected because **OSCAR is the live single source of truth** for per-service `[min_scale, max_scale]` bounds. Advanced tuning fields (`weight_kv`, `weight_waiting`, `weight_running`, `autoscaler_mode`, `kv_cache_downscale_threshold`, `waiting_queue_downscale_threshold`, `scale_up_cooldown_sec`, `scale_down_cooldown_sec`, `reconcile_interval_sec`, `federated_clusters`) are set in `config.yaml` or via environment variables.

## Routing Modes & Elastic Autoscaling

| Mode (`EPP_ROUTING_MODE`)     | Selection Rule                                                                      | Notes                                                           |
| :---------------------------- | :---------------------------------------------------------------------------------- | :-------------------------------------------------------------- |
| `composite_score` _(default)_ | Lowest `kv * w_kv + waiting * w_waiting + running * w_running`                      | Default weights: `1.0` / `0.5` / `0.1` (`EPP_WEIGHT_*`).        |
| `least_kv_cache`              | Lowest `vllm:kv_cache_usage_perc` / `gpu_cache_usage_perc` / `cpu_cache_usage_perc` | Minimizes KV-cache pressure across replicas.                    |
| `least_queue_depth`           | Lowest `vllm:num_requests_waiting` (request count)                                  | Minimizes queued request backlog.                               |
| `pass_through`                | Leaves destination selection unobserved/baseline                                    | Used to isolate `ext_proc` interception overhead in benchmarks. |

Active autoscaling (`EPP_AUTOSCALER_MODE=active`, default; `no_op` available as baseline) runs on a background ticker (`EPP_RECONCILE_INTERVAL_SEC=10`), keeps `GET /verify` strictly read-only, pauses scaling on partial multi-cluster outages, coalesces concurrent cold-start demand into a single scale-up, and enforces a three-timer `ScaleDownCooldown` (`120s` default) covering post-scale-down, post-scale-up, and idle grace periods (reset on request routing, worker readiness transitions, and active running/waiting metrics).

## Common Use Cases

1. **KV-cache & queue-aware multi-replica load balancing:** Steer concurrent chat completions away from saturated vLLM workers in real time.
2. **Serverless scale-to-zero & cold-start coalescing:** Keep OSCAR `min_scale: 0`, coalesce concurrent wake-up requests into one KServe scale-up, and return `503` only if readiness times out.
3. **Shared multi-model serving:** Route multiple models through one EPP pod via dynamic `AIGatewayRoute` and `InferencePool` discovery with isolated per-model cooldowns.
4. **High-availability production serving:** Run `--replicas 2` with a `PodDisruptionBudget` (`minAvailable: 1`) and Kubernetes `Lease` leader election for single-active autoscaling.
5. **Multi-cluster inference federation:** Aggregate workers across remote Kubernetes clusters with isolated credentials, collision-safe keys, and partial-failure tolerance.
6. **Controlled TTFT & overhead benchmarking:** Compare direct vLLM, `pass_through`, and active routing under identical seeded workloads with `benchmarks/run_matrix.py`.

## Repository Layout

| Path                                     | Purpose                                                                                                                                       |
| :--------------------------------------- | :-------------------------------------------------------------------------------------------------------------------------------------------- |
| [`src/`](src/)                           | Go module implementing `oscar-im` CLI, `epp` daemon, Clean/Hexagonal Architecture layers, embedded K8s manifests, unit tests, and E2E suites. |
| [`deploy/`](deploy/)                     | Multi-stage `Dockerfile.epp` container definition (static Go binary on non-root Alpine `3.20`).                                               |
| [`scripts/`](scripts/)                   | Automation scripts for production (`scripts/production/`) and local Kind/OSCAR development (`scripts/development/`).                          |
| [`examples/`](examples/)                 | Sample OSCAR FDL model (`qwen.yml`), KServe `LLMInferenceService`, Gateway/Route templates, and `curl-inference.sh`.                          |
| [`benchmarks/`](benchmarks/)             | Python 3 stdlib-only SSE streaming TTFT benchmark harness (`streaming_ttft.py`, `run_matrix.py`, fixture tests).                              |
| [`docs/`](docs/)                         | Complete self-contained Hugo documentation site and original proposal PDF (`Initial_Proposal_ES.pdf`).                                        |
| [`TESTING.md`](TESTING.md)               | E2E verification plan mapped to `src/e2e/` (`//go:build e2e`).                                                                                |
| [`TODO.md`](TODO.md)                     | Master roadmap and TFM traceability matrix.                                                                                                   |
| [`MANUAL_TESTING.md`](MANUAL_TESTING.md) | Local step-by-step manual testing runbook (untracked workspace file, if present).                                                             |

## Full Documentation Website (Hugo)

The complete documentation — including architecture deep dives, Mermaid sequence/flow diagrams, step-by-step use cases, operations & troubleshooting, and exhaustive CLI, configuration, API, Kubernetes, and script references — lives in [`docs/`](docs/) as a self-contained [Hugo](https://gohugo.io/) site.

```bash
# Serve locally with live reload at http://localhost:1313/
hugo server --source docs -D

# Build static HTML into docs/public/
hugo --source docs --minify
```

Sections include: **Getting Started**, **Ecosystem**, **Architecture**, **Guides & Use Cases**, and **Complete Reference** (`oscar-im`, `epp`, config & JSON schemas, HTTP/gRPC/OSCAR protocols, Kubernetes resources, and scripts/examples). See [`docs/README.md`](docs/README.md) for layout details.

## Testing & Verification

```bash
# Go unit & race tests (excludes //go:build e2e)
go test -C src -race ./...

# Offline E2E suites (subprocess CLI + loopback TLS/gRPC/HTTP/SSE)
go test -C src -tags=e2e -v ./e2e/...

# Live-cluster E2E suite (requires active Kubernetes + Envoy AI Gateway + OSCAR)
E2E_LIVE_CLUSTER=1 go test -C src -tags=e2e -v ./e2e/... -run TestE2E_LiveClusterSuite

# Python benchmark & development utility tests (stdlib only)
PYTHONPATH=benchmarks python3 -m unittest discover -s benchmarks -p 'test_*.py' -v
PYTHONPATH=scripts/development/utils python3 -m unittest discover -s scripts/development/utils -p 'test_*.py' -v

# Shell script unit tests
bash scripts/development/install-oscar-im.test.sh
bash scripts/development/install-oscar-prereqs.test.sh
```
