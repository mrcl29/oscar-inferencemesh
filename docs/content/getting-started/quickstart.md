---
title: "Quick Start"
description: "Initialize Envoy AI Gateway and EPP, attach a model, send an OpenAI-compatible inference request, and verify health."
weight: 30
---

Deploy OSCAR InferenceMesh onto an existing Kubernetes `>= v1.31` cluster with OSCAR `v4.4+` and KServe installed, then route your first request in five steps.

## 1. Initialize the Mesh

`oscar-im init` installs Envoy Gateway (`v1.9.3`) and Envoy AI Gateway (`v1.2.0`), then deploys the hardened EPP pod, Service, RBAC, and Secret manifests natively via Go `DefaultKubeDeployer.DeployEPP`.

```bash
# Local development (builds deploy/Dockerfile.epp; auto-loads into Kind when context is kind-<cluster>)
oscar-im init

# Remote / production cluster (skip local Docker build, use a pinned registry image)
oscar-im init --no-build --epp-image <registry>/oscar-inferencemesh-epp:v0.1.0

# High availability (2 EPP replicas + PodDisruptionBudget + Lease leader election)
oscar-im init --replicas 2 --no-build --epp-image <registry>/oscar-inferencemesh-epp:v0.1.0
```

{{< callout type="tip" title="Dynamic Gateway Ports" >}}
`--gateway-node-port` defaults to `0`, letting Kubernetes auto-assign an available port. `oscar-im` resolves the live `LoadBalancer`, `NodePort` (including Kind host mappings), or `ClusterIP` endpoint automatically. Pass `--gateway-service-type NodePort --gateway-node-port 30880` only if your firewall requires a fixed port.
{{< /callout >}}

## 2. Connect a Model

Attach a deployed OSCAR/KServe model to the shared EPP pod. This creates an `InferencePool` and an `AIGatewayRoute` matched by the `x-ai-eg-model` header:

```bash
oscar-im model add qwen2-5-05b-instruct
```

List connected models and check for any unconnected OSCAR/KServe services:

```bash
oscar-im model list
```

## 3. Check Mesh Health

Inspect Kubernetes connectivity, OSCAR bounds, worker readiness, Gateway endpoint, attached routes, and the EPP `/verify` snapshot:

```bash
oscar-im status

# Machine-readable JSON output for CI or dashboards
oscar-im status --json
```

## 4. Send a Test Inference Request

Use the repository helper script, which resolves the live Gateway endpoint printed by `oscar-im`:

```bash
./examples/requests/curl-inference.sh "Explain hexagonal architecture in two sentences."
```

Or invoke the OpenAI-compatible endpoint directly with `curl -i` to inspect the `x-oscar-epp-*` telemetry headers returned by EPP:

```bash
GATEWAY_URL="http://<gateway-host>:<gateway-port>"
curl -i "${GATEWAY_URL}/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "qwen2-5-05b-instruct",
    "messages": [{"role": "user", "content": "Say hello in one sentence."}],
    "max_tokens": 32
  }'
```

Expected response headers include `x-oscar-epp-mode`, `x-oscar-epp-selected-endpoint`, and `x-oscar-epp-reason`. Note that `x-gateway-destination-endpoint` is **never** echoed back in response headers.

## 5. Restart or Clean Up

```bash
# Recreate EPP while keeping Envoy Gateway and Envoy AI Gateway installed
oscar-im restart --keep-gateway

# Remove extension policy, EPP resources, model routes, and Gateway Helm releases
oscar-im remove
```

{{< callout type="note" title="Repo Checkout Delegation" >}}
When executed inside a repository checkout, `oscar-im init` delegates Gateway controller installation to `scripts/production/deploy-gateway.sh` (otherwise falling back to Go `DeployGateway`), and `oscar-im remove` delegates teardown to `deploy-extension-policy.sh --delete`, `deploy-epp.sh --delete`, and `deploy-gateway.sh --uninstall`.
{{< /callout >}}

## Verification Checklist

- [ ] `oscar-im status` reports connected Kubernetes, OSCAR, Gateway, and healthy EPP `/readyz`.
- [ ] `oscar-im model list` shows your model attached via `InferencePool` + `AIGatewayRoute`.
- [ ] Inference response returns HTTP `200` with `x-oscar-epp-*` diagnostic headers.

## Next Steps

- Setting up a sandbox? See **[Local Development]({{< relref "/getting-started/local-development.md" >}})**.
- Tuning routing weights or cooldowns? See **[Configuration Guide]({{< relref "/guides/configuration-guide.md" >}})**.
- Inspecting every CLI flag? See **[oscar-im CLI Reference]({{< relref "/reference/cli-oscar-im.md" >}})**.
