# Development Scripts (`scripts/development`)

This directory contains automation scripts for provisioning local development clusters, deploying the OSCAR serverless platform, configuring CLI tools, and orchestrating end-to-end inference workflows.

## Files & Modules

| Script                                                                                                                                                                                                                      | Purpose                                                                                                                                                                                                                                                                                                                                                                       |
| :-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | :---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`run-prototype-v1.sh`](run-prototype-v1.sh)                                                                                                              | Central dynamic orchestrator. Deploys Envoy Gateway, delegates OSCAR model + `LLMInferenceService` deployment to `deploy-qwen-two-pods.sh` (`REPLICAS=1`), configures `AIGatewayRoute`, issues an inference test request via curl, checks EPP decision logs, and supports `--clean` / `--clean-all`.                                                                          |
| [`deploy-qwen-two-pods.sh`](deploy-qwen-two-pods.sh)                                                                                                     | Standalone model/KServe deployer extracted from `run-prototype-v1.sh` (skips Gateway/Route so `oscar-im` manages them). Registers `qwen2-5-05b-instruct` in local OSCAR and rolls out 1 worker pod cleanly by default (`4` CPU / `5.5Gi` memory limit to speed up startup and prevent `OOMKilled` without duplicate ReplicaSet warmups). Supports `--replicas` and `--clean`. |
| [`init-oscar-local-development.sh`](init-oscar-local-development.sh)                                                                                     | Master local bootstrap script. Sequentially invokes `install-oscar-prereqs.sh`, `deploy-oscar-local.sh`, and `setup-oscar-cli.sh` to bring up a fully working local OSCAR development cluster from scratch.                                                                                                                                                                   |
| [`deploy-oscar-local.sh`](deploy-oscar-local.sh)                                                                                                         | Clones OSCAR repository, patches `kind-deploy.sh` via `utils/patch_kind_deploy.py`, spins up a lean Kind cluster with Traefik and KServe (without Knative, `local-registry`, or preinstalled Envoy AI Gateway), and verifies readiness so `oscar-im init` provisions the InferenceMesh layer.                                                                                   |
| [`deploy-envoy-ai-gateway.sh`](deploy-envoy-ai-gateway.sh)                                                                                               | Installs and manages the platform controllers and CRDs for Envoy Gateway and Envoy AI Gateway via Helm charts with Server-Side Apply conflict resolution. Also supports `--uninstall` / `--clean`.                                                                                                                                                                            |
| [`install-oscar-prereqs.sh`](install-oscar-prereqs.sh)                                                                                                   | Detects system architecture and package managers (pacman, apt, dnf) to install prerequisite dependencies: Docker, kubectl (`v1.33.1`), Kind (`v0.27.0`), Helm 3, and `/etc/hosts` resolution for `localhost.direct`. Requires sudo.                                                                                                                                           |
| [`setup-oscar-cli.sh`](setup-oscar-cli.sh)                                                                                                               | Downloads the latest `oscar-cli` binary, extracts cluster credentials dynamically from Kubernetes secrets/deployments, and registers the `local` OSCAR cluster.                                                                                                                                                                                                               |
| [`install-oscar-im.sh`](./install-oscar-im.sh) | Builds the current Go CLI and installs `oscar-im` to `~/.local/bin`, adding that directory to the selected shell startup file once. |
| [`verify-fg02-e2e.sh`](verify-fg02-e2e.sh) | Runs the Phase 2.2 (`FG-02`) in-cluster E2E routing suite using a temporary 2-pod mock pool (`utils/mock_vllm_worker.py`): telemetry steering, spoofed header override, load flip, EPP outage/recovery (`--fail-open-mode observe|strict`), `503` on 0 workers, and live `qwen2-5-05b-instruct` correlation (`--skip-live-model` to omit). |
| [`utils/`](utils/) | Shared utility modules for logging, FDL YAML manifest parsing, Kind deployment patching, and the FG-02 mock vLLM worker. |

## Workflow Examples

### Install the `oscar-im` CLI from the Current Checkout

```bash
./scripts/development/install-oscar-im.sh
# Source the printed profile, or open a new shell, then:
oscar-im --help
```

### 1. Initialize Complete Local Environment from Scratch

```bash
./scripts/development/init-oscar-local-development.sh
```

### 2. Deploy and Test the Inference Mesh Prototype

```bash
# Uses default qwen.yml model and decoupled manifests
./scripts/development/run-prototype-v1.sh

# Or supply a custom model definition
./scripts/development/run-prototype-v1.sh path/to/custom-model.yml
```

### 3. Verify Phase 2.2 (`FG-02`) End-to-End Routing

```bash
# Full suite: 2-pod mock steering/flip/spoof + EPP outage/recovery + 0-worker 503 + live qwen correlation
./scripts/development/verify-fg02-e2e.sh

# Skip the live qwen2-5-05b-instruct check or enforce strict FailOpen (HTTP 200 when EPP=0)
./scripts/development/verify-fg02-e2e.sh --skip-live-model --fail-open-mode strict
```

> **Note:** Default `--fail-open-mode observe` records the known Envoy Gateway v1.9.3 + AI Gateway v1.2.0 limitation where `InferencePool.spec.endpointPickerRef.failureMode: FailOpen` is translated as an `ORIGINAL_DST` cluster with `ext_proc` lacking `failure_mode_allow: true`, returning HTTP `500` (`ext_proc_error_gRPC_error_14`) while EPP is unavailable and recovering cleanly to HTTP `200` once EPP returns.

### 4. Clean up Deployed Model Resources (Free Host RAM)

```bash
# Deletes AI Gateway routes, KServe worker & scheduler pods, and OSCAR service
./scripts/development/run-prototype-v1.sh --clean

# Or clean all resources including the Envoy AI Gateway infrastructure
./scripts/development/run-prototype-v1.sh --clean-all
```
