---
title: "Hexagonal Architecture"
description: "Ports, adapters, application orchestrators, and package boundaries inside src/internal/."
weight: 10
---

The EPP control plane follows **Clean / Hexagonal Architecture**: business rules for endpoint picking, telemetry freshness, cooldowns, and cold-start coordination live inside dependency-free `domain` and `application` packages, isolated from Envoy protobufs, HTTP clients, and Kubernetes CRDs.

## Layer Diagram

```mermaid
flowchart TB
    subgraph Entrypoints["cmd/ (Composition Roots)"]
        EPPMain["cmd/epp/main.go"]
        CLIMain["cmd/oscar-im/main.go"]
    end

    subgraph InfraIn["Driving Adapters (infrastructure/extproc)"]
        GRPC["GrpcExtProcServer (:9002)"]
        HTTP["HTTP Server (:9091)<br/>/healthz /livez /readyz /verify"]
    end

    subgraph App["Application Layer (internal/application)"]
        Picker["EndpointPickerService<br/>(picker_service.go)"]
        Scaler["AutoscalerOrchestrator<br/>ActiveAutoscalerPolicy / NoOpAutoscalerPolicy"]
        Recon["ReconciliationController<br/>(reconciliation_controller.go)"]
        Cold["ColdStartCoordinator<br/>(worker_lifecycle.go)"]
    end

    subgraph Domain["Domain Core (internal/domain — zero external deps)"]
        Models["models.go<br/>WorkerEndpoint, EndpointMetrics,<br/>RoutingDecision, ScalingDecision, ScaleBounds"]
        Ports["ports.go<br/>EndpointDiscoveryPort, MetricsCollectorPort,<br/>EndpointSelectorPort, AutoscalerPolicyPort,<br/>WorkloadScalerPort, OscarClientPort"]
    end

    subgraph InfraOut["Driven Adapters (internal/infrastructure)"]
        K8sDisc["k8s/endpoint_discovery.go<br/>k8s/multi_cluster_discovery.go"]
        K8sScale["k8s/workload_scaler.go<br/>(KServeWorkloadScaler)"]
        K8sLease["k8s/lease_elector.go<br/>(K8sLeaseElector)"]
        Metrics["metrics/vllm_metrics_scraper.go<br/>(VllmPrometheusAdapter)"]
        Oscar["oscar/oscar_client.go<br/>(ControlPlaneAdapter)"]
    end

    EPPMain --> GRPC & HTTP & Picker & Scaler & Recon
    GRPC & HTTP --> Picker
    Recon --> Scaler & K8sLease
    Picker --> Cold
    Picker & Scaler --> Ports
    Ports --> Models
    K8sDisc & K8sScale & Metrics & Oscar -.->|"implement"| Ports
```

## Package Inventory

