---
title: "CLI Reference: oscar-im"
description: Reference for oscar-im commands, aliases, flags, defaults, and environment variable fallbacks.
weight: 10
---

`oscar-im` (`v0.1.0`) is the operator CLI for deploying, connecting models to, inspecting, configuring, restarting, and removing OSCAR InferenceMesh.

Precedence: **CLI Flag > Environment Variable > `config.yaml` > Built-in Default**.

## Top-Level Commands

| Command   | Aliases           | Purpose                                                               |
| :-------- | :---------------- | :-------------------------------------------------------------------- |
| `init`    | —                 | Install Envoy AI Gateway, deploy EPP, and print the Gateway endpoint. |
| `model`   | —                 | Attach, disconnect, or list models (`add`, `remove`, `list`).         |
| `status`  | `info`, `check`   | Inspect cluster, OSCAR, workers, Gateway, and EPP health.             |
| `remove`  | —                 | Remove EPP resources and (optionally) Gateway releases.               |
| `restart` | —                 | Run `remove` followed by `init` with the same flags.                  |
| `config`  | —                 | Edit `config.yaml` or launch the interactive TUI.                     |
| `version` | `--version`, `-v` | Print CLI version.                                                    |
| `help`    | `--help`, `-h`    | Print usage.                                                          |

## Common Flags

Shared across commands (noted below as _+ Common Flags_).

| Flag               | Default                      | Env                | Notes                                                                                                                    |
| :----------------- | :--------------------------- | :----------------- | :----------------------------------------------------------------------------------------------------------------------- |
| `--namespace`      | `"oscar-svc"`                | `EPP_NAMESPACE`    | Fallback: `defaults.namespace`.                                                                                          |
| `--model`          | `"qwen2-5-05b-instruct"`     | `EPP_MODEL_NAME`   | Fallback: `defaults.model`.                                                                                              |
| `--oscar-endpoint` | `"https://localhost.direct"` | `OSCAR_ENDPOINT`   | Fallback: active cluster `endpoint`. Loopback aliases rewrite to `http://oscar.oscar.svc.cluster.local:8080` in-cluster. |
| `--oscar-cluster`  | `"local"`                    | `OSCAR_CLUSTER_ID` | Fallback: `current_cluster`.                                                                                             |
| `--gateway`        | `"envoy-ai-gateway"`         | —                  | Gateway resource name.                                                                                                   |

---

## `oscar-im init`

_+ Common Flags._ Provisions Envoy AI Gateway and the EPP Deployment/Service.

| Flag                     | Default                            | Env                           | Notes                                                                        |
| :----------------------- | :--------------------------------- | :---------------------------- | :--------------------------------------------------------------------------- |
| `--no-build`             | `false`                            | —                             | Skip Docker build; use `--epp-image` as-is.                                  |
| `--epp-image`            | `"oscar-inferencemesh-epp:latest"` | `EPP_IMAGE`                   | Warns if unpinned/`:latest` on remote clusters.                              |
| `--skip-gateway`         | `false`                            | —                             | Alias: `--keep-gateway`. Skip Gateway installation.                          |
| `--force`                | `false`                            | —                             | Force Helm/manifest reinstall and EPP rollout restart.                       |
| `--gateway-port`         | `8080`                             | —                             | Gateway HTTP listener port.                                                  |
| `--gateway-service-type` | `"NodePort"`                       | `GATEWAY_SERVICE_TYPE`        | `NodePort`, `LoadBalancer`, or `ClusterIP`.                                  |
| `--gateway-node-port`    | `0`                                | `GATEWAY_NODE_PORT`           | `0` = auto-assign; fixed: `30000..32767` (`NodePort` only).                  |
| `--http-port`            | `9091`                             | `EPP_HTTP_PORT`               | `1..65535`, `!= --grpc-port`. Saved to `config.yaml`.                        |
| `--grpc-port`            | `9002`                             | `EPP_GRPC_PORT`               | `1..65535`, `!= --http-port`. Saved to `config.yaml`.                        |
| `--replicas`             | `1`                                | `EPP_REPLICAS`                | `>= 1`. `>= 2` creates a `PodDisruptionBudget` and enables `Lease` failover. |
| `--worker-wait-timeout`  | `30`                               | `EPP_WORKER_WAIT_TIMEOUT_SEC` | Seconds (`> 0`). Saved to `config.yaml`.                                     |

What it does:

- Verifies Kubernetes and OSCAR connectivity (warns and continues if OSCAR or the model is not yet reachable).
- Installs Envoy Gateway, Envoy AI Gateway, and the `Gateway` data plane unless `--skip-gateway`.
- Builds (unless `--no-build`) and deploys EPP with Secrets, SHA-256 rollout annotations, RBAC, and optional PDB; auto-detects OSCAR credentials from `deployment/oscar` when none are set.
- Removes any legacy `EnvoyExtensionPolicy` and prints the resolved Gateway endpoint.

