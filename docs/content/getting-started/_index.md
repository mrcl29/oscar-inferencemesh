---
title: "Getting Started"
description: "Understand OSCAR InferenceMesh, install host tools, deploy your first mesh, and run a local Kind cluster."
weight: 10
---

Start here to go from zero to a running, telemetry-aware inference mesh backed by OSCAR, KServe, Envoy Gateway, and Envoy AI Gateway.

## Recommended Reading Order

1. **[Overview]({{< relref "/getting-started/overview.md" >}})** — What problem OSCAR InferenceMesh solves and how its two binaries (`oscar-im` and `epp`) fit together.
2. **[Installation]({{< relref "/getting-started/installation.md" >}})** — Host tools, minimum versions, Go build steps, and cluster prerequisites.
3. **[Quick Start]({{< relref "/getting-started/quickstart.md" >}})** — Provision the Gateway and EPP, attach a model, send a request, and verify health.
4. **[Local Development]({{< relref "/getting-started/local-development.md" >}})** — Spin up a reproducible Kind + OSCAR + mock/real vLLM loop locally.
