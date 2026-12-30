---
title: Use Cases
description: Six actionable deployment and evaluation recipes covering telemetry-aware routing, scale-to-zero, multi-model serving, HA, federation, and A/B benchmarking.
weight: 10
---

Six production-oriented patterns for OSCAR InferenceMesh, each with exact commands, configuration snippets, and verification checks.

| #   | Use Case                                                                                                          | Routing / Autoscaler Mode                                  | Key Resources                                                                |
| :-- | :---------------------------------------------------------------------------------------------------------------- | :--------------------------------------------------------- | :--------------------------------------------------------------------------- |
| 1   | [KV-cache and queue-aware multi-replica load balancing](#1-kv-cache-and-queue-aware-multi-replica-load-balancing) | `composite_score` / `least_kv_cache` / `least_queue_depth` | 2+ vLLM workers, `InferencePool`, EPP                                        |
| 2   | [Serverless scale-to-zero and cold-start coalescing](#2-serverless-scale-to-zero-and-cold-start-coalescing)       | `active` autoscaler + `min_scale: 0`                       | OSCAR service bounds, `KServeWorkloadScaler`, `worker_wait_timeout_sec`      |
| 3   | [Multi-model shared EPP serving](#3-multi-model-shared-epp-serving)                                               | Dynamic `AIGatewayRoute` discovery                         | Shared EPP Deployment, one `InferencePool` + `AIGatewayRoute` per model      |
| 4   | [High-availability 2+ replica deployment](#4-high-availability-2-replica-deployment-with-pdb-and-lease-election)  | `--replicas 2+`, `EPP_LEADER_ELECTION=true`                | `PodDisruptionBudget`, `coordination.k8s.io/v1` `Lease`, topology spread     |
| 5   | [Multi-cluster inference federation](#5-multi-cluster-inference-federation)                                       | `MultiClusterDiscoveryAdapter`                             | `oscar-inferencemesh-epp-federation` Secret (`pod_ip` or `routable_address`) |
| 6   | [Controlled A/B performance evaluation](#6-controlled-ab-performance-evaluation)                                  | `direct_vllm` vs `pass_through` vs active modes            | `benchmarks/streaming_ttft.py`, `benchmarks/run_matrix.py`                   |

---

## 1. KV-Cache and Queue-Aware Multi-Replica Load Balancing

Route concurrent inference requests away from saturated vLLM workers by scoring real-time Prometheus gauges (`kv_cache_usage_perc`, `waiting_requests`, `running_requests`) instead of blind round-robin.

### Architecture Note

On each `ext_proc` `RequestHeaders` event, EPP scrapes reachable vLLM workers on port `8000` (bounded by `metrics_scrape_timeout_sec`, cached up to `metrics_max_age_sec`) and selects the lowest-scoring endpoint:

- **`composite_score` (default):** `kv * weight_kv + waiting * weight_waiting + running * weight_running` (defaults: `1.0`, `0.5`, `0.1`).
- **`least_kv_cache`:** selects the replica with the lowest KV-cache utilization.
- **`least_queue_depth`:** selects the replica with the fewest waiting requests.

If metrics are missing or stale beyond `metrics_max_age_sec`, EPP falls back gracefully to round-robin and reports `x-oscar-epp-telemetry: fallback_rr`.

### Configuration and Deployment

```bash
# Set routing mode and telemetry freshness bounds
oscar-im config set routing_mode composite_score
oscar-im config set metrics_scrape_timeout_sec 1.5
oscar-im config set metrics_max_age_sec 10

# Optional: tune weights in ~/.config/oscar-im/config.yaml (not in `config set`)
# defaults:
#   routing_mode: composite_score
#   weight_kv: 1.0
#   weight_waiting: 0.5
#   weight_running: 0.1

# Deploy/reconcile Envoy AI Gateway and EPP
oscar-im init --namespace oscar-svc

# Development helper: deploy 2 vLLM replicas of Qwen2.5-0.5B
./scripts/development/deploy-qwen-two-pods.sh --replicas 2

# Connect the model via InferencePool + AIGatewayRoute
oscar-im model add qwen2-5-05b-instruct --namespace oscar-svc
```

### Verification

```bash
# Inspect selected worker and telemetry freshness on a real request
curl -i -sS -X POST http://localhost:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -H 'x-ai-eg-model: qwen2-5-05b-instruct' \
  -d '{"model":"qwen2-5-05b-instruct","messages":[{"role":"user","content":"Hello"}],"max_tokens":16}' \
  | grep -i '^x-oscar-epp-'
```

Expected headers include `x-oscar-epp-mode: composite_score`, `x-oscar-epp-verified: true`, `x-oscar-epp-telemetry: fresh`, `x-oscar-epp-selected-worker: <pod-name>`, and `x-oscar-epp-selected-endpoint: <ip>:8000`.

---

## 2. Serverless Scale-to-Zero and Cold-Start Coalescing

Allow idle models to scale down to `0` worker pods while coalescing concurrent cold-start triggers and bounding request wait time before returning HTTP `503`.

### Architecture Note

- **OSCAR is the read-only source of truth** for `[min_scale, max_scale]`. When `min_scale: 0` is declared in the OSCAR service definition (for example `examples/inference-models/qwen.yml`), `ActiveAutoscalerPolicy` can scale the service down to `0` after `scale_down_cooldown_sec` when KV-cache stays at or below `kv_cache_downscale_threshold` and waiting queue is at or below `waiting_queue_downscale_threshold`.
- On an incoming request with `0` ready workers, EPP invokes the coalesced cold-start callback (`RequestColdStart`), which updates OSCAR (`PUT /system/services` with `oscar-inferencemesh.io/base-min-scale` and `oscar-inferencemesh.io/last-applied-min-scale` annotations so the original `min_scale` is preserved) and patches the KServe `LLMInferenceService` `spec.replicas` via `KServeWorkloadScaler` (surgical JSON Merge Patch touching only `spec.replicas`).
- Requests wait up to `worker_wait_timeout_sec` (default `30`s) for a worker to become Ready. If none become Ready in time, EPP returns HTTP `503` with body `no ready inference workers available`.

### OSCAR Model Manifest Snippet

```yaml
# examples/inference-models/qwen.yml (excerpt)
functions:
  oscar:
    - local:
        name: qwen2-5-05b-instruct
        image: ghcr.io/grycap/kserve-vllm-openai-cpu:v0.22.1
        script: script.sh
        cpu: "2.0"
        memory: 5.5Gi
        kserve:
          type: llm_inference
          llm_inference:
            runtime_image: ghcr.io/grycap/kserve-vllm-openai-cpu:v0.22.1
          storage_uri: "oci://ghcr.io/grycap/kserve-qwen2-5-05b-instruct:latest"
          min_scale: 0
          max_scale: 2
```

### Configuration and Deployment

```bash
# Configure upscale thresholds and wait timeout via CLI
oscar-im config set worker_wait_timeout_sec 30
oscar-im config set kv_cache_upscale_threshold 0.80
oscar-im config set waiting_queue_upscale_threshold 5

# Optional: tune downscale thresholds and cooldowns in ~/.config/oscar-im/config.yaml
# defaults:
#   autoscaler_mode: active
#   kv_cache_downscale_threshold: 0.30
#   waiting_queue_downscale_threshold: 0
#   scale_up_cooldown_sec: 30
#   scale_down_cooldown_sec: 120
#   reconcile_interval_sec: 10

oscar-im init --namespace oscar-svc
oscar-im status --namespace oscar-svc --model qwen2-5-05b-instruct
```

{{< callout type="important" >}}
Do not attempt to run `oscar-im config set min_replicas 0` or `max_replicas 2`. Those keys are rejected because OSCAR owns service scale bounds. Update `min_scale`/`max_scale` in OSCAR instead.
{{< /callout >}}

---

## 3. Multi-Model Shared EPP Serving

Serve multiple independent models through a single Envoy AI Gateway and a single shared EPP Deployment with isolated per-model routing and autoscaling state.

### Architecture Note

Each `oscar-im model add <model-name>` command creates:

1. An `InferencePool` (`<model>-pool`) selecting `app.kubernetes.io/name: <model>` and `kserve.io/component: workload`, referencing the shared `oscar-inferencemesh-epp` Service on gRPC TLS port `9002`.
2. An `AIGatewayRoute` (`<model>-ai-route`) matching header `x-ai-eg-model: <model>` and forwarding to `<model>-pool`.

EPP dynamically discovers all connected models from `AIGatewayRoute` resources in the namespace (`DynamicModelDiscovery`), maintaining independent `ModelAutoscalerState`, cooldowns, scale bounds, and cold-start coordinators per model.

### Commands

```bash
# Initialize shared gateway and EPP once
oscar-im init --namespace oscar-svc

# Connect multiple models deployed in OSCAR/KServe
oscar-im model add qwen2-5-05b-instruct --namespace oscar-svc
oscar-im model add llama-3-8b-instruct --namespace oscar-svc

# Verify connected vs unconnected models
oscar-im model list --namespace oscar-svc

# Inspect per-model autoscaler status and OSCAR scale bounds
oscar-im status --namespace oscar-svc

# Disconnect one model without touching others
oscar-im model remove llama-3-8b-instruct --namespace oscar-svc
```

For details on how the control loop discovers and isolates models, see [Autoscaling and Lifecycle]({{< relref "/architecture/autoscaling-and-lifecycle.md" >}}).

---

## 4. High-Availability 2+ Replica Deployment with PDB and Lease Election

Run two or more EPP replicas for zero-downtime node drains and active-passive autoscaler failover.

### Architecture Note

- When `--replicas >= 2`, `DeployEPP` automatically creates a `PodDisruptionBudget` (`oscar-inferencemesh-epp`) with `minAvailable: 1`. Scaling back to `1` deletes the PDB so node drains are never deadlocked.
- Every replica serves gRPC `ext_proc` and HTTP probes concurrently (`topologySpreadConstraints` prefers spreading across `kubernetes.io/hostname` with `maxSkew: 1` and `whenUnsatisfiable: ScheduleAnyway`).
- Background autoscaler reconciliation is gated by a zero-`client-go` Kubernetes `Lease` (`oscar-inferencemesh-epp-leader` in `coordination.k8s.io/v1`): `15s` lease duration, `5s` renewal interval, `2s` retry interval. Only the active leader executes scaling mutations; standby replicas continue serving `ext_proc` traffic and promote automatically if the leader stops renewing.

### Commands

```bash
# Deploy 2 EPP replicas (enables PDB + Lease leader election)
oscar-im init --replicas 2 --namespace oscar-svc

# Verify Deployment replicas, PDB, and Lease
kubectl -n oscar-svc get deploy oscar-inferencemesh-epp
kubectl -n oscar-svc get pdb oscar-inferencemesh-epp
kubectl -n oscar-svc get lease oscar-inferencemesh-epp-leader -o yaml

# Check leader identity in /verify via status JSON
oscar-im status --namespace oscar-svc --json | jq '.epp.verify.autoscaler | {leader_election_enabled, is_leader, leader_identity}'
```

---

## 5. Multi-Cluster Inference Federation

Aggregate healthy vLLM worker endpoints from multiple Kubernetes clusters behind a single EPP instance, isolating unreachable clusters from healthy ones.

### Addressing Modes

| Network Topology                                                              | `routable_address` Value                                             | Resulting Worker Endpoint                                                                    |
| :---------------------------------------------------------------------------- | :------------------------------------------------------------------- | :------------------------------------------------------------------------------------------- |
| Flat cluster-mesh / routable Pod CIDRs (e.g., Cilium ClusterMesh, Submariner) | `"pod_ip"`                                                           | Uses each remote Pod's `status.podIP` and container port (or `routable_port` override).      |
| Non-flat / isolated cluster networks (NAT, Ingress, LoadBalancer)             | Hostname or IP (e.g., `"203.0.113.10"` or `"cluster-b.example.com"`) | Uses `routable_address` paired with `routable_port` (defaults to worker port `8000` if `0`). |

### In-Cluster Federation Secret Requirements

{{< callout type="warning" >}}
Inside the EPP container (Alpine minimal image with no `kubectl` bundled), remote clusters **cannot** use `kubeconfig_path`/`kube_context` alone. Each remote entry must specify `kube_api_server` (valid `https://` URL), `kube_ca_file`, and either `kube_token` or `kube_token_file`. `oscar-im init` reads those files, bundles them into the `oscar-inferencemesh-epp-federation` Secret, rewrites paths to `/etc/oscar-im/federation/...`, and annotates the Deployment with a SHA-256 checksum so rotating credentials triggers a rollout.
{{< /callout >}}

### Configuration Example (`~/.config/oscar-im/config.yaml`)

```yaml
current_cluster: cluster-a
clusters:
  cluster-a:
    endpoint: https://oscar-a.example.org
    auth_token: "<token-a>"
    ssl_verify: true
    namespace: oscar-svc
  cluster-b:
    endpoint: https://oscar-b.example.org
    auth_token: "<token-b>"
    ssl_verify: true
    namespace: oscar-svc
    kube_api_server: https://k8s-b.example.org:6443
    kube_ca_file: /etc/oscar-im/certs/cluster-b-ca.crt
    kube_token_file: /etc/oscar-im/certs/cluster-b.token
    routable_address: "203.0.113.25" # or "pod_ip" on flat cluster meshes
    routable_port: 30080
defaults:
  namespace: oscar-svc
  model: qwen2-5-05b-instruct
  http_port: 9091
  grpc_port: 9002
  worker_wait_timeout_sec: 30
  routing_mode: composite_score
  federated_clusters:
    - cluster-a
    - cluster-b
```

Apply with:

```bash
oscar-im init --namespace oscar-svc
```

Verify per-cluster discovery health with `oscar-im status --json` or `GET /verify` (inspect `autoscaler.cluster_discovery`). Responses routed to a federated worker include `x-oscar-epp-selected-cluster: <cluster_id>`.

---

## 6. Controlled A/B Performance Evaluation

Isolate `ext_proc` interception overhead and compare routing strategies under identical seeded prompts using `benchmarks/run_matrix.py`.

### Workflow

1. Run `direct_vllm` against a worker pod (port-forwarded or directly reachable) as the latency baseline.
2. Run `gateway_pass_through` with `routing_mode: pass_through` to isolate Envoy AI Gateway + `ext_proc` overhead.
3. Run active modes (`composite_score`, `least_kv_cache`, `least_queue_depth`) against 2+ replicas with concurrent load.
4. Measure cold starts separately with `--phase cold_start` so warm and cold distributions are never mixed.

```bash
python3 benchmarks/run_matrix.py \
  --model qwen2-5-05b-instruct \
  --target direct_vllm:direct=http://localhost:8000/v1/chat/completions \
  --target gateway_pass_through:pass_through=http://localhost:8080/v1/chat/completions \
  --target gateway_composite_score:composite_score=http://localhost:8080/v1/chat/completions \
  --prompt-tokens 64 \
  --max-tokens 64 \
  --concurrency 4 \
  --repetitions 20 \
  --warmup 4 \
  --seed 42 \
  --output-dir results/ab-matrix
```

The matrix runner verifies that every scenario shares the exact same `prompt_sha256` and emits `matrix_summary.json` (with `overhead_vs_direct_vllm` deltas) and `matrix_summary.md`. See [Benchmarking and Testing]({{< relref "/guides/benchmarking-and-testing.md" >}}) for full semantics.
