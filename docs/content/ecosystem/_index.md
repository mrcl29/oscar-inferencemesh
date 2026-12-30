---
title: "Ecosystem"
description: "How OSCAR InferenceMesh integrates with OSCAR, KServe, Envoy Gateway, Envoy AI Gateway, and vLLM, plus deployment topologies and security."
weight: 20
---

OSCAR InferenceMesh composes established open-source Kubernetes AI components into one cohesive control and data plane without forking upstream projects.

## Topics

1. **[Integrations]({{< relref "/ecosystem/integrations.md" >}})** — Contracts with OSCAR v4.4+, KServe `LLMInferenceService`, Envoy Gateway `v1.9.3`, Envoy AI Gateway `v1.2.0`, and vLLM.
2. **[Deployment Topologies]({{< relref "/ecosystem/deployment-topologies.md" >}})** — Single-node Kind, single-cluster production, high-availability (`--replicas 2`), and multi-cluster federation.
3. **[Security Model]({{< relref "/ecosystem/security-model.md" >}})** — Hardened non-root pod posture, TLS verification, secret checksum rollouts, redaction guarantees, and anti-spoofing.
