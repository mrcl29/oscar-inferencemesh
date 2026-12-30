---
title: "CLI & Configuration"
description: "Complete command, flag, environment variable, and YAML configuration reference for oscar-im and the epp runtime."
weight: 15
---

Use **`oscar-im`** to deploy Envoy AI Gateway and the Endpoint Picker (EPP), attach models, tune routing and autoscaling defaults, and diagnose cluster health. Configuration precedence is **CLI Flag > Environment Variable > `config.yaml` > Built-in Default**.

## Essential Commands

| Command                         | Purpose                                                                                                  |
| :------------------------------ | :------------------------------------------------------------------------------------------------------- |
| `oscar-im init`                 | Install Envoy Gateway & Envoy AI Gateway and deploy the EPP control plane.                               |
| `oscar-im model add <model>`    | Attach a model via `InferencePool` and `AIGatewayRoute`.                                                 |
| `oscar-im model list`           | List connected and unconnected OSCAR/KServe models.                                                      |
| `oscar-im model remove <model>` | Disconnect a model and delete its route resources.                                                       |
| `oscar-im status`               | Inspect cluster, OSCAR bounds, workers, Gateway, and EPP health (`--json` for automation).               |
| `oscar-im config`               | Launch the interactive configuration TUI or edit `config.yaml` (`view`, `path`, `use`, `import`, `set`). |
| `oscar-im restart`              | Recreate the mesh with the provided flags (`--keep-gateway` to restart EPP only).                        |
| `oscar-im remove`               | Remove EPP resources, model routes, and Gateway Helm releases.                                           |

## CLI & Runtime Pages

1. **[`oscar-im` CLI Reference]({{< relref "/cli/oscar-im.md" >}})** — Every command, alias, positional argument, flag, default, and env fallback.
2. **[Configuration Guide]({{< relref "/cli/configuration.md" >}})** — 4-tier precedence, `config.yaml` format, `oscar-im config set` keys, and the interactive TUI.
3. **[`epp` Runtime Reference]({{< relref "/cli/epp-runtime.md" >}})** — Runtime flags, all environment variables, validation bounds, ports, and container hardening.

{{< callout type="important" title="OSCAR Owns Scale Bounds" >}}
Replica bounds `[min_scale, max_scale]` are read live from OSCAR v4.4+ on every evaluation. `oscar-im config set min_replicas|max_replicas` is intentionally rejected so scaling limits never drift from OSCAR service definitions.
{{< /callout >}}
