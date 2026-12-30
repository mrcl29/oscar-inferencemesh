---
title: Operations and Troubleshooting
description: Day-2 inspection with status/info/check, complete diagnostic findings reference, dynamic Gateway endpoint discovery, secret rotation, Envoy Gateway v1.9.3 FailOpen caveat, and recovery playbooks.
weight: 30
---

Start every investigation with `oscar-im status` (aliases: `info`, `check`). It runs live checks across Kubernetes, OSCAR, KServe workloads, Envoy Gateway, `InferencePool`/`AIGatewayRoute`, and EPP `/verify`, finishing with actionable `OK`/`WARN`/`FAIL` findings.

## Running Diagnostics

```bash
# Human-readable 6-section diagnostic report
oscar-im status --namespace oscar-svc

# Pin a specific model instead of auto-resolving from AIGatewayRoute
oscar-im status --namespace oscar-svc --model qwen2-5-05b-instruct

# Machine-readable JSON report (MeshStatusReport)
oscar-im status --namespace oscar-svc --json
```

The CLI inspects six sections in order:

1. **Kubernetes & OSCAR Control Plane** — `kubectl cluster-info` context/reachability, OSCAR `/system/info` & `/system/services`, and live `[min_scale, max_scale]` bounds for the target model.
2. **Model Pods & Endpoint Discovery** — `LLMInferenceService` desired replicas, worker pod phase/readiness/restarts/issues, router scheduler pod, `EndpointSlice` IPs, and EPP's `EndpointDiscovery` results.
3. **Envoy Gateway, Routes & ExtensionPolicy** — controller Deployments, data-plane proxy Deployment/Service, `AIGatewayRoute` acceptance, and legacy `EnvoyExtensionPolicy` presence.
4. **Connected Models** — every model wired via `AIGatewayRoute`, plus unconnected OSCAR/KServe models.
5. **Endpoint Picker (EPP)** — Deployment status, pod metadata, and `/verify` snapshot (tries `http://127.0.0.1:<http_port>/verify` first, then opens an ephemeral `kubectl port-forward` to `svc/oscar-inferencemesh-epp` so scratch/distroless containers work).
6. **Diagnostic Findings** — structured `OK`, `WARN`, and `FAIL` verdicts with hints.

{{< callout type="note" >}}
When `--model` is not explicitly passed, `status` automatically resolves the active model from the first matching `AIGatewayRoute` in the namespace.
{{< /callout >}}

## Complete Diagnostic Findings Reference

Every finding emitted by `buildDiagnosticFindings` in `src/internal/infrastructure/k8s/mesh_status.go`:

