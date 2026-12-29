# OSCAR-IM CLI (`src/cmd/oscar-im`)

This package provides the central command-line interface tool (`oscar-im`) for orchestrating the **OSCAR InferenceMesh** runtime, gateways, and custom Endpoint Picker (EPP).

## Files

| File                 | Type      | Description                                                                                                                                                                                                         |
| :------------------- | :-------- | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| [`main.go`](main.go) | Go Source | CLI entrypoint implementing `init`, `model` (`add`/`remove`/`list`), `status` (`info`/`check`), `remove`, `restart`, and `config` commands, supporting standalone embedded execution and modular script delegation. |

## Commands

### `init`

Initializes and configures the Envoy AI Gateway (Helm controllers + `Gateway` data plane on `:8080`) and always deploys the Endpoint Picker (EPP) as a hardened, non-root, read-only, model-agnostic Kubernetes Pod & Service (`oscar-inferencemesh-epp:<grpc-port>`, bound per model via `InferencePool` `endpointPickerRef`; any legacy gateway-wide `EnvoyExtensionPolicy` is cleaned up). The EPP dynamically discovers and independently autoscales all models attached to Envoy Gateway (`AIGatewayRoute` / `InferencePool`) without requiring a static `EPP_MODEL_NAME`. Automatically pulls defaults, active cluster, and federated cluster entries from persistent configuration (`~/.config/oscar-im/config.yaml`).

`oscar-im init` always converges the rendered Kubernetes manifests (`kubectl apply -f -`) — including Envoy Gateway `Service` type/nodePort changes — and embeds SHA-256 Secret checksum annotations (`oscar-inferencemesh.io/auth-secret-sha256`, `oscar-inferencemesh.io/federation-secret-sha256`) so config, port, image, or credential updates roll out automatically without `--force`. At completion, it dynamically resolves and prints the live Gateway endpoint and inference URL (checking Kind Docker `extraPortMappings`, Gateway/node addresses, LoadBalancer ingress, or in-cluster DNS, plus a `kubectl port-forward` hint when direct access is unavailable). Use `--force` when you want an explicit `kubectl rollout restart`. When `defaults.federated_clusters` is configured (with `kube_api_server`, `kube_ca_file`, and token for each remote cluster), `oscar-im init` bundles them into `Secret/oscar-inferencemesh-epp-federation` and mounts it read-only at `/etc/oscar-im/federation` (`defaultMode: 0440`).

```bash
# Standard initialization: builds EPP image with Docker (loads into Kind only when kubectl current-context is kind-<cluster>)
oscar-im init

# Production initialization without local Docker (use a pinned versioned registry tag):
oscar-im init --no-build --epp-image ghcr.io/example/oscar-inferencemesh-epp:v0.2.0

# High-availability deployment (2 replicas + conditional PodDisruptionBudget + K8s Lease leader election):
oscar-im init --replicas 2 --no-build --epp-image ghcr.io/example/oscar-inferencemesh-epp:v0.2.0

# Custom EPP ports (persisted to config.yaml and reused by model add / status):
oscar-im init --http-port 9191 --grpc-port 9102

# Production initialization with a LoadBalancer Gateway service (no fixed NodePort):
oscar-im init --gateway-service-type LoadBalancer --no-build --epp-image ghcr.io/example/oscar-inferencemesh-epp:v0.2.0

# Optional fixed NodePort (e.g., for local Kind clusters configured with extraPortMappings 30880->8080; default 0 lets Kubernetes auto-assign):
oscar-im init --gateway-service-type NodePort --gateway-node-port 30880

# Force rebuild and explicit rollout restart:
oscar-im init --force

# Retain gateway / skip gateway deployment:
oscar-im init --skip-gateway
```

### `model` (`add` / `remove` / `list`)

Manually connects or disconnects a model deployed in OSCAR/KServe (`InferencePool` and `AIGatewayRoute`) to the Envoy Gateway.

```bash
# Connect a deployed model (uses configured grpc_port / --grpc-port for InferencePool endpointPickerRef)
oscar-im model add qwen2-5-05b-instruct

# Override the EPP gRPC port if needed
oscar-im model add qwen2-5-05b-instruct --grpc-port 9102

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
