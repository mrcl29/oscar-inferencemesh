ódig---
title: "CLI Reference: oscar-im"
description: Exhaustive reference for every oscar-im command, alias, flag, default, config/env fallback, validation rule, ignored passthrough flag, and execution step.
weight: 10

---

`oscar-im` (CLI version `0.1.0`, `src/cmd/oscar-im/main.go`) is the operator CLI for deploying, connecting models to, inspecting, configuring, restarting, and removing OSCAR InferenceMesh.

## Top-Level Commands

| Command   | Aliases           | Purpose                                                                                                                                                                 |
| :-------- | :---------------- | :---------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `init`    | —                 | Deploy/verify Envoy AI Gateway (controllers + data plane), build/deploy EPP natively via Go, remove legacy `EnvoyExtensionPolicy`, and print resolved Gateway endpoint. |
| `model`   | —                 | Manage models connected to Envoy Gateway (`add`, `remove`, `list`).                                                                                                     |
| `status`  | `info`, `check`   | Inspect Kubernetes, OSCAR, KServe workloads, Envoy Gateway, connected models, EPP `/verify`, and emit diagnostic findings.                                              |
| `remove`  | —                 | Remove `EnvoyExtensionPolicy`, EPP resources, and optionally Gateway data plane + Helm releases.                                                                        |
| `restart` | —                 | Execute `remove` followed immediately by `init` with the same flags.                                                                                                    |
| `config`  | —                 | View/edit persistent configuration (`config.yaml`) or launch the interactive Bubble Tea TUI when invoked with no subcommand.                                            |
| `version` | `--version`, `-v` | Print `oscar-im CLI version 0.1.0`.                                                                                                                                     |
| `help`    | `--help`, `-h`    | Print CLI banner and top-level usage.                                                                                                                                   |

Precedence for flags that read defaults from both config and environment: **CLI Flag > Environment Variable > `config.yaml` > Built-in Default**.

---

## `oscar-im init`

Initializes Envoy AI Gateway, the Gateway data plane, and the EPP Kubernetes Deployment/Service.

### Flags

| Flag                     | Type   | Built-in Default                   | `config.yaml` Fallback             | Env Fallback                  | Validation / Notes                                                                                                                       |
| :----------------------- | :----- | :--------------------------------- | :--------------------------------- | :---------------------------- | :--------------------------------------------------------------------------------------------------------------------------------------- |
| `--no-build`             | bool   | `false`                            | —                                  | —                             | Skip local Docker build; use existing `--epp-image`.                                                                                     |
| `--epp-image`            | string | `"oscar-inferencemesh-epp:latest"` | —                                  | `EPP_IMAGE`                   | Warns if unpinned/`:latest`/no-slash on non-Kind clusters.                                                                               |
| `--skip-gateway`         | bool   | `false`                            | —                                  | —                             | Skip Gateway controllers and data-plane deployment check.                                                                                |
| `--keep-gateway`         | bool   | `false`                            | —                                  | —                             | Alias for `--skip-gateway`.                                                                                                              |
| `--force`                | bool   | `false`                            | —                                  | —                             | Force Helm/manifest reinstall and EPP `rollout restart`.                                                                                 |
| `--oscar-endpoint`       | string | `"https://localhost.direct"`       | active cluster `endpoint`          | `OSCAR_ENDPOINT`              | Loopback/`localhost.direct` aliases rewrite to `http://oscar.oscar.svc.cluster.local:8080` inside EPP pod.                               |
| `--oscar-cluster`        | string | `"local"`                          | `current_cluster`                  | `OSCAR_CLUSTER_ID`            | Selects the target cluster's endpoint (unless `--oscar-endpoint` or `OSCAR_ENDPOINT` is set), auth, and TLS settings from `config.yaml`. |
| `--model`                | string | `"qwen2-5-05b-instruct"`           | `defaults.model`                   | `EPP_MODEL_NAME`              | Target LLM model name (used in pre-flight check and next-step hint).                                                                     |
| `--namespace`            | string | `"oscar-svc"`                      | `defaults.namespace`               | `EPP_NAMESPACE`               | Target Kubernetes namespace.                                                                                                             |
| `--gateway`              | string | `"envoy-ai-gateway"`               | —                                  | —                             | Envoy Gateway resource name.                                                                                                             |
| `--gateway-port`         | int    | `8080`                             | —                                  | —                             | Envoy Gateway HTTP listener port.                                                                                                        |
| `--gateway-service-type` | string | `"NodePort"`                       | —                                  | `GATEWAY_SERVICE_TYPE`        | Must be `NodePort`, `LoadBalancer`, or `ClusterIP`.                                                                                      |
| `--gateway-node-port`    | int    | `0`                                | —                                  | `GATEWAY_NODE_PORT`           | `0` = Kubernetes auto-assign; fixed values must be `30000..32767` and only with `NodePort`.                                              |
| `--http-port`            | int    | `9091`                             | `defaults.http_port`               | `EPP_HTTP_PORT`               | `1..65535`; must differ from `--grpc-port`. Persisted to `config.yaml`.                                                                  |
| `--grpc-port`            | int    | `9002`                             | `defaults.grpc_port`               | `EPP_GRPC_PORT`               | `1..65535`; must differ from `--http-port`. Persisted to `config.yaml`.                                                                  |
| `--replicas`             | int    | `1`                                | —                                  | `EPP_REPLICAS`                | Must be `>= 1`. `>= 2` creates `PodDisruptionBudget` (`minAvailable: 1`) and enables active-passive Lease failover.                      |
| `--worker-wait-timeout`  | int    | `30`                               | `defaults.worker_wait_timeout_sec` | `EPP_WORKER_WAIT_TIMEOUT_SEC` | Must be `> 0`. Persisted to `config.yaml`.                                                                                               |