| Component           | Severity | Condition / Message                                                                              | Remediation Hint                                                                                                  |
| :------------------ | :------- | :----------------------------------------------------------------------------------------------- | :---------------------------------------------------------------------------------------------------------------- |
| `Kubernetes`        | `FAIL`   | Kubernetes API is unreachable (stops remaining checks).                                          | Verify Kind/kubectl context (`kind get clusters` / `kubectl cluster-info`).                                       |
| `Kubernetes`        | `OK`     | Cluster reachable (context: `<ctx>`).                                                            | None.                                                                                                             |
| `OSCAR`             | `WARN`   | OSCAR control plane check failed (`<err>` or `<adapter_mode>`).                                  | Ensure `oscar-cli` / credentials and active cluster endpoint are configured.                                      |
| `OSCAR`             | `WARN`   | Connected to OSCAR, but target model is not registered.                                          | Deploy the model in OSCAR (e.g. `./scripts/development/deploy-qwen-two-pods.sh`).                                 |
| `OSCAR`             | `OK`     | Service is registered in OSCAR cluster.                                                          | None.                                                                                                             |
| `Workers`           | `OK`     | `0` worker pods, `0` routes, and EPP has `DynamicModelDiscovery=true`.                           | Idle dynamic EPP; connect a deployed model with `oscar-im model add <model-name>`.                                |
| `Workers`           | `FAIL`   | No worker pods found for model in namespace.                                                     | Deploy model worker pod(s) (e.g. `./scripts/development/deploy-qwen-two-pods.sh`).                                |
| `Workers`           | `FAIL`   | Worker pod(s) exist, but `0` are Ready.                                                          | Inspect pod logs/events (vLLM CPU warmup takes ~2-3 min, or check `OOMKilled`).                                   |
| `Workers`           | `OK`     | `X/Y` worker pod(s) Ready; EndpointDiscovery detected `N` ready endpoint(s).                     | None.                                                                                                             |
| `EndpointDiscovery` | `FAIL`   | EPP discovery query failed (`<err>`).                                                            | Check RBAC permissions (`pods`, `services`, `endpoints`) and API connectivity.                                    |
| `EndpointDiscovery` | `FAIL`   | Ready worker pods exist, but EPP discovery returned `0` endpoints.                               | Check pod labels (`app.kubernetes.io/name`, `kserve.io/component=workload`).                                      |
| `Gateway`           | `FAIL`   | Target Gateway resource does not exist (only controllers installed).                             | Run `oscar-im init` to deploy the Envoy Gateway data plane.                                                       |
| `Gateway`           | `OK`     | Target Gateway is present (with data-plane status).                                              | None.                                                                                                             |
| `IngressPort`       | `FAIL`   | No Envoy Gateway proxy Service found in `envoy-gateway-system` for Gateway.                      | Run `oscar-im init` to provision `EnvoyProxy` and `Gateway`.                                                      |
| `AIGatewayCRDs`     | `FAIL`   | Envoy AI Gateway CRDs (`aigatewayroutes` / `aiservicebackends`) are missing.                     | Run `oscar-im init --force` (or `./scripts/production/deploy-gateway.sh`).                                        |
| `AIGatewayRoute`    | `FAIL`   | No models are connected via `AIGatewayRoute` in namespace.                                       | Run `oscar-im model add <model-name>`.                                                                            |
| `AIGatewayRoute`    | `OK`     | `N` connected model route(s) found in namespace.                                                 | None.                                                                                                             |
| `ConnectedModels`   | `WARN`   | Deployed OSCAR/KServe model(s) are not yet connected to the Gateway.                             | Run `oscar-im model add <model-name>`.                                                                            |
| `ExtensionPolicy`   | `OK`     | No gateway-wide `EnvoyExtensionPolicy` (when using `InferencePool` or zero routes).              | None — `InferencePool.spec.endpointPickerRef` binds EPP natively per model route.                                 |
| `ExtensionPolicy`   | `FAIL`   | Legacy `EnvoyExtensionPolicy` not found when non-`InferencePool` route exists.                   | Connect the model via `InferencePool` (`oscar-im model add`) or apply `EnvoyExtensionPolicy`.                     |
| `ExtensionPolicy`   | `FAIL`   | Legacy `EnvoyExtensionPolicy` targets a missing Gateway/resource.                                | Create the target Gateway resource before Envoy `ext_proc` traffic invokes EPP.                                   |
| `ExtensionPolicy`   | `WARN`   | Legacy `EnvoyExtensionPolicy` exists alongside `InferencePool` routes.                           | Delete it (`kubectl delete envoyextensionpolicy <name> -n <ns>`) to prevent duplicate/plaintext `ext_proc` calls. |
| `ExtensionPolicy`   | `WARN`   | Legacy `EnvoyExtensionPolicy` exists, target exists, but `Accepted != True`.                     | Inspect `kubectl describe envoyextensionpolicy <name> -n <ns>`.                                                   |
| `ExtensionPolicy`   | `OK`     | Legacy `EnvoyExtensionPolicy` is `Accepted`.                                                     | None.                                                                                                             |
| `EPP`               | `OK`     | EPP `/verify` reachable (reports source, routing mode, processed count, last autoscaler reason). | None.                                                                                                             |
| `EPP->OSCAR`        | `WARN`   | Inside EPP, OSCAR adapter is disconnected (`pod discovery still works via Kubernetes API`).      | Verify `OSCAR_ENDPOINT`, `OSCAR_CLUSTER_ID`, and `oscar-inferencemesh-epp-oscar-auth` Secret.                     |
| `EPP`               | `FAIL`   | EPP `/verify` unreachable and `ReadyReplicas == 0`.                                              | Run `oscar-im init` (or `oscar-im init --skip-gateway`).                                                          |
| `EPP`               | `WARN`   | EPP pod is Ready, but `/verify` could not be queried.                                            | Check HTTP port alignment (`--http-port` / `EPP_HTTP_PORT`) and local port-forward access.                        |

## Dynamic Gateway Endpoint Discovery

`oscar-im` decouples the Gateway ingress port from fixed NodePorts (`--gateway-node-port` / `GATEWAY_NODE_PORT`, default `0` = Kubernetes auto-assign). `ResolveGatewayEndpoint` discovers the Envoy proxy Service in `envoy-gateway-system` using label `gateway.envoyproxy.io/owning-gateway-name=<gateway-name>`:

| Service Type       | Discovery Order                                                                                                                                                                                                                                         | When Direct Access Fails                                                        |
| :----------------- | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | :------------------------------------------------------------------------------ |
| **`LoadBalancer`** | 1. `status.loadBalancer.ingress[0].ip` or `.hostname` <br> 2. `Gateway.status.addresses[0].value` <br> 3. Falls back to NodePort logic if `nodePort > 0`.                                                                                               | Prints `kubectl -n envoy-gateway-system port-forward svc/<name> <port>:<port>`. |
| **`NodePort`**     | 1. On Kind (`kind-<cluster>`), runs `docker port <node> <nodePort>/tcp` (rewrites `0.0.0.0`/`::` to `127.0.0.1`). <br> 2. Otherwise `Gateway.status.addresses[0]`. <br> 3. Otherwise first Ready node `ExternalIP`, then `InternalIP`, then `Hostname`. | Runs a 1.5s TCP dial check; prints port-forward hint if unreachable.            |
| **`ClusterIP`**    | Computes in-cluster DNS `http://<svc>.<ns>.svc.cluster.local:<port>`.                                                                                                                                                                                   | Always prints the `kubectl port-forward` command for host access.               |

