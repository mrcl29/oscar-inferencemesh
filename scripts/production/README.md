# Production & Deployment Automation (`scripts/production`)

This directory contains modular automation scripts for deploying, configuring, and managing the **Envoy AI Gateway**, the **Endpoint Picker (EPP)**, and **EnvoyExtensionPolicy (gRPC `ext_proc`)** across development and production environments.

## Scripts & Modules

| Script                                                                                                                       | Purpose                                                                                                                                                                                                                                            |
| :--------------------------------------------------------------------------------------------------------------------------- | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`install-dependencies.sh`](install-dependencies.sh)       | Installs all host runtime dependencies (`kubectl`, `helm`, `envsubst`, `curl`, `ca-certificates`, and optionally `docker`/`kind`) across apt, pacman, dnf, and zypper. Supports `--check-only` diagnostic mode.                                    |
| [`deploy-gateway.sh`](deploy-gateway.sh)                   | Idempotently provisions Envoy Gateway (`v1.9.3`) and Envoy AI Gateway (`v1.2.0`) via Helm charts with `enableBackend=true` and `enableEnvoyPatchPolicy=true`. Supports `--uninstall` / `--clean`.                                                  |
| [`deploy-extension-policy.sh`](deploy-extension-policy.sh) | Configures the `EnvoyExtensionPolicy` (`extProc` filter) linking `envoy-ai-gateway` to the EPP gRPC service on port `9002`. Supports `--force` and `--delete` / `--clean`.                                                                         |
| [`deploy-epp.sh`](deploy-epp.sh)                           | Multi-stage Docker build of `oscar-inferencemesh-epp:latest`, local Kind loading (if applicable), optional auto-detection/sync of OSCAR credentials into `Secret/oscar-inferencemesh-epp-oscar-auth` (via stdin, never CLI flags), in-cluster OSCAR endpoint normalization (`http://oscar.oscar.svc.cluster.local:8080`), and declarative Kubernetes rollout (`Deployment`, `Service`, RBAC) in `oscar-svc`. Invoked automatically by `oscar-im init`; supports `--force`, `--no-build` (paired with `EPP_IMAGE`), and `--delete` / `--clean`. |

## Architecture & Flow

```mermaid
flowchart LR
    Client["Client Request"] --> Gateway["Envoy AI Gateway (:8080)"]
    Gateway <-->|"extProc gRPC (:9002)"| EPP["EPP Service (oscar-inferencemesh-epp)"]
    Gateway -->|"Route upstream"| Workers["vLLM Replicas (:8000)"]
    EPP -.->|"Scrape /metrics"| Workers
    EPP -.->|"Reconcile Lifecycle"| OSCAR["OSCAR Control Plane"]
```

## Usage Examples

### 1. Provision Platform Gateways

```bash
./scripts/production/deploy-gateway.sh
```

### 2. Build & Deploy EPP Container in Kubernetes

```bash
export NAMESPACE="oscar-svc"
export MODEL_NAME="qwen2-5-05b-instruct"
# Optional composite_score routing weights (defaults shown)
export EPP_WEIGHT_KV="1"
export EPP_WEIGHT_WAITING="0.5"
export EPP_WEIGHT_RUNNING="0.1"
./scripts/production/deploy-epp.sh
```

### 3. Attach EnvoyExtensionPolicy (gRPC)

```bash
./scripts/production/deploy-extension-policy.sh
```

### 4. Teardown / Clean All

```bash
./scripts/production/deploy-extension-policy.sh --clean
./scripts/production/deploy-epp.sh --clean
./scripts/production/deploy-gateway.sh --clean
```