### Execution Sequence

1. **Validate inputs & persist defaults:** checks `--worker-wait-timeout > 0`, `--replicas >= 1`, `ValidateGatewayDataPlaneOptions`, and `effectiveSettings.Validate()`. Persists `worker_wait_timeout_sec`, `http_port`, and `grpc_port` to `config.yaml`.
2. **Step 1 — Kubernetes connectivity:** `CheckReadiness` polls `kubectl cluster-info` up to 15 attempts (`2s` delay, `45s` total context timeout).
3. **Step 2 — OSCAR connectivity:** calls `GetClusterInfo` and `GetService(model)` (`5s` timeout). Logs a warning and proceeds if OSCAR is unreachable or service is not yet registered.
4. **Step 3 — Envoy AI Gateway (unless `--skip-gateway`):**
   - When `scripts/production/deploy-gateway.sh` exists in the repo checkout, runs it with `FORCE=<bool>`.
   - Otherwise uses Go `deployer.DeployGateway` (standalone binary mode).
   - Calls `deployer.DeployGatewayDataPlane` to apply `EnvoyProxy`, `GatewayClass`, and `Gateway`, and waits for proxy Deployment + Service convergence.
5. **Step 4 — EPP Pod & Service (native Go `DeployEPP`):**
   - Does **not** call `scripts/production/deploy-epp.sh`.
   - Unless `--no-build`, builds from `deploy/Dockerfile.epp` and calls `kind load docker-image` only when `kubectl config current-context` targets an existing `kind-<name>` cluster.
   - If no OSCAR auth env/config is set, attempts `detectInClusterOscarAuth` (`OSCAR_USERNAME` / `OSCAR_PASSWORD` from `deployment/oscar` in namespace `oscar`).
   - Calls `deployer.DeployEPP`, which syncs Secrets (+ SHA-256 annotations), applies embedded `epp-deployment.yaml`, reconciles PDB, optionally restarts on `--force`, and waits for rollout (`120s`).
6. **Step 5 — Attachment check:** removes legacy `EnvoyExtensionPolicy` (`envoy-ai-gateway-epp-ext-proc`) if present; `InferencePool.spec.endpointPickerRef` binds EPP per model over gRPC TLS.
7. **Summary:** resolves and prints the live Gateway endpoint via `ResolveGatewayEndpoint` (with `port-forward` hint if `ClusterIP` or TCP check fails).

---

## `oscar-im model`

Subcommands: `add` (alias: `connect`), `remove` (aliases: `disconnect`, `rm`), `list` (alias: `ls`).

For `add` and `remove`, flags and the positional `[model-name]` argument can appear in any order (`reorderFlagArgs`).

### `oscar-im model add [model-name]`