## OSCAR Auth Secret Rotation and Cleanup

`oscar-im init` stores OSCAR credentials in Secret `oscar-inferencemesh-epp-oscar-auth` (`auth_user`, `auth_password`, `auth_token`) and annotates the EPP pod template with `oscar-inferencemesh.io/auth-secret-sha256`.

- **Auto-detection:** If no `OSCAR_AUTH_USER`/`OSCAR_AUTH_PASSWORD`/`OSCAR_AUTH_TOKEN` is set in env or `config.yaml`, `oscar-im init` reads `OSCAR_USERNAME` and `OSCAR_PASSWORD` from `deployment/oscar` in namespace `oscar`.
- **Rotation:** Update `config.yaml` (or env vars) and rerun `oscar-im init --no-build --skip-gateway`. Because the SHA-256 annotation changes, Kubernetes triggers a rolling update automatically without `--force`.
- **Cleanup:** If credentials are emptied, `DeployEPP` deletes `oscar-inferencemesh-epp-oscar-auth` and sets the checksum annotation to `"none"`. Same applies to `oscar-inferencemesh-epp-federation` when `federated_clusters` is empty.

## Known Limitation: Envoy Gateway `v1.9.3` `FailOpen`

{{< callout type="warning" >}}
Although `InferencePool.spec.endpointPickerRef.failureMode` is declared as `FailOpen`, **Envoy Gateway `v1.9.3`** translates `InferencePool` as an `ORIGINAL_DST` cluster with `ext_proc` **without** `failure_mode_allow: true`. If the EPP Deployment is scaled to `0` or becomes unreachable, inference requests fail closed with **HTTP `500`** (`ext_proc_error_gRPC_error_14`), then recover cleanly to **HTTP `200`** once EPP returns.

Mitigate in production by running `--replicas 2` (which enables the `PodDisruptionBudget` with `minAvailable: 1` and active-passive `Lease` leader election).
{{< /callout >}}

## Graceful Shutdown Order

On `SIGINT` or `SIGTERM`, the `epp` process shuts down in this order:

1. `signal.NotifyContext` cancels `runCtx`.
2. `s.grpcReady.Store(false)` flips `/readyz` to HTTP `503` (`not_ready`) so Envoy/Kubernetes stop routing new traffic.
3. HTTP verification server calls `httpServer.Shutdown` with a 5-second timeout.
4. Deferred `grpcServer.GracefulStop()` drains in-flight `ext_proc` bidirectional streams.
5. Deferred `controller.Stop()` halts the background autoscaler reconciliation loop and releases the leader election loop.
6. Deferred `metricsCollector.Close()` cleans up HTTP scrape transport resources.

## Troubleshooting Playbooks

### Gateway Returns HTTP `503` (`no ready inference workers available`)

1. Check worker pods: `oscar-im status --namespace oscar-svc --model <model>`.
2. If pods are `Pending` or `Running (0/1)`, inspect `kubectl -n oscar-svc describe pod -l app.kubernetes.io/name=<model>`. vLLM CPU warmup typically takes 2–3 minutes; `OOMKilled` (exit `137`) indicates the worker exceeded its memory limit.
3. If pods are `Ready` (`1/1`), verify they carry **both** labels required by `InferencePool` and `EndpointDiscovery`: `app.kubernetes.io/name: <model>` and `kserve.io/component: workload`.

### Missing CRDs or `Helm` Server-Side Apply Field Conflicts

- **Symptom:** `could not find the requested resource` for `aigatewayroutes` or `aiservicebackends`.
- **Fix:** Run `oscar-im init --force` (or `./scripts/production/deploy-gateway.sh`). Both automatically pass `--force-conflicts` when `helm version --short` reports Helm v4+.

### Duplicate or Plaintext `ext_proc` Calls

- **Symptom:** `oscar-im status` warns that legacy `EnvoyExtensionPolicy` is present alongside `InferencePool` routes.
- **Fix:** `kubectl delete envoyextensionpolicy envoy-ai-gateway-epp-ext-proc -n oscar-svc`. `InferencePool` owns `ext_proc` over gRPC TLS natively.

### EPP Cannot Reach OSCAR Inside Cluster

- **Symptom:** `EPP->OSCAR` finding warns `oscar-rest-error` or `oscar-rest-cluster-mismatch`.
- **Fix:** Confirm `OSCAR_ENDPOINT` (host aliases like `localhost.direct` are rewritten to `http://oscar.oscar.svc.cluster.local:8080` in-cluster), confirm `OSCAR_CLUSTER_ID` matches the `cluster_id` field returned by OSCAR `/system/services`, and verify `oscar-inferencemesh-epp-oscar-auth` exists if OSCAR requires auth.
