---
title: Reference
description: Exhaustive technical reference for the oscar-im CLI, epp runtime binary, YAML/JSON schemas, HTTP/gRPC/OSCAR protocols, Kubernetes resources, and scripts/benchmarks.
weight: 50
---

Exact, source-verified contracts for **OSCAR InferenceMesh** (`oscar-im v0.1.0`). Every flag, default, environment variable, schema field, protocol phase, RBAC rule, and script option is derived directly from the repository source.

| Reference Page                                                                        | Scope                                                                                                                                                                      |
| :------------------------------------------------------------------------------------ | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [CLI: `oscar-im`]({{< relref "/reference/cli-oscar-im.md" >}})                        | Every command, alias, positional argument, flag, default, env fallback, passthrough flag, and step-by-step execution sequence.                                             |
| [CLI & Runtime: `epp`]({{< relref "/reference/cli-epp.md" >}})                        | `--self-check`, `--port`, all 30+ environment variables, `Settings.Validate()` bounds, `Dockerfile.epp`, security context, ports, and shutdown order.                      |
| [Configuration & Status Schema]({{< relref "/reference/config-schema.md" >}})         | Full YAML/JSON schema for `FileConfig`, `ClusterConfig`, `DefaultsConfig`, `FederatedClusterConfig`, and `oscar-im status --json` (`MeshStatusReport`).                    |
| [API & Protocols]({{< relref "/reference/api-protocols.md" >}})                       | HTTP endpoints, gRPC `ext_proc` TLS+ALPN 6-phase contract, headers & `envoy.lb` metadata, `503`/cancel behavior, and OSCAR v4 REST endpoints.                              |
| [Kubernetes Resources]({{< relref "/reference/kubernetes-resources.md" >}})           | Helm charts/versions/values, every managed Kubernetes resource, exact least-privilege RBAC rules, Secrets + SHA-256 annotations, PDB, Lease, and `embed.go` templating.    |
| [Scripts, Examples & Benchmarks]({{< relref "/reference/scripts-and-examples.md" >}}) | Catalog of every script in `scripts/production/`, `scripts/development/`, `scripts/development/utils/`, every file in `examples/`, and all CLI flags of `benchmarks/*.py`. |