| Flag                  | Type   | Built-in Default                                              | `config.yaml` Fallback    | Env Fallback       | Notes                                               |
| :-------------------- | :----- | :------------------------------------------------------------ | :------------------------ | :----------------- | :-------------------------------------------------- |
| `[model-name]` (pos)  | string | `defaults.model`                                              | `defaults.model`          | —                  | Used if `--model` is omitted.                       |
| `--model`             | string | `""`                                                          | `defaults.model`          | —                  | Overrides positional argument.                      |
| `--namespace`         | string | `"oscar-svc"`                                                 | `defaults.namespace`      | `EPP_NAMESPACE`    | Target Kubernetes namespace.                        |
| `--gateway`           | string | `"envoy-ai-gateway"`                                          | —                         | —                  | Parent `Gateway` name.                              |
| `--gateway-namespace` | string | `""` (→ `--namespace`)                                        | —                         | —                  | Parent `Gateway` namespace.                         |
| `--backend-host`      | string | `""` (→ `<model>-kserve-workload-svc.<ns>.svc.cluster.local`) | —                         | —                  | Override backend FQDN.                              |
| `--backend-port`      | int    | `8000`                                                        | —                         | —                  | `InferencePool.spec.targetPorts[0].number`.         |
| `--grpc-port`         | int    | `9002`                                                        | `defaults.grpc_port`      | `EPP_GRPC_PORT`    | `InferencePool.spec.endpointPickerRef.port.number`. |
| `--oscar-endpoint`    | string | `"https://localhost.direct"`                                  | active cluster `endpoint` | `OSCAR_ENDPOINT`   | OSCAR REST URL for pre-flight verification.         |
| `--oscar-cluster`     | string | `"local"`                                                     | `current_cluster`         | `OSCAR_CLUSTER_ID` | OSCAR cluster ID.                                   |
| `--force`             | bool   | `false`                                                       | —                         | —                  | Force reapply flag passed to `ModelRouteOptions`.   |

Execution sequence (`45s` timeout): checks OSCAR `GetClusterInfo` + `GetService`, checks `EndpointDiscovery.ListEndpoints`, calls `deployer.ConnectModelRoute` (applies `InferencePool` + `AIGatewayRoute`), deletes legacy `EnvoyExtensionPolicy` if present, resolves live Gateway endpoint, and prints a `curl` test command.

### `oscar-im model remove [model-name]`

| Flag                 | Type   | Default                              | Env Fallback    | Notes                         |
| :------------------- | :----- | :----------------------------------- | :-------------- | :---------------------------- |
| `[model-name]` (pos) | string | `defaults.model`                     | —               | Used if `--model` is omitted. |
| `--model`            | string | `""`                                 | —               | Model name to disconnect.     |
| `--namespace`        | string | `defaults.namespace` (`"oscar-svc"`) | `EPP_NAMESPACE` | Target namespace.             |

Deletes `aigatewayroute/<model>-ai-route`, `inferencepool/<model>-pool`, and legacy `aiservicebackend/<model>-backend` and `backend/<model>-eg-backend` (`--ignore-not-found=true`, `30s` timeout).

### `oscar-im model list`

| Flag               | Type   | Default                                       | Env Fallback       | Notes                                           |
| :----------------- | :----- | :-------------------------------------------- | :----------------- | :---------------------------------------------- |
| `--namespace`      | string | `defaults.namespace` (`"oscar-svc"`)          | `EPP_NAMESPACE`    | Target namespace.                               |
| `--model`          | string | `defaults.model` (`"qwen2-5-05b-instruct"`)   | `EPP_MODEL_NAME`   | Default model filter passed to `MeshInspector`. |
| `--oscar-endpoint` | string | active cluster / `"https://localhost.direct"` | `OSCAR_ENDPOINT`   | OSCAR REST endpoint.                            |
| `--oscar-cluster`  | string | `current_cluster` / `"local"`                 | `OSCAR_CLUSTER_ID` | OSCAR cluster ID.                               |

Runs `MeshInspector.Inspect` (`20s` timeout) and prints connected models (route, accepted status, ready/total workers, discovered endpoints, backend target) plus unconnected OSCAR/KServe models.

---

## `oscar-im status` (aliases: `info`, `check`)

| Flag               | Type   | Default                                       | Env Fallback       | Notes                                                                        |
| :----------------- | :----- | :-------------------------------------------- | :----------------- | :--------------------------------------------------------------------------- |
| `--namespace`      | string | `defaults.namespace` (`"oscar-svc"`)          | `EPP_NAMESPACE`    | Target namespace.                                                            |
| `--model`          | string | `defaults.model` (`"qwen2-5-05b-instruct"`)   | `EPP_MODEL_NAME`   | If omitted, auto-resolves from first `AIGatewayRoute` in namespace.          |
| `--gateway`        | string | `"envoy-ai-gateway"`                          | —                  | Target Gateway resource name.                                                |
| `--oscar-endpoint` | string | active cluster / `"https://localhost.direct"` | `OSCAR_ENDPOINT`   | OSCAR REST endpoint.                                                         |
| `--oscar-cluster`  | string | `current_cluster` / `"local"`                 | `OSCAR_CLUSTER_ID` | OSCAR cluster ID.                                                            |
| `--http-port`      | int    | `defaults.http_port` (`9091`)                 | `EPP_HTTP_PORT`    | EPP HTTP `/verify` port.                                                     |
| `--gateway-port`   | int    | `8080`                                        | —                  | Local Gateway port checked by HTTP probe (`127.0.0.1:<port>`).               |
| `--json`           | bool   | `false`                                       | —                  | Emit indented `MeshStatusReport` JSON to stdout instead of formatted report. |

