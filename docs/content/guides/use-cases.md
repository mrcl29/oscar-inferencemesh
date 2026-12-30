---
title: Use Cases
description: Five production deployment recipes covering telemetry-aware routing, scale-to-zero, multi-model serving, HA, and federation.
weight: 10
---

Five production patterns for OSCAR InferenceMesh. Each recipe lists what it does, how to configure it, and how to verify it.

| #   | Use Case                                                                                                          | Routing / Scaling Mode                                     | Key Resources                                                |
| :-- | :---------------------------------------------------------------------------------------------------------------- | :--------------------------------------------------------- | :----------------------------------------------------------- |
| 1   | [KV-cache and queue-aware multi-replica load balancing](#1-kv-cache-and-queue-aware-multi-replica-load-balancing) | `composite_score` / `least_kv_cache` / `least_queue_depth` | 2+ vLLM workers, `InferencePool`, EPP                        |
| 2   | [Serverless scale-to-zero and cold-start coalescing](#2-serverless-scale-to-zero-and-cold-start-coalescing)       | `active` autoscaler + `min_scale: 0`                       | OSCAR scale bounds, KServe `LLMInferenceService`             |
| 3   | [Multi-model shared EPP serving](#3-multi-model-shared-epp-serving)                                               | Dynamic route discovery                                    | Shared EPP, one `InferencePool` + `AIGatewayRoute` per model |
| 4   | [High-availability 2+ replica deployment](#4-high-availability-2-replica-deployment-with-pdb-and-lease-election)  | `--replicas 2+`, leader election                           | `PodDisruptionBudget`, `Lease` (`coordination.k8s.io/v1`)    |
| 5   | [Multi-cluster inference federation](#5-multi-cluster-inference-federation)                                       | Federated discovery                                        | `oscar-inferencemesh-epp-federation` Secret                  |

---

## 1. KV-Cache and Queue-Aware Multi-Replica Load Balancing

Route requests away from saturated vLLM workers using live Prometheus metrics instead of round-robin.

### How It Works

- EPP scrapes worker `/metrics` on port `8000` (bounded cache) and picks the lowest-scoring replica.
- Modes: `composite_score` (default), `least_kv_cache`, or `least_queue_depth`.
- If metrics are missing or stale past `metrics_max_age_sec`, EPP falls back to round-robin (`x-oscar-epp-telemetry: fallback_rr`). See [Routing & Telemetry]({{< relref "/architecture/routing-and-telemetry.md" >}}).

### Configure

```bash
oscar-im config set routing_mode composite_score
oscar-im config set metrics_scrape_timeout_sec 1.5
oscar-im config set metrics_max_age_sec 10
# Optional weights in config.yaml: weight_kv (1.0), weight_waiting (0.5), weight_running (0.1)

oscar-im init --namespace oscar-svc
oscar-im model add qwen2-5-05b-instruct --namespace oscar-svc
```

### Verify

```bash
curl -i -sS -X POST http://localhost:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -H 'x-ai-eg-model: qwen2-5-05b-instruct' \
  -d '{"model":"qwen2-5-05b-instruct","messages":[{"role":"user","content":"Hello"}],"max_tokens":16}' \
  | grep -i '^x-oscar-epp-'
```

Expected headers include `x-oscar-epp-mode: composite_score`, `x-oscar-epp-telemetry: fresh`, and `x-oscar-epp-selected-endpoint`.

---

## 2. Serverless Scale-to-Zero and Cold-Start Coalescing

Scale idle models down to `0` pods and coalesce concurrent cold-start requests while bounding wait time.

### How It Works

- Set `min_scale: 0` in the OSCAR service definition (see `examples/inference-models/qwen.yml`); EPP reads `[min_scale, max_scale]` live from OSCAR.
- On idle traffic, EPP scales `LLMInferenceService` `spec.replicas` down to `0` after cooldown and hysteresis checks. See [Autoscaling & Lifecycle]({{< relref "/architecture/autoscaling-and-lifecycle.md" >}}).
- On a request with `0` ready pods, concurrent demand coalesces into one wake-up and waits up to `worker_wait_timeout_sec` (default `30`s) before returning HTTP `503`.

### Configure

```bash
oscar-im config set worker_wait_timeout_sec 30
oscar-im config set kv_cache_upscale_threshold 0.80
oscar-im config set waiting_queue_upscale_threshold 5
# Optional in config.yaml: autoscaler_mode, downscale thresholds, scale_up/down_cooldown_sec, reconcile_interval_sec

oscar-im init --namespace oscar-svc
```

{{< callout type="important" >}}
Do not set `min_replicas`/`max_replicas` in `oscar-im` (rejected). Update `min_scale`/`max_scale` in OSCAR instead.
{{< /callout >}}

### Verify

```bash
oscar-im status --namespace oscar-svc --model qwen2-5-05b-instruct
```

Confirm live `min_scale`/`max_scale` bounds and current desired replicas match OSCAR.

---

## 3. Multi-Model Shared EPP Serving

Serve multiple models through one Gateway and one shared EPP Deployment with isolated per-model autoscaling.

### How It Works

- Each `oscar-im model add <model>` creates `<model>-pool` (`InferencePool`) and `<model>-ai-route` (`AIGatewayRoute` matching `x-ai-eg-model: <model>`).
- EPP discovers attached routes dynamically with independent cooldowns, bounds, and state per model.
- Disconnecting one model does not affect the others. See [Autoscaling & Lifecycle]({{< relref "/architecture/autoscaling-and-lifecycle.md" >}}).

### Configure

```bash
oscar-im init --namespace oscar-svc
oscar-im model add qwen2-5-05b-instruct --namespace oscar-svc
oscar-im model add llama-3-8b-instruct --namespace oscar-svc
oscar-im model remove llama-3-8b-instruct --namespace oscar-svc
```

### Verify

```bash
oscar-im model list --namespace oscar-svc
```

Shows each attached model's route status, ready workers, and discovered endpoints.

---

## 4. High-Availability 2+ Replica Deployment with PDB and Lease Election

Run two or more EPP replicas for zero-downtime rollouts and automatic autoscaler failover.

### How It Works

- `--replicas >= 2` creates a `PodDisruptionBudget` (`minAvailable: 1`); scaling back to `1` removes it.
- All replicas serve `ext_proc` routing concurrently (spread across hostnames when possible).
- A Kubernetes `Lease` (`oscar-inferencemesh-epp-leader`) elects one active autoscaler leader; standby replicas take over if it stops renewing.

### Configure

```bash
oscar-im init --replicas 2 --namespace oscar-svc
```

### Verify

```bash
kubectl -n oscar-svc get deploy,pdb,lease | grep oscar-inferencemesh-epp
oscar-im status --namespace oscar-svc --json | jq '.epp.verify.autoscaler | {leader_election_enabled, is_leader, leader_identity}'
```

Expected: `2/2` ready replicas, PDB with `MIN AVAILABLE: 1`, and one pod reporting `is_leader: true`.

---

## 5. Multi-Cluster Inference Federation

Aggregate healthy vLLM workers across multiple Kubernetes clusters behind one hub EPP while isolating unreachable clusters.

### How It Works

- Remote entries require `kube_api_server` (`https://`), `kube_ca_file`, `kube_token` or `kube_token_file`, and `routable_address` (`"pod_ip"` on flat cluster meshes, or an external IP/hostname + `routable_port`). Kubeconfig/context-only entries are rejected inside EPP.
- `oscar-im init` bundles credentials into `Secret/oscar-inferencemesh-epp-federation` with a SHA-256 annotation so rotations trigger a rollout.
- If a remote cluster goes offline, routing continues on healthy clusters and autoscaling pauses for safety. See [Multi-Cluster Federation]({{< relref "/architecture/multi-cluster-federation.md" >}}).

### Configure

Add clusters and list them under `defaults.federated_clusters` in `~/.config/oscar-im/config.yaml`:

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
  federated_clusters:
    - cluster-a
    - cluster-b
```

```bash
oscar-im init --namespace oscar-svc
```

### Verify

```bash
oscar-im status --namespace oscar-svc --json | jq '.epp.verify.autoscaler.cluster_discovery'
```

Routed responses to remote workers include `x-oscar-epp-selected-cluster: <cluster_id>`.
