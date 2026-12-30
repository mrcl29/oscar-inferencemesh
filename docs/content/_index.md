---
title: "OSCAR InferenceMesh"
description: "Telemetry-aware AI Gateway and Endpoint Picker (EPP) control plane integrating OSCAR serverless AI with KServe LLMInferenceService and Envoy AI Gateway."
---

**OSCAR InferenceMesh** replaces blind round-robin LLM forwarding with real-time, vLLM-telemetry-aware routing over TLS gRPC `ext_proc`, pairs dynamic multi-model Gateway discovery with surgical scale-to-zero elastic autoscaling bounded live by OSCAR, and packages Kubernetes deployment into the standalone `oscar-im` Go CLI.

<div class="feature-grid">
  <div class="feature-card">
    <h3>Telemetry-Aware Routing</h3>
    <p>Steers each request to the healthiest, least-saturated vLLM worker pod using <code>composite_score</code>, <code>least_kv_cache</code>, <code>least_queue_depth</code>, or <code>pass_through</code> with bounded singleflight Prometheus scraping.</p>
  </div>
  <div class="feature-card">
    <h3>OSCAR-Bounded Autoscaling</h3>
    <p>Reads live <code>[min_scale, max_scale]</code> bounds read-only from OSCAR v4.4+ and sends surgical <code>application/merge-patch+json</code> replica updates to KServe <code>LLMInferenceService</code> resources.</p>
  </div>
  <div class="feature-card">
    <h3>Standards-Based Data Plane</h3>
    <p>Integrates Envoy Gateway <code>v1.9.3</code>, Envoy AI Gateway <code>v1.2.0</code>, and Gateway API Inference Extension (<code>InferencePool</code>) over ephemeral ECDSA P-256 TLS gRPC <code>ext_proc</code> on port <code>9002</code>.</p>
  </div>
  <div class="feature-card">
    <h3>HA &amp; Multi-Cluster Ready</h3>
    <p>Supports multi-replica EPP deployments with a conditional <code>PodDisruptionBudget</code>, zero-<code>client-go</code> Kubernetes <code>Lease</code> leader election, and partial-failure-isolated multi-cluster discovery.</p>
  </div>
</div>

```mermaid
flowchart TD
    Client["Client / Application"] -->|"HTTP /v1/chat/completions"| Envoy["Envoy AI Gateway (dynamic port)"]
    Envoy <-->|"TLS gRPC ext_proc (:9002)"| EPP["Endpoint Picker (EPP Pod)"]
    EPP -.->|"Scrape /metrics (bounded cache)"| Workers["vLLM Worker Pods (:8000)"]
    EPP -.->|"Read [min_scale, max_scale]"| OSCAR["OSCAR v4.4+ REST API"]
    EPP -.->|"Merge-patch spec.replicas"| KServe["KServe LLMInferenceService"]
    EPP -.->|"Watch routes, pools & pods"| K8s["Kubernetes API (Local / Federated)"]
    Envoy -->|"Dynamic routing (x-gateway-destination-endpoint)"| Workers
```

## Quick Path

```bash
# 1. Build or install the oscar-im CLI (Go >= 1.26.0)
go build -C src -o oscar-im ./cmd/oscar-im

# 2. Provision Envoy Gateway, Envoy AI Gateway, and the hardened EPP pod
oscar-im init --no-build --epp-image <registry>/oscar-inferencemesh-epp:v0.1.0

# 3. Connect a deployed OSCAR / KServe model and verify health
oscar-im model add qwen2-5-05b-instruct
oscar-im status
```

Need every command, flag, and environment variable? Go straight to **[CLI & Configuration]({{< relref "/cli/_index.md" >}})**.

{{< callout type="important" title="Single Source of Truth for Scale Bounds" >}}
OSCAR is the live, read-only single source of truth for `[min_scale, max_scale]`. `min_replicas` and `max_replicas` are intentionally absent from `oscar-im`, `config.yaml`, and `epp-deployment.yaml`, and `oscar-im config set min_replicas|max_replicas` errors by design.
{{< /callout >}}
