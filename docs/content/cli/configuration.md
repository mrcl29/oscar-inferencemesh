---
title: Configuration Guide
description: Precedence, config.yaml path and annotated example, oscar-im config commands, supported keys, and interactive TUI.
weight: 20
---

`oscar-im` and `epp` share one configuration model across YAML, environment variables, and CLI flags.

## Precedence (Highest Wins)

1. **CLI flags** (`oscar-im` flags or `epp --port`).
2. **Environment variables** (`EPP_*`, `OSCAR_*`).
3. **`config.yaml`** (loaded read-only by `epp`).
4. **Built-in defaults.**

{{< callout type="note" >}}
`oscar-im init` persists `--worker-wait-timeout`, `--http-port`, and `--grpc-port` back into `defaults` in `config.yaml`.
{{< /callout >}}

## Config File Path & Permissions

Resolved in order:

1. `$OSCAR_IM_CONFIG`
2. `$INFERENCEMESH_CONFIG` (legacy)
3. `$XDG_CONFIG_HOME/oscar-im/config.yaml`
4. `~/.config/oscar-im/config.yaml` (if present)
5. `~/.config/inferencemesh/config.yaml` (legacy, if present)
6. `~/.config/oscar-im/config.yaml` (creation target)

Parent directories are created with mode `0700` and `config.yaml` with mode `0600`. On first run, `oscar-im` seeds cluster profiles from `~/.oscar-cli/config.yaml` when available; `epp` never creates files.

## Annotated `config.yaml`

```yaml
current_cluster: local

clusters:
  local:
    # Loopback / localhost.direct aliases rewrite to http://oscar.oscar.svc.cluster.local:8080 inside EPP
    endpoint: https://localhost.direct
    auth_user: "" # Optional Basic Auth
    auth_password: ""
    auth_token: "" # Optional Bearer token (preferred over Basic Auth)
    ssl_verify: false # Set true in production

    # Optional multi-cluster federation fields (used with defaults.federated_clusters)
    # kube_api_server: https://k8s-remote.example.org:6443
    # kube_context: remote-ctx
    # kubeconfig_path: /path/to/kubeconfig
    # kube_token: ""
    # kube_token_file: /path/to/token
    # kube_ca_file: /path/to/ca.crt
    # namespace: oscar-svc
    # routable_address: "pod_ip"   # or reachable IP/hostname
    # routable_port: 8000          # 0 = worker container port

defaults:
  namespace: oscar-svc
  model: qwen2-5-05b-instruct
  http_port: 9091
  grpc_port: 9002
  worker_wait_timeout_sec: 30
  routing_mode: composite_score # pass_through | composite_score | least_kv_cache | least_queue_depth

  # YAML/env only (not in `config set`):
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

  # federated_clusters:
  #   - local
  #   - remote-eu
```

For field types and JSON output structure, see [Configuration & Status Schema]({{< relref "/reference/config-schema.md" >}}).

## CLI Subcommands

```bash
oscar-im config                      # Interactive TUI (non-TTY stdin fallback)
oscar-im config view                 # Print YAML (aliases: show, cat)
oscar-im config path                 # Print resolved file path
oscar-im config use <cluster-name>   # Switch active cluster (alias: use-cluster)
oscar-im config import [path]        # Import from ~/.oscar-cli/config.yaml (alias: import-oscar)
oscar-im config set <key> <value>    # Update one of the 10 supported keys
```

### The Exact 10 `oscar-im config set` Keys

Case-insensitive:

| Key                               | Type   | Validation                                                               |
| :-------------------------------- | :----- | :----------------------------------------------------------------------- |
| `model`                           | string | non-empty                                                                |
| `namespace`                       | string | non-empty                                                                |
| `http_port`                       | int    | `1..65535`                                                               |
| `grpc_port`                       | int    | `1..65535`                                                               |
| `worker_wait_timeout_sec`         | int    | `> 0`                                                                    |
| `routing_mode`                    | string | `pass_through`, `composite_score`, `least_kv_cache`, `least_queue_depth` |
| `metrics_scrape_timeout_sec`      | float  | finite, `> 0`                                                            |
| `metrics_max_age_sec`             | float  | finite, `> 0`                                                            |
| `kv_cache_upscale_threshold`      | float  | finite, `(0, 1]`                                                         |
| `waiting_queue_upscale_threshold` | int    | `>= 0` (`0` disables queue upscale)                                      |

{{< callout type="important" >}}

- **`min_replicas` / `max_replicas` are rejected:** OSCAR is the live source of truth for service scale bounds.
- **Cross-field checks apply:** `http_port != grpc_port`, `kv_cache_upscale_threshold >` downscale threshold, and `waiting_queue_upscale_threshold >` downscale threshold (or both `0`).
- **Advanced keys** (weights, `autoscaler_mode`, downscale thresholds, cooldowns, `reconcile_interval_sec`, `federated_clusters`) must be edited in `config.yaml` or set via `EPP_*` env vars.
  {{< /callout >}}

## Interactive TUI

Running `oscar-im config` in a TTY opens a full-screen TUI to switch, add, edit, or delete clusters, edit core defaults (`model`, `namespace`, `http_port`, `grpc_port`), import from `~/.oscar-cli/config.yaml`, preview YAML, and save (prompting if you exit with unsaved changes).

| Keys                | Action                                         |
| :------------------ | :--------------------------------------------- |
| `↑`/`k`, `↓`/`j`    | Move selection                                 |
| `enter`             | Select / confirm (toggles SSL in cluster form) |
| `tab` / `shift+tab` | Next / previous field in cluster form          |
| `ctrl+s`            | Save cluster form                              |
| `s`                 | Save config from main menu                     |
| `esc` / `q`         | Back / exit                                    |
| `ctrl+c`            | Quit immediately                               |

{{< callout type="note" >}}
Editing a cluster in the TUI preserves untouched `auth_token` and federation fields. Renaming or deleting a cluster updates `defaults.federated_clusters` automatically.
{{< /callout >}}

When `stdin` is not a TTY, `oscar-im config` accepts newline-delimited `view`, `save`, and `exit`/`quit` commands.
