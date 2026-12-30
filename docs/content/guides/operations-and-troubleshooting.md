---
title: Operations and Troubleshooting
description: Day-2 inspection with oscar-im status, actionable WARN/FAIL diagnostics, endpoint discovery, secret rotation, FailOpen caveat, and recovery playbooks.
weight: 30
---

Start every investigation with `oscar-im status` (aliases: `info`, `check`).

## Running Diagnostics

```bash
oscar-im status --namespace oscar-svc                              # Human-readable report
oscar-im status --namespace oscar-svc --model qwen2-5-05b-instruct # Pin a specific model
oscar-im status --namespace oscar-svc --json                       # Machine-readable JSON
```

The report covers six areas:

1. **Kubernetes & OSCAR** — cluster reachability and live `[min_scale, max_scale]` bounds.
2. **Workloads & Discovery** — desired replicas, worker pod health, `EndpointSlice` IPs, and discovered endpoints.
3. **Gateway & Routes** — controllers, data plane, `AIGatewayRoute` acceptance, and legacy `EnvoyExtensionPolicy`.
4. **Connected Models** — attached routes vs. unconnected OSCAR/KServe services.
5. **EPP** — Deployment readiness and `/verify` snapshot (uses local port or an ephemeral `kubectl port-forward`).
6. **Diagnostic Findings** — `OK`, `WARN`, and `FAIL` verdicts with hints.

When `--model` is omitted, `status` selects the model from the first `AIGatewayRoute` in the namespace.

## Actionable Findings (`WARN` / `FAIL`)

| Component           | Severity | Problem                                                | Fix                                                                                   |
| :------------------ | :------- | :----------------------------------------------------- | :------------------------------------------------------------------------------------ |
| `Kubernetes`        | `FAIL`   | API unreachable (stops remaining checks).              | Check kubeconfig/context with `kubectl cluster-info`.                                 |
| `OSCAR`             | `WARN`   | Control plane check failed.                            | Verify active cluster endpoint and credentials (`oscar-im config view`).              |
| `OSCAR`             | `WARN`   | Target model not registered in OSCAR.                  | Deploy the model in OSCAR/KServe (`examples/inference-models/qwen.yml`).              |
| `Workers`           | `FAIL`   | No worker pods found.                                  | Deploy worker pod(s) via OSCAR/KServe before attaching the route.                     |
| `Workers`           | `FAIL`   | Worker pod(s) exist, `0` Ready.                        | Inspect logs/events (CPU warmup takes ~2–3 min; check `OOMKilled`).                   |
| `EndpointDiscovery` | `FAIL`   | Discovery query failed.                                | Check RBAC (`pods`, `services`, `endpoints`) and API connectivity.                    |
| `EndpointDiscovery` | `FAIL`   | Ready pods exist, `0` endpoints discovered.            | Verify labels: `app.kubernetes.io/name` and `kserve.io/component=workload`.           |
| `Gateway`           | `FAIL`   | Target `Gateway` resource missing.                     | Run `oscar-im init`.                                                                  |
| `IngressPort`       | `FAIL`   | No Envoy proxy Service in `envoy-gateway-system`.      | Run `oscar-im init`.                                                                  |
| `AIGatewayCRDs`     | `FAIL`   | Envoy AI Gateway CRDs missing.                         | Run `oscar-im init --force` (or `./scripts/production/deploy-gateway.sh`).            |
| `AIGatewayRoute`    | `FAIL`   | No models attached in namespace.                       | Run `oscar-im model add <model-name>`.                                                |
| `ConnectedModels`   | `WARN`   | Deployed OSCAR/KServe model(s) not attached.           | Run `oscar-im model add <model-name>`.                                                |
| `ExtensionPolicy`   | `FAIL`   | Legacy policy missing for non-`InferencePool` route.   | Attach via `oscar-im model add` or apply `EnvoyExtensionPolicy`.                      |
| `ExtensionPolicy`   | `FAIL`   | Legacy policy targets missing Gateway.                 | Create the target `Gateway` first.                                                    |
| `ExtensionPolicy`   | `WARN`   | Legacy policy exists alongside `InferencePool` routes. | Delete it (`kubectl delete envoyextensionpolicy <name> -n <ns>`).                     |
| `ExtensionPolicy`   | `WARN`   | Legacy policy `Accepted != True`.                      | Run `kubectl describe envoyextensionpolicy <name> -n <ns>`.                           |
| `EPP->OSCAR`        | `WARN`   | OSCAR adapter disconnected inside EPP.                 | Check `OSCAR_ENDPOINT`, `OSCAR_CLUSTER_ID`, and `oscar-inferencemesh-epp-oscar-auth`. |
| `EPP`               | `FAIL`   | `/verify` unreachable and `0` Ready replicas.          | Run `oscar-im init` (or `oscar-im init --skip-gateway`).                              |
| `EPP`               | `WARN`   | EPP Ready, but `/verify` unreachable.                  | Check `--http-port` / `EPP_HTTP_PORT` alignment and port-forward access.              |

