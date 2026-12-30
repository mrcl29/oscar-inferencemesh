---
title: "Architecture"
description: "Deep dive into OSCAR InferenceMesh's hexagonal Go layers, 6-phase ext_proc lifecycle, routing engine, elastic autoscaling, and multi-cluster federation."
weight: 30
---

This section explains how `epp` and `oscar-im` work internally, from pure domain ports and adapters down to wire-level Envoy `ext_proc` frames, Prometheus parsing guarantees, and distributed lease election.

## Architecture Map

1. **[Hexagonal Architecture]({{< relref "/architecture/hexagonal-architecture.md" >}})** — Zero-dependency domain core, ports, application orchestrators, and infrastructure adapters.
2. **[Request Lifecycle]({{< relref "/architecture/request-lifecycle.md" >}})** — All 6 bidirectional gRPC `ext_proc` phases, header mutations, `envoy.lb` metadata, and error paths.
3. **[Routing & Telemetry]({{< relref "/architecture/routing-and-telemetry.md" >}})** — Scoring formulas, tie-breaking, freshness windows, vLLM v0/v1 scraping, and 3-tier singleflight caching.
4. **[Autoscaling & Lifecycle]({{< relref "/architecture/autoscaling-and-lifecycle.md" >}})** — `ActiveAutoscalerPolicy`, three-timer `ScaleDownCooldown`, cold-start coalescing, reconciliation loop, and HA leader election.
5. **[Multi-Cluster Federation]({{< relref "/architecture/multi-cluster-federation.md" >}})** — Collision-safe keys, isolated discovery, partial-failure semantics, and `routable_address` handling.