Always uses `ExtensionPolicyName="envoy-ai-gateway-epp-ext-proc"` and `EPPServiceName="oscar-inferencemesh-epp"` (`20s` timeout). See [Configuration & Status Schema]({{< relref "/reference/config-schema.md" >}}) for the exact `--json` schema.

---

## `oscar-im remove`

### Active Flags

| Flag             | Type   | Default                                     | Env Fallback     | Notes                                                                                                 |
| :--------------- | :----- | :------------------------------------------ | :--------------- | :---------------------------------------------------------------------------------------------------- |
| `--keep-gateway` | bool   | `false`                                     | —                | Retain Envoy Gateway, Envoy AI Gateway, and model routes; remove only `EnvoyExtensionPolicy` and EPP. |
| `--skip-gateway` | bool   | `false`                                     | —                | Alias for `--keep-gateway`.                                                                           |
| `--namespace`    | string | `defaults.namespace` (`"oscar-svc"`)        | `EPP_NAMESPACE`  | Target namespace.                                                                                     |
| `--model`        | string | `defaults.model` (`"qwen2-5-05b-instruct"`) | `EPP_MODEL_NAME` | Accepted flag (removal cleans labeled mesh resources across namespace).                               |
| `--gateway`      | string | `"envoy-ai-gateway"`                        | —                | Gateway name deleted when `--keep-gateway` is false.                                                  |

### Ignored Passthrough Flags (Accepted for `restart`)

These flags are parsed and ignored by `remove` so `oscar-im restart <flags>` can pass identical arguments to both `remove` and `init`:

`--no-build`, `--epp-image`, `--force`, `--oscar-endpoint`, `--oscar-cluster`, `--http-port`, `--grpc-port`, `--replicas`, `--worker-wait-timeout`, `--gateway-port`, `--gateway-service-type`, `--gateway-node-port`.

### Execution Sequence

1. **Step 1 — Kubernetes connectivity:** polls `kubectl cluster-info` up to 5 attempts (`2s` delay, `30s` context timeout).
2. **Step 2 — `EnvoyExtensionPolicy`:** runs `scripts/production/deploy-extension-policy.sh --delete` (with `NAMESPACE`) when in a repo checkout; otherwise calls Go `deployer.RemoveExtensionPolicy`.
3. **Step 3 — EPP resources:** runs `scripts/production/deploy-epp.sh --delete` (with `NAMESPACE`) when in a repo checkout; otherwise calls Go `deployer.RemoveEPP`.
4. **Step 4 — Gateways (unless `--keep-gateway`):**
   - Deletes labeled `aigatewayroute,inferencepool,aiservicebackend,backend` (`app.kubernetes.io/part-of=oscar-inferencemesh`) in `--namespace`.
   - Calls Go `deployer.RemoveGatewayDataPlane` (`Gateway` and `EnvoyProxy`).
   - Runs `scripts/production/deploy-gateway.sh --uninstall` when in a repo checkout; otherwise calls Go `deployer.RemoveGateway`.

---

## `oscar-im restart`

Calls `handleRemove(args, true)` followed immediately by `handleInit(args, true)`. Accepts the union of `init` and `remove` flags.

---

## `oscar-im config`

| Subcommand | Aliases        | Arguments        | Behavior                                                                                                                                                                                                  |
| :--------- | :------------- | :--------------- | :-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| _(none)_   | —              | —                | Launches the 10-screen Bubble Tea TUI (or headless stdin fallback if non-TTY).                                                                                                                            |
| `view`     | `show`, `cat`  | —                | Prints active `config.yaml` as YAML.                                                                                                                                                                      |
| `path`     | —              | —                | Prints resolved path from `GetConfigFilePath()`.                                                                                                                                                          |
| `use`      | `use-cluster`  | `<cluster-name>` | Switches `current_cluster` and saves `config.yaml`. Fails if cluster does not exist.                                                                                                                      |
| `import`   | `import-oscar` | `[path]`         | Imports clusters from `[path]` or `~/.oscar-cli/config.yaml` and saves.                                                                                                                                   |
| `set`      | —              | `<key> <value>`  | Updates one of the exact 10 supported keys (see [Configuration Guide]({{< relref "/guides/configuration-guide.md#the-exact-10-oscar-im-config-set-keys" >}})). Rejects `min_replicas` and `max_replicas`. |
| `help`     | `--help`, `-h` | —                | Prints `config` usage.                                                                                                                                                                                    |