| Package                               | Key Files                                                                                                                                                                                 | Responsibility                                                                                                                                                   |
| :------------------------------------ | :---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | :--------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `src/internal/domain`                 | `models.go`, `ports.go`                                                                                                                                                                   | Pure entities, value objects, canonical `WorkerEndpoint.Key()`, and port interfaces. **Zero external dependencies.**                                             |
| `src/internal/config`                 | `settings.go`, `file_config.go`, `interactive_menu.go`                                                                                                                                    | Precedence loading (CLI → env → YAML → defaults), validation, and Bubble Tea TUI.                                                                                |
| `src/internal/application`            | `picker_service.go`, `autoscaler_service.go`, `reconciliation_controller.go`, `worker_lifecycle.go`                                                                                       | Routing orchestration, scoring policies, active/no-op autoscaling policies, cooldown state, background reconciliation, and cold-start coalescing.                |
| `src/internal/infrastructure/extproc` | `grpc_server.go`, `server.go`                                                                                                                                                             | TLS gRPC `ext_proc` bidirectional streaming server (`:9002`) and HTTP operational/verification server (`:9091`).                                                 |
| `src/internal/infrastructure/k8s`     | `endpoint_discovery.go`, `multi_cluster_discovery.go`, `workload_scaler.go`, `lease_elector.go`, `deployer.go`, `gateway_endpoint.go`, `cluster_check.go`, `mesh_status.go`, `manifests/` | Kubernetes discovery, multi-cluster federation, KServe merge-patching, Lease leader election, `//go:embed` manifest deployment, and Gateway endpoint resolution. |
| `src/internal/infrastructure/metrics` | `vllm_metrics_scraper.go`                                                                                                                                                                 | Strict vLLM v0/v1 Prometheus scraper with bounded concurrency and 3-tier singleflight cache.                                                                     |
| `src/internal/infrastructure/oscar`   | `oscar_client.go`                                                                                                                                                                         | OSCAR v4.4+ REST client (`GetClusterInfo`, `GetService`, and fallback-only `ApplyScalingDecision`).                                                              |
| `src/cmd/epp`                         | `main.go`                                                                                                                                                                                 | Wires all adapters into `EndpointPickerService`, `AutoscalerOrchestrator`, `ReconciliationController`, gRPC `:9002`, and HTTP `:9091`.                           |
| `src/cmd/oscar-im`                    | `main.go`                                                                                                                                                                                 | Operator CLI (`init`, `model`, `status`, `remove`, `restart`, `config`, `version`).                                                                              |

## Domain Ports (`src/internal/domain/ports.go`)

| Port Interface                | Primary Method(s)                                      | Implemented By                                                        |
| :---------------------------- | :----------------------------------------------------- | :-------------------------------------------------------------------- |
| `EndpointDiscoveryPort`       | `ListEndpoints(ctx, modelName)`                        | `EndpointDiscoveryAdapter`, `MultiClusterDiscoveryAdapter`            |
| `ConnectedModelDiscoveryPort` | `ListConnectedModels(ctx)`                             | `EndpointDiscoveryAdapter` (`AIGatewayRoute` & `InferencePool` watch) |
| `FederatedDiscoveryPort`      | `DiscoverFederated(ctx, modelName)`                    | `MultiClusterDiscoveryAdapter`                                        |
| `WorkerLifecycleObserverPort` | `ObserveLifecycle(ctx, modelName)`                     | `EndpointDiscoveryAdapter`, `MultiClusterDiscoveryAdapter`            |
| `MetricsCollectorPort`        | `CollectAll(ctx, endpoints)`                           | `VllmPrometheusAdapter`                                               |
| `EndpointSelectorPort`        | `SelectEndpoint(reqCtx, endpoints, metrics)`           | Routing selector in `picker_service.go`                               |
| `AutoscalerPolicyPort`        | `Evaluate(serviceName, endpoints, metrics, bounds)`    | `ActiveAutoscalerPolicy`, `NoOpAutoscalerPolicy`                      |
| `WorkloadScalerPort`          | `ScaleWorkload(ctx, serviceName, desiredReplicas)`     | `KServeWorkloadScaler`                                                |
| `OscarClientPort`             | `GetClusterInfo`, `GetService`, `ApplyScalingDecision` | `oscar.ControlPlaneAdapter`                                           |

{{< callout type="tip" title="Why cmd/epp Always Wires KServeWorkloadScaler" >}}
In `cmd/epp/main.go`, `k8s.NewKServeWorkloadScaler(settings)` is always injected into `AutoscalerOrchestrator`. That guarantees scaling mutations go directly to KServe `LLMInferenceService.spec.replicas` while OSCAR remains read-only for `[min_scale, max_scale]`. `oscar.ControlPlaneAdapter.ApplyScalingDecision` (`PUT /system/services`) is only used as a fallback when `workloadScaler == nil`.
{{< /callout >}}

## Next Step

Trace a live inference request end to end in **[Request Lifecycle]({{< relref "/architecture/request-lifecycle.md" >}})**.
