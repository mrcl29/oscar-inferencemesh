---
title: "Autoscaling & Lifecycle"
description: "ActiveAutoscalerPolicy, hysteresis thresholds, three-timer ScaleDownCooldown, cold-start coalescing, autonomous reconciliation, and HA Lease election."
weight: 40
---

EPP pairs telemetry-aware routing with an elastic autoscaler that scales KServe `LLMInferenceService` replicas inside the live `[min_scale, max_scale]` bounds read from OSCAR v4.4+.

## Autoscaler Modes

| Mode (`EPP_AUTOSCALER_MODE`) | Policy Type                                                        | Behavior                                                                                                    |
| :--------------------------- | :----------------------------------------------------------------- | :---------------------------------------------------------------------------------------------------------- |
| **`active`** _(default)_     | `ActiveAutoscalerPolicy` (configured via `ActiveAutoscalerConfig`) | Evaluates saturation against hysteresis thresholds, enforces cooldowns, and patches KServe `spec.replicas`. |
| **`no_op`**                  | `NoOpAutoscalerPolicy`                                             | Aggregates and logs telemetry baseline without applying replica mutations.                                  |

## Default Thresholds & Timing

| Environment Variable               | Default | Meaning                                               |
| :--------------------------------- | :------ | :---------------------------------------------------- |
| `EPP_KV_CACHE_THRESHOLD`           | `0.80`  | Average KV-cache usage triggering scale-up            |
| `EPP_KV_CACHE_DOWNSCALE_THRESHOLD` | `0.30`  | Average KV-cache ceiling required for scale-down      |
| `EPP_QUEUE_THRESHOLD`              | `5`     | Waiting request count triggering scale-up             |
| `EPP_QUEUE_DOWNSCALE_THRESHOLD`    | `0`     | Waiting request count required for scale-down         |
| `EPP_SCALE_UP_COOLDOWN_SEC`        | `30`    | Minimum wait between scale-up operations              |
| `EPP_SCALE_DOWN_COOLDOWN_SEC`      | `120`   | Duration used across all three scale-down timers      |
| `EPP_RECONCILE_INTERVAL_SEC`       | `10`    | Background `ReconciliationController` ticker interval |

{{< callout type="important" title="Live OSCAR Bounds & Strictly Read-Only /verify" >}}
Replica bounds `[min_scale, max_scale]` are fetched live from OSCAR on every evaluation — never hardcoded in EPP config. In addition, `GET /verify` is **strictly read-only**: all scaling mutations are driven exclusively by the autonomous `ReconciliationController` (and cold-start wake-ups).
{{< /callout >}}

## Three-Timer `ScaleDownCooldown` & Stale-Metric Guard

Scale-down is conservative by design to prevent flapping during bursty inference traffic or brief model-loading pauses. `ActiveAutoscalerPolicy` enforces **three independent timers** per service using `ScaleDownCooldown` (`120s` default):

1. **Since last scale-down** (`lastScaleDownAt`) — avoids rapid step-down cascades.
2. **Since last scale-up** (`lastScaleUpAt`) — lets newly provisioned pods warm up and absorb traffic.
3. **Idle grace since `lastActiveAt`** — reset on **any** of:
   - A request routed to the service
   - A worker readiness transition / cold-start completion
   - Observed telemetry with `RunningRequests > 0 || WaitingRequests > 0`

In addition, **scale-down is blocked whenever `freshCount < current || freshCount == 0`**. If any worker pod lacks a fresh Prometheus snapshot, EPP refuses to assume the pool is idle.

## Worker Lifecycle & Cold-Start Coalescing

`WorkerLifecycleObserverPort` tracks model pools across five states:

```mermaid
stateDiagram-v2
    [*] --> absent
    absent --> provisioning: ColdStartCoordinator triggers scale-up (0 → 1)
    provisioning --> model_loading: Pod scheduled & container started
    model_loading --> ready: Readiness probe passes
    provisioning --> failed: CrashLoop / scheduling error
    model_loading --> failed: Model load OOM / error
    ready --> absent: ActiveAutoscalerPolicy scales down (1 → 0)
    failed --> provisioning: Retry within maxRetries=3
```

When multiple requests arrive concurrently for a scaled-to-zero model:

- **`ColdStartCoordinator`** (`cooldown=30s`, `maxRetries=3`) coalesces concurrent wake-up demand into a **single** KServe `0 → 1` scale-up call.
- Incoming requests wait up to `worker_wait_timeout_sec` for a worker pod to transition to `ready`.
- If a worker becomes ready in time, the request routes normally and resets `lastActiveAt`.
- If readiness times out, EPP returns HTTP **`503`** (`no_ready_workers`).

## Autonomous Reconciliation & HA Leader Election

```mermaid
flowchart LR
    Tick["Ticker (EPP_RECONCILE_INTERVAL_SEC=10s)"] --> Leader{"Is Lease Leader?<br/>(if --replicas >= 2)"}
    Leader -->|"Standby"| Skip["Skip scaling mutation<br/>(still serves ext_proc routing!)"]
    Leader -->|"Leader / Single"| Discover["Discover connected models<br/>(AIGatewayRoute / InferencePool)"]
    Discover --> Partial{"Federated<br/>HasPartialFailure()?"}
    Partial -->|"Yes"| Pause["Pause scaling for safety<br/>(routing continues!)"]
    Partial -->|"No"| Bounds["Fetch live [min_scale, max_scale]<br/>from OSCAR (read-only)"]
    Bounds --> Eval["ActiveAutoscalerPolicy.Evaluate()"]
    Eval -->|"scale_up / scale_down"| Patch["KServeWorkloadScaler:<br/>merge-patch spec.replicas"]
```

When deployed with `--replicas 2` or higher, `k8s/lease_elector.go` runs a zero-`client-go` HTTP leader election loop on `coordination.k8s.io/v1` `Lease` (`oscar-inferencemesh-epp-leader`, `LeaseDuration=15s`, `RenewInterval=5s`, `RetryInterval=2s`, `409 Conflict` step-down, local expiry safety net, and `2s` best-effort release on shutdown).

## Next Step

Explore cross-cluster worker aggregation in **[Multi-Cluster Federation]({{< relref "/architecture/multi-cluster-federation.md" >}})**.