---

## `oscar-im model`

Subcommands: `add` (`connect`), `remove` (`disconnect`, `rm`), `list` (`ls`). For `add` and `remove`, `[model-name]` and flags may appear in any order.

### `model add [model-name]`

_+ Common Flags._ Creates `InferencePool` + `AIGatewayRoute` for the model, verifies OSCAR and worker endpoints, removes any legacy `EnvoyExtensionPolicy`, and prints a test `curl` command.

| Flag                  | Default                                              | Env             | Notes                           |
| :-------------------- | :--------------------------------------------------- | :-------------- | :------------------------------ |
| `--gateway-namespace` | `--namespace`                                        | —               | Parent `Gateway` namespace.     |
| `--backend-host`      | `<model>-kserve-workload-svc.<ns>.svc.cluster.local` | —               | Override backend FQDN.          |
| `--backend-port`      | `8000`                                               | —               | Worker port in `InferencePool`. |
| `--grpc-port`         | `9002`                                               | `EPP_GRPC_PORT` | Fallback: `defaults.grpc_port`. |
| `--force`             | `false`                                              | —               | Force reapply route manifests.  |

### `model remove [model-name]`

Accepts `--namespace` and `--model` (or positional `[model-name]`). Deletes `<model>-ai-route`, `<model>-pool`, and legacy backend resources.

### `model list`

Accepts Common Flags (except `--gateway`). Lists connected models (route status, workers, endpoints) and unconnected OSCAR/KServe services.

---

## `oscar-im status` (aliases: `info`, `check`)

_+ Common Flags._ Runs live diagnostics across Kubernetes, OSCAR, workers, Gateway, and EPP.

| Flag             | Default | Env             | Notes                                                                                                 |
| :--------------- | :------ | :-------------- | :---------------------------------------------------------------------------------------------------- |
| `--http-port`    | `9091`  | `EPP_HTTP_PORT` | Fallback: `defaults.http_port`.                                                                       |
| `--gateway-port` | `8080`  | —               | Local port probed on `127.0.0.1`.                                                                     |
| `--json`         | `false` | —               | Emit JSON report (see [Configuration & Status Schema]({{< relref "/reference/config-schema.md" >}})). |

When `--model` is omitted, auto-selects the model from the first `AIGatewayRoute` in the namespace.

---

## `oscar-im remove`

Accepts `--namespace`, `--model`, `--gateway`, and:

| Flag             | Default | Env | Notes                                                                    |
| :--------------- | :------ | :-- | :----------------------------------------------------------------------- |
| `--keep-gateway` | `false` | —   | Alias: `--skip-gateway`. Keep Gateway and model routes; remove only EPP. |

What it does:

- Verifies Kubernetes connectivity and removes any legacy `EnvoyExtensionPolicy`.
- Deletes EPP Deployment, Service, RBAC, Secrets, PDB, and Lease.
- Unless `--keep-gateway`, deletes labeled model routes, `Gateway`/`EnvoyProxy`, and Gateway Helm releases.

Ignored passthrough flags (accepted so `restart` can forward `init` flags): `--no-build`, `--epp-image`, `--force`, `--oscar-endpoint`, `--oscar-cluster`, `--http-port`, `--grpc-port`, `--replicas`, `--worker-wait-timeout`, `--gateway-port`, `--gateway-service-type`, `--gateway-node-port`.

---

## `oscar-im restart`

Runs `remove` then `init` with the same flags; accepts the union of their flags.

---

## `oscar-im config`

| Subcommand | Aliases        | Arguments       | Behavior                                                                                                                                                                           |
| :--------- | :------------- | :-------------- | :--------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| _(none)_   | —              | —               | Launch the interactive TUI (plain stdin fallback if non-TTY).                                                                                                                      |
| `view`     | `show`, `cat`  | —               | Print `config.yaml`.                                                                                                                                                               |
| `path`     | —              | —               | Print resolved config file path.                                                                                                                                                   |
| `use`      | `use-cluster`  | `<cluster>`     | Switch `current_cluster` and save.                                                                                                                                                 |
| `import`   | `import-oscar` | `[path]`        | Import clusters from `[path]` or `~/.oscar-cli/config.yaml`.                                                                                                                       |
| `set`      | —              | `<key> <value>` | Set one of the 10 supported keys (see [Configuration Guide]({{< relref "/cli/configuration.md#the-exact-10-oscar-im-config-set-keys" >}})). Rejects `min_replicas`/`max_replicas`. |
| `help`     | `--help`, `-h` | —               | Print `config` usage.                                                                                                                                                              |
