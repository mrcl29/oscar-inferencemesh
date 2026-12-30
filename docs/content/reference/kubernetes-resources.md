---
title: Kubernetes Resources Reference
description: Helm charts, versions, values, every Kubernetes resource managed by OSCAR InferenceMesh, exact RBAC rules, Secrets + SHA-256 annotations, PDB, Lease, and embedded manifests.
weight: 50
---

Exhaustive inventory of Helm releases, Kubernetes resources, RBAC rules, Secrets, and embedded Go templates managed by `src/internal/infrastructure/k8s/deployer.go` and `src/internal/infrastructure/k8s/manifests/`.

## Helm Charts & Versions

Installed by `DeployGateway` (or `scripts/production/deploy-gateway.sh`):

| Release    | Namespace                 | OCI Chart                                         | Default Version | Notes                                                                                                                                                                                                                                                                                            |
| :--------- | :------------------------ | :------------------------------------------------ | :-------------- | :----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `eg`       | `envoy-gateway-system`    | `oci://docker.io/envoyproxy/gateway-helm`         | `1.9.3`         | Configured with `enableBackend: true`, `enableEnvoyPatchPolicy: true`, and `extensionManager` pointing to `ai-gateway-controller.envoy-ai-gateway-system.svc.cluster.local:1063` with `backendResources: [InferencePool v1]` and `xdsTranslator` post hooks (`Translation`, `Cluster`, `Route`). |
| `aieg-crd` | `envoy-ai-gateway-system` | `oci://docker.io/envoyproxy/ai-gateway-crds-helm` | `1.2.0`         | Waits for any terminating `aigatewayroutes`/`aiservicebackends` CRDs before installing; waits until `Established` (`60s`).                                                                                                                                                                       |
| `aieg`     | `envoy-ai-gateway-system` | `oci://docker.io/envoyproxy/ai-gateway-helm`      | `1.2.0`         | Waits for `deployment/ai-gateway-controller` `Available` (`180s`).                                                                                                                                                                                                                               |

**Helm v4 support:** when `helm version --short` reports major version `>= 4`, both `DeployGateway` and `deploy-gateway.sh` automatically append `--force-conflicts` to `helm upgrade -i`.

## Managed Kubernetes Resources

