---
title: Guides
description: Practical operator guides for production use cases, day-2 operations, and troubleshooting.
weight: 40
---

Operational guides for running **OSCAR InferenceMesh** in single-cluster, serverless, multi-model, high-availability, and federated deployments. Start with the scenario that matches your workload, then consult [CLI & Configuration]({{< relref "/cli/_index.md" >}}) and [Reference]({{< relref "/reference/_index.md" >}}) for exhaustive flags, environment variables, schemas, and protocol contracts.

## Guide Catalog

| Guide                                                                                        | Purpose                                                                                                             | Best Starting Point For                                                                                        |
| :------------------------------------------------------------------------------------------- | :------------------------------------------------------------------------------------------------------------------ | :------------------------------------------------------------------------------------------------------------- |
| [Use Cases]({{< relref "/guides/use-cases.md" >}})                                           | Five end-to-end production recipes with architecture notes, commands, and YAML configs.                             | Picking a deployment pattern (load balancing, scale-to-zero, multi-model, HA, federation).                     |
| [Configuration Guide]({{< relref "/cli/configuration.md" >}})                                | 4-tier precedence, `config.yaml`, `oscar-im config` subcommands, and the interactive TUI.                           | Persisting defaults, managing multiple OSCAR clusters, or configuring keys not exposed via `config set`.       |
| [Operations and Troubleshooting]({{< relref "/guides/operations-and-troubleshooting.md" >}}) | `status`/`info`/`check` walkthrough, actionable `WARN`/`FAIL` findings, endpoint discovery, secrets, and playbooks. | Diagnosing degraded routing, missing CRDs, Envoy Gateway `v1.9.3` `FailOpen` behavior, or credential rotation. |

## Core Principles Across All Guides

- **OSCAR owns replica bounds:** `[min_scale, max_scale]` is read live from OSCAR on every evaluation. `oscar-im` never stores or sets `min_replicas`/`max_replicas`.
- **Per-model `ext_proc` attachment:** Models bind to EPP natively via `InferencePool.spec.endpointPickerRef` (gRPC TLS with HTTP/2 ALPN on port `9002`), not a gateway-wide `EnvoyExtensionPolicy`.
- **Native Go deployment:** `oscar-im init` deploys EPP directly via Go (`DeployEPP`) using embedded manifests. Gateway installation delegates to `scripts/production/deploy-gateway.sh` when executed inside a repository checkout and falls back to the embedded Go deployer in standalone mode.
