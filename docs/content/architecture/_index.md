---
title: "Architecture"
description: "How OSCAR InferenceMesh works: 6-phase ext_proc lifecycle, routing and telemetry engine, elastic autoscaling, and multi-cluster federation."
weight: 30
---

This section explains how `epp` operates at runtime, from wire-level Envoy `ext_proc` frames and Prometheus metric validation to elastic autoscaling, distributed lease election, and multi-cluster federation.

## Architecture Map

1. **[Request Lifecycle]({{< relref "/architecture/request-lifecycle.md" >}})** — All 6 bidirectional gRPC `ext_proc` phases, header mutations, `envoy.lb` metadata, and error paths.
2. **[Routing & Telemetry]({{< relref "/architecture/routing-and-telemetry.md" >}})** — Scoring formulas, tie-breaking, freshness windows, vLLM v0/v1 scraping, and 3-tier singleflight caching.
3. **[Autoscaling & Lifecycle]({{< relref "/architecture/autoscaling-and-lifecycle.md" >}})** — `ActiveAutoscalerPolicy`, three-timer `ScaleDownCooldown`, cold-start coalescing, reconciliation loop, and HA leader election.
4. **[Multi-Cluster Federation]({{< relref "/architecture/multi-cluster-federation.md" >}})** — Collision-safe keys, isolated discovery, partial-failure semantics, and `routable_address` handling.
