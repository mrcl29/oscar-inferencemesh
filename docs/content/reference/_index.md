---
title: Reference
description: Technical reference for YAML/JSON schemas, HTTP/gRPC/OSCAR protocols, Kubernetes resources, and production scripts/examples.
weight: 50
---

Production technical specifications for **OSCAR InferenceMesh** (`oscar-im v0.1.0`). For CLI commands, flags, environment variables, and `config.yaml`, see **[CLI & Configuration]({{< relref "/cli/_index.md" >}})**.

| Reference Page                                                                       | Scope                                                                                                                                            |
| :----------------------------------------------------------------------------------- | :----------------------------------------------------------------------------------------------------------------------------------------------- |
| [Configuration & Status Schema]({{< relref "/reference/config-schema.md" >}})        | Full YAML/JSON schema for `FileConfig`, `ClusterConfig`, `DefaultsConfig`, `FederatedClusterConfig`, and `oscar-im status --json`.               |
| [API & Protocols]({{< relref "/reference/api-protocols.md" >}})                      | HTTP endpoints, gRPC `ext_proc` TLS+ALPN 6-phase contract, headers & `envoy.lb` metadata, `503`/cancel behavior, and OSCAR v4 REST endpoints.    |
| [Kubernetes Resources]({{< relref "/reference/kubernetes-resources.md" >}})          | Helm charts/versions/values, every managed Kubernetes resource, exact least-privilege RBAC rules, Secrets + SHA-256 annotations, PDB, and Lease. |
| [Production Scripts & Examples]({{< relref "/reference/scripts-and-examples.md" >}}) | Catalog of production scripts in `scripts/production/` and example manifests in `examples/`.                                                     |
