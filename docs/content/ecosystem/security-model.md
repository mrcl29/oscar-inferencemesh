---
title: "Security Model"
description: "Container hardening, TLS verification, secret management, credential redaction, and anti-spoofing protections in OSCAR InferenceMesh."
weight: 30
---

OSCAR InferenceMesh enforces defense-in-depth across its container runtime, Kubernetes API clients, gRPC `ext_proc` transport, Secret lifecycle, and diagnostic JSON outputs.

## Container & Pod Hardening

`DefaultKubeDeployer.DeployEPP` (and `deploy/Dockerfile.epp`) deploys every EPP pod with locked-down Kubernetes security defaults:

| Control                     | Setting                                        | Effect                                              |
| :-------------------------- | :--------------------------------------------- | :-------------------------------------------------- |
| **User / Group**            | `65532:65532` (non-root `epp`)                 | Prevents root execution inside the container        |
| **Filesystem**              | `readOnlyRootFilesystem: true`                 | Blocks runtime binary or filesystem tampering       |
| **Capabilities**            | `drop: [ALL]`                                  | Removes all Linux kernel capabilities               |
| **Seccomp**                 | `RuntimeDefault`                               | Restricts allowed syscalls to runtime safe baseline |
| **Probes**                  | `/livez` & `/readyz` on `:9091`                | Separates liveness restarts from traffic readiness  |
| **Federation Secret Mount** | `/etc/oscar-im/federation` (`0440`, read-only) | Exposes remote cluster credentials least-privilege  |

## Transport Security (TLS)

### gRPC `ext_proc` (`:9002`)

At startup, EPP generates an **ephemeral, in-memory ECDSA P-256 self-signed certificate** (never written to disk):

- Negotiates **TLS 1.2+** with **`h2` ALPN**.
- Includes SANs for `oscar-inferencemesh-epp` service FQDNs, `localhost`, `127.0.0.1`, and `::1`.
- Regenerates automatically on every pod restart, eliminating stale static key rotation toil.

### In-Cluster Kubernetes API Clients

All in-cluster Kubernetes API clients (endpoint discovery, workload scaling, leader election, and multi-cluster discovery):

- Verify the mounted ServiceAccount CA bundle (`RootCAs`).
- Enforce **TLS 1.2+**.
- **Never** set `InsecureSkipVerify: true`.

## Secret Management & Rollout Reconciliation

| Mechanism                       | Detail                                                                                                                                                                                                                           |
| :------------------------------ | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **SHA-256 Pod Annotations**     | `DeployEPP` stamps `oscar-inferencemesh.io/auth-secret-sha256` and `oscar-inferencemesh.io/federation-secret-sha256` on the Pod template so rotating credentials automatically triggers a rolling restart.                       |
| **Stale Secret Cleanup**        | When auth or federation configuration is cleared, `DeployEPP` automatically deletes the corresponding Secret instead of leaving orphaned credentials in the cluster.                                                             |
| **Federation Credential Guard** | In-pod multi-cluster discovery rejects kubeconfig/context-only remote cluster entries; remote clusters must supply explicit API server URL, CA data/path, and token material inside `Secret/oscar-inferencemesh-epp-federation`. |
| **Local Config Permissions**    | `oscar-im` writes `config.yaml` with `0600` file permissions.                                                                                                                                                                    |

## Credential Redaction & Auth Precedence

- OSCAR authentication fields and `KubeToken` are tagged **`json:"-"`**, guaranteeing that `GET /verify` and `epp --self-check` JSON outputs **never leak tokens or passwords**.
- When both credentials are present, **Bearer token takes precedence over Basic Auth**.

## Request Anti-Spoofing

Untrusted clients could attempt to bypass routing or reach internal pod IPs directly by sending a forged `x-gateway-destination-endpoint` header.

`GrpcExtProcServer` closes that vector completely:

1. On every `RequestHeaders` frame, EPP overwrites `x-gateway-destination-endpoint` using `OVERWRITE_IF_EXISTS_OR_ADD` with `RawValue` bytes when a worker is selected.
2. When no worker is selected (for example, `pass_through` mode or error paths), EPP **strips** any caller-supplied `x-gateway-destination-endpoint` header.
3. On `ResponseHeaders`, EPP **never** echoes `x-gateway-destination-endpoint` back to clients — only safe diagnostic headers prefixed with `x-oscar-epp-` are emitted.

{{< callout type="caution" title="Never Expose Port 9091 Publicly" >}}
Port `9091` serves operational endpoints (`/healthz`, `/livez`, `/readyz`, `/verify`, `/v1/ext_proc/simulate`). Keep it cluster-internal (do not expose it through your external Gateway or Ingress).
{{< /callout >}}

## Next Step

Follow how every inference request flows through Envoy AI Gateway and EPP in **[Request Lifecycle]({{< relref "/architecture/request-lifecycle.md" >}})**.
