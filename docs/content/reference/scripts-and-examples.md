---
title: Production Scripts & Examples
description: Catalog of production automation scripts in scripts/production/ and example manifests in examples/.
weight: 60
---

Quick reference catalog of production deployment scripts and example manifests included with **OSCAR InferenceMesh**.

## Production Scripts (`scripts/production/`)

| Script                       | Flags / Key Env Vars                                                                                                                                                         | Purpose & Notes                                                                                                                                      |
| :--------------------------- | :--------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | :--------------------------------------------------------------------------------------------------------------------------------------------------- |
| `install-dependencies.sh`    | `--check-only` (`--check`), `--with-docker`, `--help`; `KUBECTL_VERSION` (`v1.31.2`)                                                                                         | Installs `curl`, `gettext`/`envsubst`, `ca-certificates`, `kubectl`, Helm, and optionally Docker.                                                    |
| `deploy-gateway.sh`          | `--uninstall` (`--clean`), `--help`; `ENVOY_GATEWAY_VERSION` (`1.9.3`), `AI_GATEWAY_VERSION` (`1.2.0`), `FORCE` (`false`), `K8S_MAX_RETRIES` (`15`), `K8S_RETRY_DELAY` (`2`) | Installs/uninstalls Envoy Gateway, `InferencePool` RBAC, AI Gateway CRDs, and AI Gateway controller via Helm (adds `--force-conflicts` on Helm v4+). |
| `deploy-epp.sh`              | `--force`, `--delete` (`--clean`), `--no-build`, `--help`; `NAMESPACE`, `EPP_IMAGE`, `EPP_HTTP_PORT`, `EPP_GRPC_PORT`, `EPP_REPLICAS`, `EPP_*`, `OSCAR_*`                    | Syncs auth Secret (+ SHA-256), computes federation Secret SHA-256, renders `epp-deployment.yaml`, and reconciles PDB.                                |
| `deploy-extension-policy.sh` | `--force`, `--delete` (`--clean`), `--help`; `NAMESPACE`, `GATEWAY_NAME`, `EPP_SERVICE_NAME`, `EPP_GRPC_PORT`, `EXTENSION_POLICY_NAME`                                       | Applies or deletes the legacy gateway-wide `EnvoyExtensionPolicy`.                                                                                   |

## Examples (`examples/`)

| Path                                                   | Type                | Description                                                                                                                                       |
| :----------------------------------------------------- | :------------------ | :------------------------------------------------------------------------------------------------------------------------------------------------ |
| `examples/inference-models/qwen.yml`                   | OSCAR FDL YAML      | `qwen2-5-05b-instruct` with KServe `llm_inference`, `min_scale: 0`, `max_scale: 2`, `cpu: "2.0"`, `memory: 5.5Gi`, `VLLM_CPU_KVCACHE_SPACE: "1"`. |
| `examples/inference-models/script.sh`                  | Shell stub          | Minimal placeholder referenced by `qwen.yml` (`script: script.sh`).                                                                               |
| `examples/inference-services/llminferenceservice.yaml` | KServe CRD template | `serving.kserve.io/v1alpha2` `LLMInferenceService` template with `kserve-config-llm-scheduler` `baseRefs`.                                        |
| `examples/gateways/envoy-ai-gateway.yaml`              | Gateway template    | `EnvoyProxy`, `GatewayClass` (`eg`), and `Gateway` listener template matching embedded manifest.                                                  |
| `examples/gateways/aigateway-route.yaml`               | Route template      | `InferencePool` + `AIGatewayRoute` template matching embedded manifest.                                                                           |
| `examples/requests/curl-inference.sh`                  | Smoke script        | Sends a single `POST /v1/chat/completions` with `x-ai-eg-model` header (`GATEWAY_URL`, `MODEL_NAME`, optional prompt arg `$1`).                   |
