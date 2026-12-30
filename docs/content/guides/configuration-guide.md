el ---
title: Configuration Guide
description: 4-tier configuration precedence, XDG file resolution and permissions, full annotated config.yaml, oscar-im config commands, and the 10-screen Bubble Tea TUI.
weight: 20

---

`oscar-im` and the `epp` binary share a single configuration model backed by persistent YAML, environment variables, and CLI flags. This guide covers precedence, file security, every supported `config set` key, and the interactive terminal UI.

## Precedence Order (4 Tiers)

Highest priority wins:

1. **CLI flags** passed to `oscar-im` (or `--port` on `epp`).
2. **Environment variables** (for example `EPP_ROUTING_MODE`, `OSCAR_ENDPOINT`, `EPP_FEDERATED_CLUSTERS_JSON`).
3. **Persistent YAML file** (`config.yaml`, loaded read-only by `epp` so `readOnlyRootFilesystem: true` works cleanly).
4. **Built-in defaults** compiled into `src/internal/config/settings.go` and `file_config.go`.

{{< callout type="note" >}}
When `oscar-im init` runs with explicit `--worker-wait-timeout`, `--http-port`, or `--grpc-port` values (or their defaults), `persistInitDefaults` writes those three values back to `defaults` in `config.yaml`.
{{< /callout >}}

## Config File Path Resolution and Permissions

`GetConfigFilePath()` resolves the active configuration file in this exact order:

1. `$OSCAR_IM_CONFIG` (if non-empty).
2. `$INFERENCEMESH_CONFIG` (legacy override, if non-empty).
3. `$XDG_CONFIG_HOME/oscar-im/config.yaml` (if `XDG_CONFIG_HOME` is set).
4. `~/.config/oscar-im/config.yaml` (if it exists).
5. `~/.config/inferencemesh/config.yaml` (legacy fallback, if it exists).
6. `~/.config/oscar-im/config.yaml` (canonical creation target).

Security and seeding behavior:

- `SaveFileConfig` creates the parent directory with mode **`0700`** and writes `config.yaml` with mode **`0600`**.
- `LoadOrCreateFileConfig` (used by `oscar-im`) creates the file on first run and automatically attempts to seed cluster profiles from **`~/.oscar-cli/config.yaml`**.
- `LoadFileConfigIfExists` (used by `epp`) never creates directories or files, returning `(nil, nil)` when absent.

## Full Annotated `config.yaml`

```yaml
# Name of the active cluster profile inside `clusters`
current_cluster: local

clusters:
  local:
    # OSCAR REST endpoint (host-local/loopback/localhost.direct aliases are normalized
    # to http://oscar.oscar.svc.cluster.local:8080 inside the EPP pod)
    endpoint: https://localhost.direct
    auth_user: "" # Optional Basic Auth username
    auth_password: "" # Optional Basic Auth password
    auth_token: "" # Optional Bearer token (takes precedence over Basic Auth)
    ssl_verify: false # Set true in production to verify TLS certificates

    # Optional multi-cluster federation fields (used when referenced in defaults.federated_clusters)
    # kube_api_server: https://k8s-remote.example.org:6443
    # kube_context: remote-ctx
    # kubeconfig_path: /path/to/kubeconfig
    # kube_token: ""
    # kube_token_file: /path/to/token
    # kube_ca_file: /path/to/ca.crt
    # namespace: oscar-svc
    # routable_address: "pod_ip"   # or reachable IP/hostname
    # routable_port: 8000          # optional port override (0 = worker container port)

defaults:
  namespace: oscar-svc
  model: qwen2-5-05b-instruct
  http_port: 9091
  grpc_port: 9002
  worker_wait_timeout_sec: 30
  routing_mode: composite_score # pass_through | composite_score | least_kv_cache | least_queue_depth

  # Edit these directly in config.yaml or via EPP_* env vars (not exposed in `config set`):
  weight_kv: 1.0
  weight_waiting: 0.5
  weight_running: 0.1

  metrics_scrape_timeout_sec: 1.5
  metrics_max_age_sec: 10.0

  autoscaler_mode: active # active | no_op
  kv_cache_upscale_threshold: 0.80
  kv_cache_downscale_threshold: 0.30
  waiting_queue_upscale_threshold: 5
  waiting_queue_downscale_threshold: 0
  scale_up_cooldown_sec: 30
  scale_down_cooldown_sec: 120
  reconcile_interval_sec: 10

  # Optional list of cluster names from `clusters` to federate
  # federated_clusters:
  #   - local
  #   - remote-eu
```

