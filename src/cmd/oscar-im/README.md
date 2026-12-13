# OSCAR-IM CLI (`src/cmd/oscar-im`)

This package provides the central command-line interface tool (`oscar-im`) for orchestrating the **OSCAR InferenceMesh** runtime, gateways, and custom Endpoint Picker (EPP).

## Files

| File                                                                                 | Type      | Description                                                                                                                                                                                                         |
| :----------------------------------------------------------------------------------- | :-------- | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| [`main.go`](main.go) | Go Source | CLI entrypoint implementing `init`, `model` (`add`/`remove`/`list`), `status` (`info`/`check`), `remove`, `restart`, and `config` commands, supporting standalone embedded execution and modular script delegation. |

## Commands

### `init`

Initializes and configures the Envoy AI Gateway (Helm controllers + `Gateway` data plane on `:8080`) and always deploys the Endpoint Picker (EPP) as a Kubernetes Pod & Service (`oscar-inferencemesh-epp:9002`, bound per model via `InferencePool` `endpointPickerRef`; any legacy gateway-wide `EnvoyExtensionPolicy` is cleaned up). Automatically pulls defaults and active cluster from persistent configuration (`~/.config/oscar-im/config.yaml`).

```bash
# Standard initialization: builds EPP image with Docker (loads into Kind if detected) and deploys EPP + Gateways in Kubernetes
oscar-im init

# Deploy using a prebuilt EPP container image without running a local Docker build:
oscar-im init --no-build --epp-image ghcr.io/example/oscar-inferencemesh-epp:latest

# Idempotent execution (skips rebuilding/redeploying if already Available):
oscar-im init

# Force rebuild and redeployment if desired:
oscar-im init --force

# Retain gateway / skip gateway deployment:
oscar-im init --skip-gateway
```

### `model` (`add` / `remove` / `list`)

Manually connects or disconnects a model deployed in OSCAR/KServe (`InferencePool` and `AIGatewayRoute`) to the Envoy Gateway.

```bash
# Connect a deployed model (exposes POST /v1/chat/completions with header x-ai-eg-model)
oscar-im model add qwen2-5-05b-instruct

# List connected and unconnected OSCAR/KServe models
oscar-im model list

# Disconnect a model route and backend resources
oscar-im model remove qwen2-5-05b-instruct
```

### `status` (aliases: `info`, `check`)

Inspects the deployed mesh stack across Kubernetes, OSCAR control plane, KServe `LLMInferenceService`, worker pods & EPP endpoint discovery, Envoy Gateway / `AIGatewayRoute` / `EnvoyExtensionPolicy`, and EPP `/verify`, flagging missing components or failing links.

```bash
# Human-readable diagnostic report
oscar-im status

# Aliases and JSON output
oscar-im info
oscar-im check --json
```

### `remove`

Stops and removes deployed mesh components (EPP Deployment/Service/RBAC, any legacy `EnvoyExtensionPolicy`, and Envoy Gateway / Envoy AI Gateway releases).

```bash
# Remove everything (EPP, EnvoyExtensionPolicy, and Envoy AI Gateway Helm releases)
oscar-im remove

# Keep Envoy Gateway intact, only removing EPP and EnvoyExtensionPolicy
oscar-im remove --keep-gateway
```

### `restart`

Performs a full restart of the mesh infrastructure by running `remove` followed immediately by `init`.

```bash
# Full restart (re-deploys everything from scratch)
oscar-im restart

# Fast restart (preserves Envoy Gateway, only bouncing EPP and EnvoyExtensionPolicy)
oscar-im restart --keep-gateway
```

### `config`

Manages persistent OSCAR clusters, authentication profiles, and runtime defaults stored at `~/.config/oscar-im/config.yaml`.

```bash
# 1. Launch interactive console menu (view/edit clusters, defaults, or import from ~/.oscar-cli)
go -C src run ./cmd/oscar-im config

# 2. View current configuration
go -C src run ./cmd/oscar-im config view

# 3. Switch active cluster
go -C src run ./cmd/oscar-im config use my-production-cluster

# 4. Import clusters from oscar-cli
go -C src run ./cmd/oscar-im config import

# 5. Set default property
go -C src run ./cmd/oscar-im config set model qwen2-5-05b-instruct
```