## Gateway Endpoint Discovery

`--gateway-node-port` defaults to `0` (auto-assign). `oscar-im` resolves the proxy Service in `envoy-gateway-system` by Service type:

- **`LoadBalancer`**: uses `status.loadBalancer.ingress[0]` (IP or hostname), then `Gateway.status.addresses[0]`.
- **`NodePort`**: uses `Gateway.status.addresses[0]`, then the first Ready node IP/hostname (checks TCP reachability).
- **`ClusterIP`**: returns `http://<svc>.<ns>.svc.cluster.local:<port>`.

If direct host access is unavailable, use `kubectl -n envoy-gateway-system port-forward svc/<name> <port>:<port>`.

## Secret Rotation & Cleanup

- **Auto-detection:** if no OSCAR credentials are configured, `oscar-im init` reads `OSCAR_USERNAME`/`OSCAR_PASSWORD` from `deployment/oscar` in namespace `oscar`.
- **Rotation:** update `config.yaml` (or env vars) and run `oscar-im init --no-build --skip-gateway`; the SHA-256 annotation triggers a rolling restart automatically.
- **Cleanup:** clearing auth or `federated_clusters` deletes `oscar-inferencemesh-epp-oscar-auth` or `oscar-inferencemesh-epp-federation` automatically.

## Known Limitation: Envoy Gateway `v1.9.3` `FailOpen`

{{< callout type="warning" >}}
Although `InferencePool` declares `failureMode: FailOpen`, **Envoy Gateway `v1.9.3`** configures `ext_proc` without `failure_mode_allow: true`. If EPP is scaled to `0` or unreachable, requests return **HTTP `500`** (`ext_proc_error_gRPC_error_14`) and recover to **HTTP `200`** once EPP returns. Mitigate with `--replicas 2` (enables PDB + `Lease` failover).
{{< /callout >}}

## Recovery Playbooks

- **HTTP `503` (`no ready inference workers available`)**: run `oscar-im status --model <model>`. Check `kubectl describe pod -l app.kubernetes.io/name=<model>` for warmup delays or `OOMKilled` (`137`). If Ready, verify both `app.kubernetes.io/name: <model>` and `kserve.io/component: workload` labels.
- **Missing CRDs or Helm v4 field conflicts**: run `oscar-im init --force` (or `./scripts/production/deploy-gateway.sh`); `--force-conflicts` is auto-enabled on Helm v4+.
- **Duplicate `ext_proc` calls**: delete the legacy policy with `kubectl delete envoyextensionpolicy envoy-ai-gateway-epp-ext-proc -n oscar-svc`.
- **EPP cannot reach OSCAR (`oscar-rest-error` / `oscar-rest-cluster-mismatch`)**: confirm `OSCAR_ENDPOINT` (loopback aliases rewrite to `http://oscar.oscar.svc.cluster.local:8080` in-cluster), match `OSCAR_CLUSTER_ID` to `/system/services`, and verify `oscar-inferencemesh-epp-oscar-auth`.

For the `epp` graceful shutdown sequence, see [`epp` Runtime Reference]({{< relref "/cli/epp-runtime.md#graceful-shutdown-sequence" >}}).