For exact YAML/JSON tags and validation bounds, see [Configuration Schema]({{< relref "/reference/config-schema.md" >}}).

## CLI Subcommands (`oscar-im config`)

```bash
oscar-im config                      # Launch interactive Bubble Tea TUI (or headless fallback if non-TTY)
oscar-im config view                 # Print current YAML (aliases: show, cat)
oscar-im config path                 # Print resolved path to active config.yaml
oscar-im config use <cluster-name>   # Switch active cluster (alias: use-cluster)
oscar-im config import [path]        # Import clusters from ~/.oscar-cli/config.yaml (alias: import-oscar)
oscar-im config set <key> <value>    # Update one of the 10 supported default keys
```

### The Exact 10 `oscar-im config set` Keys

`oscar-im config set` accepts **exactly** these 10 keys (case-insensitive):

| Key                               | Type   | Validation                                                                  | Maps To                                    |
| :-------------------------------- | :----- | :-------------------------------------------------------------------------- | :----------------------------------------- |
| `model`                           | string | non-empty                                                                   | `defaults.model`                           |
| `namespace`                       | string | non-empty                                                                   | `defaults.namespace`                       |
| `http_port`                       | int    | `1..65535`                                                                  | `defaults.http_port`                       |
| `grpc_port`                       | int    | `1..65535`                                                                  | `defaults.grpc_port`                       |
| `worker_wait_timeout_sec`         | int    | `> 0`                                                                       | `defaults.worker_wait_timeout_sec`         |
| `routing_mode`                    | string | `pass_through`, `composite_score`, `least_kv_cache`, or `least_queue_depth` | `defaults.routing_mode`                    |
| `metrics_scrape_timeout_sec`      | float  | finite, `> 0`                                                               | `defaults.metrics_scrape_timeout_sec`      |
| `metrics_max_age_sec`             | float  | finite, `> 0`                                                               | `defaults.metrics_max_age_sec`             |
| `kv_cache_upscale_threshold`      | float  | finite, `(0, 1]`                                                            | `defaults.kv_cache_upscale_threshold`      |
| `waiting_queue_upscale_threshold` | int    | `>= 0` (`0` disables queue-triggered upscale)                               | `defaults.waiting_queue_upscale_threshold` |

{{< callout type="important" >}}

- **`min_replicas` and `max_replicas` are explicitly rejected** with: `min_replicas cannot be configured in oscar-im: OSCAR is the source of truth for service min_scale/max_scale (query with 'oscar-im status')`.
- **`config set` enforces cross-field invariants** before writing `config.yaml`: `http_port` and `grpc_port` must differ, `kv_cache_upscale_threshold` must exceed the effective downscale threshold, and `waiting_queue_upscale_threshold` must exceed the effective downscale threshold (or both `0` to disable queue-triggered upscale).
- **Advanced keys** (`weight_kv`, `weight_waiting`, `weight_running`, `autoscaler_mode`, `kv_cache_downscale_threshold`, `waiting_queue_downscale_threshold`, `scale_up_cooldown_sec`, `scale_down_cooldown_sec`, `reconcile_interval_sec`, and `federated_clusters`) are **not** supported by `oscar-im config set`. Edit `config.yaml` directly or pass the corresponding `EPP_*` environment variables.
  {{< /callout >}}

## Interactive Bubble Tea TUI Guide

Running `oscar-im config` in an interactive terminal launches a full-screen (`WithAltScreen`) Bubble Tea state machine styled with Lip Gloss. It displays a live header card with the config path, active cluster and endpoint, target model, and namespace.

### All 10 Screens

