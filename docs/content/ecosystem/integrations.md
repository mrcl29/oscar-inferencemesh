---
title: "Integrations"
description: "Exact APIs, CRDs, Helm charts, and upstream contracts between OSCAR InferenceMesh, OSCAR, KServe, Envoy Gateway, Envoy AI Gateway, and vLLM."
weight: 10
---

OSCAR InferenceMesh acts as the glue between five upstream systems. Every integration uses standard APIs, explicit versions, and clean fallback boundaries.

## Integration Matrix

| System               | Version / API                                                             | Direction                          | Exact Contract                                                                                                                                                                            |
| :------------------- | :------------------------------------------------------------------------ | :--------------------------------- | :---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **OSCAR**            | `v4.4+` REST API                                                          | EPP → OSCAR (read-only by default) | `GET /system/info`, `GET /system/services`, `GET /system/services/{name}` for live `[min_scale, max_scale]` bounds. `PUT /system/services` is fallback-only when `workloadScaler == nil`. |
| **KServe**           | `LLMInferenceService` (`serving.kserve.io/v1alpha2`, fallback `v1alpha1`) | EPP → K8s API (merge patch)        | `KServeWorkloadScaler` sends `application/merge-patch+json` with `{"spec":{"replicas":N}}` leaving `baseRefs`, `router.scheduler`, `template`, and labels intact.                         |
| **Envoy Gateway**    | `v1.9.3` (Helm chart `eg`)                                                | Data plane ↔ EPP                  | Translates `Gateway` and `InferencePool` into Envoy xDS config and invokes EPP over TLS gRPC `ext_proc` (`:9002`).                                                                        |
| **Envoy AI Gateway** | `v1.2.0` (Helm charts `aieg-crd`, `aieg`)                                 | Control/data plane                 | Translates `AIGatewayRoute` (`x-ai-eg-model`) and routes OpenAI-compatible `/v1/chat/completions` traffic to `InferencePool`.                                                             |
| **vLLM**             | Port `:8000` (`/metrics` & HTTP)                                          | EPP → Worker pods                  | Scrapes Prometheus v0/v1 gauges (`gpu_cache_usage_perc`, `cpu_cache_usage_perc`, `kv_cache_usage_perc`, `num_requests_waiting`, `num_requests_running`).                                  |

## OSCAR (`v4.4+`)

OSCAR is the **live, read-only single source of truth** for per-service `[min_scale, max_scale]` bounds:

- `min_replicas` and `max_replicas` were removed from `oscar-im`, `config.yaml`, and `epp-deployment.yaml`.
- On every autoscaling evaluation, `AutoscalerOrchestrator` fetches `ScaleBounds` via `OscarClientPort.GetService`.
- Authentication supports Bearer token (highest precedence) and Basic Auth.
- `NormalizeInClusterOscarEndpoint` automatically maps `localhost`, `127.0.0.1`, and `localhost.direct` to `http://oscar.oscar.svc.cluster.local:8080` when running inside Kubernetes.

## KServe (`LLMInferenceService`)

`cmd/epp/main.go` always wires `k8s.NewKServeWorkloadScaler(settings)` into `AutoscalerOrchestrator`:

- Probes `serving.kserve.io/v1alpha2` first and falls back transparently to `v1alpha1`.
- Executes a surgical JSON Merge Patch (`{"spec":{"replicas":N}}`) using `Content-Type: application/merge-patch+json`.
- Works in-cluster via the mounted ServiceAccount token and CA bundle (`RootCAs`, TLS 1.2+), or out-of-cluster via `kubectl` (used by `--self-check` or local CLI testing).
- Leaves unrelated fields (`baseRefs`, `router.scheduler`, `template`, labels, annotations) untouched.

## Envoy Gateway (`v1.9.3`) & Envoy AI Gateway (`v1.2.0`)

`oscar-im init` installs three OCI Helm charts:

1. `eg` — Envoy Gateway `v1.9.3`
2. `aieg-crd` — Envoy AI Gateway `v1.2.0` CRDs
3. `aieg` — Envoy AI Gateway `v1.2.0` controller

On Helm `v4+`, `--force-conflicts` is automatically enabled to prevent server-side apply ownership conflicts.

Dynamic multi-model discovery watches:

- **`AIGatewayRoute`:** Extracts model names from `x-ai-eg-model` header rules, falling back to the `oscar-inferencemesh.io/model` label.
- **`InferencePool`:** Matches resources labeled `app.kubernetes.io/part-of=oscar-inferencemesh` or referencing `endpointPickerRef.name=oscar-inferencemesh-epp`.

Because discovery is dynamic, `EPP_MODEL_NAME` is **not** injected into `epp-deployment.yaml` — a single EPP deployment serves every attached model.

{{< callout type="warning" title="Upstream Envoy Gateway v1.9.3 FailOpen Limitation" >}}
`InferencePool.spec.endpointPickerRef.failureMode: FailOpen` is declared in the manifest, but Envoy Gateway `v1.9.3` translates `InferencePool` as an `ORIGINAL_DST` cluster lacking `failure_mode_allow: true`. If EPP is scaled to `0`, Envoy returns HTTP `500` (`ext_proc_error_gRPC_error_14`). Once an EPP pod becomes ready again, traffic recovers cleanly to HTTP `200`.
{{< /callout >}}

## vLLM Workers

vLLM exposes Prometheus text exposition on `http://<worker-ip>:8000/metrics`. Both v0 and v1 metric naming conventions are supported so upgrades across vLLM versions require no EPP reconfiguration. See **[Routing & Telemetry]({{< relref "/architecture/routing-and-telemetry.md" >}})** for exact metric validation rules.

## Next Step

Explore how these components are arranged in **[Deployment Topologies]({{< relref "/ecosystem/deployment-topologies.md" >}})**.