| Resource                                  | Name                                     | Namespace      | Lifecycle                                           | Purpose                                                                                                                                                                                                     |
| :---------------------------------------- | :--------------------------------------- | :------------- | :-------------------------------------------------- | :---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ClusterRole`                             | `envoy-gateway-inferencepool-reader`     | cluster-scoped | `DeployGateway` / `RemoveGateway`                   | Grants Envoy Gateway controller read/watch access to `InferencePool` CRs.                                                                                                                                   |
| `ClusterRoleBinding`                      | `envoy-gateway-inferencepool-reader`     | cluster-scoped | `DeployGateway` / `RemoveGateway`                   | Binds above role to `ServiceAccount/envoy-gateway` in `envoy-gateway-system`.                                                                                                                               |
| `EnvoyProxy`                              | `<gateway>-proxy-config`                 | `<ns>`         | `DeployGatewayDataPlane` / `RemoveGatewayDataPlane` | Sets Envoy proxy Service type (`NodePort`/`LoadBalancer`/`ClusterIP`) and optional fixed `nodePort` StrategicMerge patch.                                                                                   |
| `GatewayClass`                            | `eg`                                     | cluster-scoped | `DeployGatewayDataPlane`                            | Controller `gateway.envoyproxy.io/gatewayclass-controller`.                                                                                                                                                 |
| `Gateway`                                 | `<gateway>` (default `envoy-ai-gateway`) | `<ns>`         | `DeployGatewayDataPlane` / `RemoveGatewayDataPlane` | HTTP listener on `<gateway-port>` (`8080`), `allowedRoutes.namespaces.from: All`.                                                                                                                           |
| `ServiceAccount`                          | `oscar-inferencemesh-epp`                | `<ns>`         | `DeployEPP` / `RemoveEPP`                           | Identity for EPP pods.                                                                                                                                                                                      |
| `Role`                                    | `oscar-inferencemesh-epp-role`           | `<ns>`         | `DeployEPP` / `RemoveEPP`                           | Least-privilege namespace RBAC (see exact rules below).                                                                                                                                                     |
| `RoleBinding`                             | `oscar-inferencemesh-epp-rolebinding`    | `<ns>`         | `DeployEPP` / `RemoveEPP`                           | Binds `oscar-inferencemesh-epp-role` to `oscar-inferencemesh-epp` SA.                                                                                                                                       |
| `Service`                                 | `oscar-inferencemesh-epp`                | `<ns>`         | `DeployEPP` / `RemoveEPP`                           | `ClusterIP` exposing `grpc-extproc` (`9002`) and `http-verify` (`9091`).                                                                                                                                    |
| `Deployment`                              | `oscar-inferencemesh-epp`                | `<ns>`         | `DeployEPP` / `RemoveEPP`                           | Runs EPP container (`65532:65532`, `readOnlyRootFilesystem: true`, `topologySpreadConstraints` on `kubernetes.io/hostname`).                                                                                |
| `Secret`                                  | `oscar-inferencemesh-epp-oscar-auth`     | `<ns>`         | `DeployEPP` / `RemoveEPP`                           | Optional Opaque Secret (`auth_user`, `auth_password`, `auth_token`). Deleted when all auth values are empty.                                                                                                |
| `Secret`                                  | `oscar-inferencemesh-epp-federation`     | `<ns>`         | `DeployEPP` / `RemoveEPP`                           | Optional Opaque Secret (`federated-clusters.yaml`, `ca-<safeID>.crt`, `token-<safeID>`), mounted read-only at `/etc/oscar-im/federation` (`defaultMode: 0440`). Deleted when `federated_clusters` is empty. |
| `PodDisruptionBudget`                     | `oscar-inferencemesh-epp`                | `<ns>`         | `DeployEPP` / `RemoveEPP`                           | `minAvailable: 1`. Created **only** when `replicas >= 2`; deleted when `replicas == 1`.                                                                                                                     |
| `Lease`                                   | `oscar-inferencemesh-epp-leader`         | `<ns>`         | Created by EPP runtime / deleted by `RemoveEPP`     | `coordination.k8s.io/v1` active-passive leader election (`15s` duration, `5s` renew, `2s` retry).                                                                                                           |
| `InferencePool`                           | `<model>-pool`                           | `<ns>`         | `model add` / `model remove`                        | `inference.networking.k8s.io/v1`; selects `app.kubernetes.io/name=<model>` + `kserve.io/component=workload`, binds `endpointPickerRef` to `oscar-inferencemesh-epp:<grpc-port>` (`failureMode: FailOpen`).  |
| `AIGatewayRoute`                          | `<model>-ai-route`                       | `<ns>`         | `model add` / `model remove`                        | `aigateway.envoyproxy.io/v1beta1`; matches header `x-ai-eg-model: <model>` → `<model>-pool`.                                                                                                                |
| `EnvoyExtensionPolicy` _(legacy)_         | `envoy-ai-gateway-epp-ext-proc`          | `<ns>`         | Removed by `init`/`model add`/`remove`              | Legacy fallback template (`gateway.envoyproxy.io/v1alpha1`, `failOpen: true`).                                                                                                                              |
| `AIServiceBackend` / `Backend` _(legacy)_ | `<model>-backend` / `<model>-eg-backend` | `<ns>`         | Deleted by `model remove` & `remove`                | Cleaned up during disconnect/uninstall for backwards compatibility.                                                                                                                                         |

## Secret Checksum Annotations

`DeployEPP` injects deterministic SHA-256 hashes (sorted keys, NUL-delimited key/value pairs; `"none"` when empty) onto the EPP Pod template:

- `oscar-inferencemesh.io/auth-secret-sha256`
- `oscar-inferencemesh.io/federation-secret-sha256`

Updating either Secret automatically changes the Pod template hash and triggers a rolling update without needing `--force`.

## Exact Least-Privilege RBAC Rules

### `ClusterRole/envoy-gateway-inferencepool-reader`

| API Group                     | Resources                                 | Verbs                  |
| :---------------------------- | :---------------------------------------- | :--------------------- |
| `inference.networking.k8s.io` | `inferencepools`, `inferencepools/status` | `get`, `list`, `watch` |

### `Role/oscar-inferencemesh-epp-role` (namespace-scoped)

| API Group                     | Resources                       | Resource Names                   | Verbs                  |
| :---------------------------- | :------------------------------ | :------------------------------- | :--------------------- |
| `""` (core)                   | `pods`, `services`, `endpoints` | _(all)_                          | `get`, `list`, `watch` |
| `aigateway.envoyproxy.io`     | `aigatewayroutes`               | _(all)_                          | `get`, `list`, `watch` |
| `inference.networking.k8s.io` | `inferencepools`                | _(all)_                          | `get`, `list`, `watch` |
| `serving.kserve.io`           | `llminferenceservices`          | _(all)_                          | `get`, `patch`         |
| `coordination.k8s.io`         | `leases`                        | _(all)_                          | `create`               |
| `coordination.k8s.io`         | `leases`                        | `oscar-inferencemesh-epp-leader` | `get`, `update`        |

Note: `llminferenceservices` grants only `get` and `patch` (no `update`/`delete`/`create`), matching `KServeWorkloadScaler`'s surgical JSON Merge Patch on `spec.replicas`. `leases` restricts `get`/`update` strictly to `oscar-inferencemesh-epp-leader`.

## Embedded Manifest Templating (`embed.go`)

`src/internal/infrastructure/k8s/manifests/embed.go` embeds all `*.yaml` files via `//go:embed *.yaml` (`ManifestsFS`):

- `epp-deployment.yaml` (`GetEPPDeploymentManifest`)
- `envoy-ai-gateway.yaml` (`GetEnvoyGatewayManifest`)
- `aigateway-route.yaml` (`GetAIGatewayRouteManifest`)
- `envoy-extension-policy.yaml` (`GetEnvoyExtensionPolicyManifest`)

`GetManifest(filename, diskOverridePath)` reads from `diskOverridePath` if provided and readable, otherwise falls back to `ManifestsFS`. `RenderManifest(content, vars)` uses `os.Expand` to substitute `${VAR}`/`$VAR` from `vars`, falling back to `os.Getenv(key)` when absent.