| #   | Screen (`screenState`)                              | Purpose                                                                                                                                                                                      | Keybindings                                                                                   |
| :-- | :-------------------------------------------------- | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | :-------------------------------------------------------------------------------------------- |
| 1   | Main Menu (`stateMainMenu`)                         | 8 actions: Switch cluster, Add/edit cluster, Delete cluster, Edit defaults, Import from `~/.oscar-cli/config.yaml`, View YAML, Save, Exit.                                                   | `↑`/`k`, `↓`/`j` move; `enter` select; `s` save; `q`/`esc` exit (prompts if dirty)            |
| 2   | Switch Active Cluster (`stateSwitchCluster`)        | Displays sorted clusters with `[✓]` on the active one plus `< Back to Main Menu`.                                                                                                            | `↑`/`k`, `↓`/`j` move; `enter` activate; `esc`/`q` back                                       |
| 3   | Select Cluster to Edit (`stateClusterListForEdit`)  | Lists existing clusters, `[+ Add New Cluster]`, and `< Back to Main Menu`.                                                                                                                   | `↑`/`k`, `↓`/`j` move; `enter` choose; `esc`/`q` back                                         |
| 4   | Cluster Form (`stateClusterForm`)                   | 4 text inputs (`Cluster Name / ID`, `Endpoint URL`, `Auth Username`, masked `Auth Password/Token`), `SSL Verification` toggle, `[ Save Cluster ]`, `[ Cancel ]`.                             | `tab`/`↓` next; `shift+tab`/`↑` prev; `space`/`enter` toggle SSL; `ctrl+s` save; `esc` cancel |
| 5   | Select Cluster to Delete (`stateDeleteClusterList`) | Lists sorted clusters and `< Back to Main Menu`.                                                                                                                                             | `↑`/`k`, `↓`/`j` move; `enter` choose; `esc`/`q` cancel                                       |
| 6   | Confirm Delete (`stateConfirmDeleteCluster`)        | Confirmation prompt before removing the cluster (picks another remaining cluster if deleting the active one).                                                                                | `y`/`enter` confirm; `n`/`esc`/`q` cancel                                                     |
| 7   | Edit Runtime Defaults (`stateEditDefaults`)         | Lists `Model Name`, `Kubernetes Namespace`, `HTTP Verification Port`, `gRPC ext_proc Port`, and `< Back to Main Menu`.                                                                       | `↑`/`k`, `↓`/`j` move; `enter` edit; `esc`/`q` back                                           |
| 8   | Edit Default Field (`stateEditDefaultField`)        | Single text input for the chosen default field (non-empty strings for model/namespace; `1..65535` non-colliding ints for ports; shows an error notice and stays on screen on invalid input). | `enter` apply; `esc` cancel                                                                   |
| 9   | YAML Preview (`stateShowYAML`)                      | Read-only marshaled preview of the in-memory `FileConfig`.                                                                                                                                   | `enter`/`esc`/`q` return to main menu                                                         |
| 10  | Confirm Exit (`stateConfirmExit`)                   | Shown only when `dirty == true`: `Save changes and exit`, `Discard changes and exit`, `Cancel (return to menu)`.                                                                             | `↑`/`k`, `↓`/`j` move; `enter` choose; `esc` return                                           |

`Ctrl+C` exits immediately from any screen.

{{< callout type="note" >}}
**Cluster Edit Preservation & Rename Safety:** Saving a cluster in the interactive Bubble Tea Cluster Form preserves untouched `auth_token` and federation fields (`kube_api_server`, `kube_context`, `kubeconfig_path`, `kube_token`, `kube_token_file`, `kube_ca_file`, `namespace`, `routable_address`, `routable_port`). Renaming rejects collisions with existing clusters and updates matching entries in `defaults.federated_clusters`; deleting a cluster deterministically picks the alphabetically first remaining cluster (if active) and prunes it from `defaults.federated_clusters`.
{{< /callout >}}

### Headless / Non-Interactive Fallback

When `stdin` is not a TTY (pipes, CI scripts), `RunConfigInteractive` enters `runHeadlessFallback` instead of Bubble Tea. It accepts newline-delimited commands:

- `view` — prints current YAML configuration.
- `save` — persists current configuration to disk (`0600`).
- `exit` or `quit` — terminates the loop.
