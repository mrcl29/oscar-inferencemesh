---
title: "Deployment Topologies"
description: "Choose between local Kind, single-cluster production, high-availability leader-elected EPP, and multi-cluster federation."
weight: 20
---

OSCAR InferenceMesh scales cleanly from a laptop Kind cluster to a multi-cluster inference mesh using the same `oscar-im` binary and `epp` container image.

## Topology Comparison

| Topology                     | EPP Replicas          | Leader Election                                     | Gateway Service                                                | Best For                                                      |
| :--------------------------- | :-------------------- | :-------------------------------------------------- | :------------------------------------------------------------- | :------------------------------------------------------------ |
| **Local Kind**               | `1`                   | Disabled                                            | `NodePort` (auto-assigned, discovered via `docker port`)       | Development, mock vLLM tests, FG-02 verification              |
| **Single-Cluster Standard**  | `1`                   | Disabled                                            | `LoadBalancer` or `NodePort` (`--gateway-node-port 0` default) | Small GPU clusters and staging environments                   |
| **High Availability (HA)**   | `2+` (`--replicas 2`) | Enabled (`Lease`: `oscar-inferencemesh-epp-leader`) | `LoadBalancer` or `NodePort`                                   | Production SLA workloads requiring zero-downtime EPP rollouts |
| **Multi-Cluster Federation** | `1` or `2+`           | Optional (`Lease` in hub cluster)                   | Hub cluster Gateway                                            | Aggregating GPU pools across multiple Kubernetes clusters     |

## 1. Local Kind & Single-Cluster Standard

```mermaid
flowchart LR
    subgraph Cluster["Kubernetes Cluster"]
        GW["Envoy AI Gateway"] <-->|"TLS gRPC :9002"| EPP["EPP (1 replica)"]
        GW --> W1["vLLM Pod 1"]
        GW --> W2["vLLM Pod 2"]
        EPP -.->|"/metrics"| W1
        EPP -.->|"/metrics"| W2
        EPP -.->|"GET bounds"| OSCAR["OSCAR v4.4+"]
        EPP -.->|"Merge Patch"| KS["KServe LLMInferenceService"]
    end
```

```bash
# Local Kind (builds image from deploy/Dockerfile.epp and loads into Kind)
oscar-im init

# Remote production (uses pre-built registry image, no local Docker needed)
oscar-im init --no-build --epp-image <registry>/oscar-inferencemesh-epp:v0.1.0
```

Gateway endpoint resolution (`ResolveGatewayEndpoint`) automatically inspects `LoadBalancer` ingress, `NodePort` (including Kind `docker port` host bindings), or `ClusterIP` — you never have to hardcode a NodePort unless an external firewall requires it.

## 2. High Availability (`--replicas 2`)

Passing `--replicas 2` (or higher) enables three coordinated protections:

1. **Conditional `PodDisruptionBudget`:** Created automatically when `replicas >= 2` to preserve availability during node drains and rolling upgrades.
2. **All replicas serve routing:** Every EPP pod accepts TLS gRPC `ext_proc` traffic concurrently through the Kubernetes `Service` (`oscar-inferencemesh-epp:9002`).
3. **Single-active autoscaling via `Lease`:** `k8s/lease_elector.go` runs a zero-`client-go` HTTP leader election loop on `coordination.k8s.io/v1` `Lease` (`oscar-inferencemesh-epp-leader`) so only one pod executes `ReconciliationController` scaling patches at a time.

```bash
oscar-im init --replicas 2 --no-build --epp-image <registry>/oscar-inferencemesh-epp:v0.1.0
```

| Lease Parameter   | Default                          | Behavior                                               |
| :---------------- | :------------------------------- | :----------------------------------------------------- |
| Lease object      | `oscar-inferencemesh-epp-leader` | Created/updated in EPP's namespace                     |
| `LeaseDuration`   | `15s`                            | Failover window if the leader stops renewing           |
| `RenewInterval`   | `5s`                             | Heartbeat cadence for the active leader                |
| `RetryInterval`   | `2s`                             | Acquire retry cadence for standby replicas             |
| Conflict handling | `409 Conflict` step-down         | Immediate demotion when another pod wins the lease     |
| Safety net        | Local expiry check               | Drops leadership locally if renewal lags past duration |
| Graceful shutdown | `2s` best-effort release         | Clears `holderIdentity` on `SIGTERM` for fast takeover |

## 3. Multi-Cluster Federation

A hub EPP pod discovers vLLM workers across remote clusters defined in `Secret/oscar-inferencemesh-epp-federation` (mounted read-only at `/etc/oscar-im/federation`, mode `0440`):

```mermaid
flowchart TB
    HubGW["Hub Envoy AI Gateway"] <-->|"TLS gRPC :9002"| HubEPP["Hub EPP"]
    HubEPP -.->|"Local SA"| C1["Cluster A (local) Workers"]
    HubEPP -.->|"Isolated Token + CA"| C2["Cluster B (remote) Workers"]
    HubEPP -.->|"Isolated Token + CA"| C3["Cluster C (remote) Workers"]
    HubGW -->|"pod_ip or routable_address"| C1
    HubGW -->|"pod_ip or routable_address"| C2
```

- **Collision-safe identity:** Every endpoint is keyed as `<clusterID>/<namespace>/<name>`.
- **Partial-failure isolation:** If Cluster C is unreachable, routing continues across healthy Clusters A and B, while autoscaling pauses whenever `HasPartialFailure()` is true.
- **Address modes:** `routable_address: "pod_ip"` for flat overlay/mesh networks (Cilium ClusterMesh, Submariner) or an explicit external host/IP per remote cluster.

See **[Multi-Cluster Federation]({{< relref "/architecture/multi-cluster-federation.md" >}})** for full configuration and failure-isolation semantics.

## Next Step

Review hardening, TLS, secret hygiene, and anti-spoofing guarantees in **[Security Model]({{< relref "/ecosystem/security-model.md" >}})**.
