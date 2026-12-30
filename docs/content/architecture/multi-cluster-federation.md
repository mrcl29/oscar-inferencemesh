---
title: "Multi-Cluster Federation"
description: "Aggregate vLLM workers across multiple Kubernetes clusters with isolated credentials, collision-safe keys, and partial-failure protection."
weight: 50
---

`MultiClusterDiscoveryAdapter` (`src/internal/infrastructure/k8s/multi_cluster_discovery.go`) lets a single hub EPP deployment discover and route across vLLM worker pools running in multiple Kubernetes clusters without merging kubeconfigs or sacrificing failure isolation.

## Architecture & Discovery Flow

```mermaid
flowchart TB
    Secret["Secret/oscar-inferencemesh-epp-federation<br/>mounted read-only at /etc/oscar-im/federation (0440)"] --> Hub["Hub MultiClusterDiscoveryAdapter<br/>(concurrency cap: 8)"]
    Hub --> C1["Cluster A Adapter<br/>(local SA)"]
    Hub --> C2["Cluster B Adapter<br/>(isolated token + CA)"]
    Hub --> C3["Cluster C Adapter<br/>(unreachable)"]

    C1 -->|"Healthy: 2 pods"| Agg["FederatedDiscoveryResult<br/>Canonical Key: clusterID/namespace/name"]
    C2 -->|"Healthy: 2 pods"| Agg
    C3 -->|"Failed status recorded"| Agg

    Agg --> Route["Routing Continues<br/>across Clusters A & B"]
    Agg --> Scale{"HasPartialFailure()?"}
    Scale -->|"Yes"| Pause["Autoscaling Paused<br/>(prevents false scale-up/down)"]
```

## Core Design Guarantees

| Guarantee                         | Implementation                                                                                           | Why It Matters                                                                                                       |
| :-------------------------------- | :------------------------------------------------------------------------------------------------------- | :------------------------------------------------------------------------------------------------------------------- |
| **Collision-safe canonical keys** | `WorkerEndpoint.Key()` returns `<clusterID>/<namespace>/<name>` (defaults: `local` / `default`)          | Identical pod names in different clusters never overwrite each other in metrics or routing maps.                     |
| **Bounded fan-out**               | `defaultMultiClusterConcurrency = 8`                                                                     | Prevents unbounded goroutine/connection bursts when federating many clusters.                                        |
| **Partial-failure isolation**     | `FederatedDiscoveryResult.HasPartialFailure()` and `AllFailed()`                                         | If one remote cluster drops offline, routing continues seamlessly on healthy clusters.                               |
| **Safe autoscaling pause**        | Reconciliation pauses scaling when `HasPartialFailure()` is true                                         | Prevents EPP from misinterpreting a network partition as missing/idle capacity and triggering harmful scale actions. |
| **Address reachability modes**    | `routable_address`: `"pod_ip"` (flat mesh) or explicit external host/IP                                  | Works on both flat overlay networks (Cilium ClusterMesh, Submariner) and ingress-bridged remote clusters.            |
| **In-pod credential hygiene**     | Mounted read-only at `/etc/oscar-im/federation` (`0440`); rejects kubeconfig/context-only entries in-pod | Keeps remote credentials strictly isolated per cluster without relying on ambient `~/.kube/config`.                  |

## Secret Lifecycle & Rollouts

When you configure `federated_clusters` in `config.yaml` and run `oscar-im init` (or `restart`):

1. `DefaultKubeDeployer.DeployEPP` creates or updates `Secret/oscar-inferencemesh-epp-federation`.
2. It stamps the SHA-256 digest into pod template annotation `oscar-inferencemesh.io/federation-secret-sha256` so credential rotations automatically trigger a rolling restart.
3. If `federated_clusters` is later cleared, `DeployEPP` deletes the stale Secret automatically.

## Current Scope Note

Cross-cluster **discovery and routing federation** are implemented via `FederatedDiscoveryPort` and `WorkerEndpoint.ClusterID`. Multi-cluster OSCAR write routing remains future work; OSCAR bounds are read from the configured control plane endpoint.

## Next Step

Explore practical workflows and tuning recipes in **[Use Cases]({{< relref "/guides/use-cases.md" >}})** or inspect the exact YAML schema in **[Configuration Schema]({{< relref "/reference/config-schema.md" >}})**.
