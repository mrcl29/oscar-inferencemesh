---
title: "Overview"
description: "Why OSCAR InferenceMesh exists, its core capabilities, and how oscar-im and epp divide responsibilities."
weight: 10
---

**OSCAR InferenceMesh** is an intelligent AI Gateway and Endpoint Picker (EPP) control plane that connects **OSCAR** serverless AI computing with **KServe** `LLMInferenceService` workloads, **Envoy Gateway**, and **Envoy AI Gateway**.

Standard Kubernetes load balancing distributes LLM requests blindly (round-robin or random). Because LLM inference latency is dominated by **KV-cache memory saturation** and **waiting request queues**, blind balancing sends new prompts to overloaded replicas while idle replicas sit underutilized. OSCAR InferenceMesh closes that gap without modifying vLLM or Envoy.

## Two Binaries, One Go Module

The Go module `github.com/grycap/oscar-inferencemesh/src` (Go `>= 1.26.0`) builds two focused executables:

| Binary                    | Entry Point                | Role                                                                                                                                                                                | Runs Where                                     |
| :------------------------ | :------------------------- | :---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | :--------------------------------------------- |
| **`oscar-im`** (`v0.1.0`) | `src/cmd/oscar-im/main.go` | Operator CLI and Bubble Tea TUI managing Gateway/EPP deployment, model attachment (`InferencePool` + `AIGatewayRoute`), config YAML, and status diagnostics.                        | Operator workstation / CI runner               |
| **`epp`**                 | `src/cmd/epp/main.go`      | Hardened non-root (`65532:65532`) daemon serving TLS gRPC `ext_proc` (`:9002`), health/verification HTTP (`:9091`), telemetry scraping, dynamic discovery, and elastic autoscaling. | Kubernetes cluster (`oscar-inferencemesh-epp`) |

## Core Capabilities

| Capability                            | How It Works                                                                                                                                                                                        |
| :------------------------------------ | :-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Telemetry-aware routing**           | Scrapes vLLM v0/v1 Prometheus gauges (`/metrics`) and picks the optimal worker using `composite_score` (default), `least_kv_cache`, `least_queue_depth`, or `pass_through`.                         |
| **Dynamic multi-model discovery**     | A single EPP deployment watches `AIGatewayRoute` (`x-ai-eg-model`) and `InferencePool` resources across the cluster — no `EPP_MODEL_NAME` hardcoding required.                                      |
| **OSCAR-bounded elastic autoscaling** | Reads live `[min_scale, max_scale]` bounds from OSCAR v4.4+ (read-only) and patches KServe `LLMInferenceService` `spec.replicas` with hysteresis, three-timer cooldowns, and cold-start coalescing. |
| **Hardened TLS `ext_proc`**           | Serves all 6 Envoy `ext_proc` phases over ephemeral ECDSA P-256 TLS 1.2+ (`h2` ALPN), strips spoofed `x-gateway-destination-endpoint` headers, and emits `envoy.lb` dynamic metadata.               |
| **HA & multi-cluster federation**     | Runs active-passive autoscaling with zero-`client-go` Kubernetes `Lease` leader election (`--replicas 2` + `PodDisruptionBudget`) and partial-failure-tolerant multi-cluster discovery.             |
| **Self-contained CLI deployment**     | Embeds Kubernetes manifests via `//go:embed`, discovers Gateway endpoints dynamically (including Kind `docker port`), and triggers rollouts on Secret changes using SHA-256 annotations.            |

## Key Design Decisions

- **OSCAR is read-only for bounds:** `min_replicas` and `max_replicas` were removed from `oscar-im`, `config.yaml`, and `epp-deployment.yaml`. Setting them via `oscar-im config set min_replicas|max_replicas` fails intentionally so scaling bounds never drift from OSCAR service definitions.
- **KServe is the primary scaling target:** `cmd/epp/main.go` always wires `k8s.NewKServeWorkloadScaler(settings)` into `AutoscalerOrchestrator` to send surgical JSON Merge Patches (`application/merge-patch+json`, `{"spec":{"replicas":N}}`) to `LLMInferenceService`. `oscar.ControlPlaneAdapter.ApplyScalingDecision` (`PUT /system/services`) is only a fallback when `workloadScaler == nil`.
- **Zero `client-go` dependency:** Kubernetes API interactions, `Lease` leader election, and `LLMInferenceService` patching use Go's standard `net/http` client with the mounted ServiceAccount CA bundle (`RootCAs`, TLS 1.2+), keeping the binary small and free of heavy dependency trees.
- **Decoupled Gateway NodePort:** `--gateway-node-port` / `GATEWAY_NODE_PORT` defaults to `0` (Kubernetes auto-assign). `ResolveGatewayEndpoint` discovers `LoadBalancer`, `NodePort` (including Kind host ports), or `ClusterIP` automatically.

{{< callout type="note" title="Known Upstream Envoy Gateway v1.9.3 Behavior" >}}
Although `InferencePool` declares `endpointPickerRef.failureMode: FailOpen`, Envoy Gateway `v1.9.3` with Envoy AI Gateway `v1.2.0` translates it into an `ORIGINAL_DST` cluster lacking `failure_mode_allow: true`. Scaling EPP to `0` returns HTTP `500` (`ext_proc_error_gRPC_error_14`), and traffic recovers cleanly to HTTP `200` as soon as EPP returns.
{{< /callout >}}

## Core Dependencies (`src/go.mod`)

| Package                                        | Version   | Purpose                                              |
| :--------------------------------------------- | :-------- | :--------------------------------------------------- |
| `github.com/charmbracelet/bubbletea`           | `v1.3.10` | Interactive configuration TUI (`oscar-im config`)    |
| `github.com/charmbracelet/bubbles`             | `v1.0.0`  | TUI input and list components                        |
| `github.com/charmbracelet/lipgloss`            | `v1.1.0`  | Terminal styling and layout                          |
| `github.com/envoyproxy/go-control-plane/envoy` | `v1.40.0` | Envoy `ext_proc` v3 protobuf contracts               |
| `github.com/mattn/go-isatty`                   | `v0.0.20` | Interactive TTY detection for TUI vs. plain output   |
| `google.golang.org/grpc`                       | `v1.85.0` | Bidirectional streaming gRPC `ext_proc` server       |
| `gopkg.in/yaml.v3`                             | `v3.0.1`  | Persistent `config.yaml` and federation YAML parsing |

## Next Step

Proceed to **[Installation]({{< relref "/getting-started/installation.md" >}})** to prepare your workstation and target cluster, or jump straight to **[Quick Start]({{< relref "/getting-started/quickstart.md" >}})** if your tools are already installed.
