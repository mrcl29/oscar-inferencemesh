# OSCAR InferenceMesh

**OSCAR InferenceMesh** is an intelligent, low-latency AI Gateway and Endpoint Picker (EPP) architecture designed to integrate **OSCAR** serverless AI computing with **Envoy Gateway** and **Envoy AI Gateway**.

## Architecture Overview

```mermaid
flowchart TD
    Client["Client / Application"] -->|"HTTP /v1/chat/completions"| Envoy["Envoy AI Gateway (:8080)"]
    Envoy <-->|"gRPC ext_proc (:9002)"| EPP["Endpoint Picker (EPP)"]
    EPP -.->|"Scrape /metrics"| Replicas["vLLM Model Replicas (:8000)"]
    EPP -.->|"Reconcile Lifecycle"| OSCAR["OSCAR Control Plane"]
    Envoy -->|"Dynamic Routing"| Replicas
```

- **Envoy AI Gateway**: Ingress proxy handling model routing, API schema validation, token tracking, and rate limiting.
- **`InferencePool` + `AIGatewayRoute` (`ext_proc`)**: Attaches the EPP service via `InferencePool.spec.endpointPickerRef` (with `EnvoyExtensionPolicy` kept only as a legacy non-`InferencePool` fallback) so Envoy intercepts requests/responses over TLS gRPC `ext_proc` and routes dynamically to the selected worker pod.
- **EPP (Endpoint Picker)**: Microservice deployed as an in-cluster Kubernetes Pod (`oscar-inferencemesh-epp:9002`) so Envoy `ext_proc` and vLLM Pod IP `/metrics` scraping operate natively inside the cluster network.
- **OSCAR**: Serverless computing control plane managing asynchronous workloads, warm pool provisioning, and autoscaling.

## Repository Layout

| Directory                                    | Purpose                                                                                                                     |
| :------------------------------------------- | :-------------------------------------------------------------------------------------------------------------------------- |
| [`deploy/`](deploy)                          | Container build definitions (`Dockerfile.epp`) and packaging artifacts.                                                     |
| [`scripts/`](scripts)                        | Automation scripts for production deployment (`scripts/production`) and local development (`scripts/development`).          |
| [`src/`](src)                                | Go source code implementing `oscar-im` CLI, EPP gRPC daemon, Clean Architecture domain models, and infrastructure adapters. |
| [`examples/`](examples)                      | Sample scripts and curl requests to test inference.                                                                         |
| [`TESTING.md`](TESTING.md)                   | Final-state user test plan and E2E suite map covering all roadmap features (`E2E-01`–`E2E-09` + live cluster).              |
| [`TODO.md`](TODO.md)                         | Master roadmap centralizing remaining development, verification, benchmarking, and thesis tasks.                            |

## Dependencies & Minimum Versions

Run `./scripts/production/install-dependencies.sh --check-only` to inspect which host tools and versions are installed locally.

### Host & Build Dependencies

| Dependency | Minimum Version | Requirement | Purpose |
| :--- | :--- | :--- | :--- |
| `kubectl` | `>= v1.31` (installer default `v1.31.2`) | Required | Kubernetes cluster management |
| `helm` | `>= v3.8` (v3 and v4 supported) | Required | OCI chart deployment for Envoy Gateway & Envoy AI Gateway (`--force-conflicts` is automatically enabled on Helm v4+) |
| `envsubst` (`gettext`) | Any modern release | Required | Manifest templating in deployment scripts |
| `curl` & `ca-certificates` | Any modern release | Required | Downloads, HTTPS/OCI verification, and inference checks |
| `bash` | `>= 4.0` | Required | Automation scripts in [`scripts/`](scripts) |
| `Go` | `>= 1.26.0` (per [`src/go.mod`](src/go.mod)) | Build from source | Compiling the `oscar-im` CLI and `epp` |
| `Docker` | `>= 20.10` (BuildKit) | Optional | Local EPP image builds (skip with `--no-build --epp-image <image>`) |
| `kind` | `>= v0.27.0` (installer default `v0.27.0`) | Optional | Local Kubernetes cluster for development |

### Cluster Platform Components

| Component | Version | Notes |
| :--- | :--- | :--- |
| `Kubernetes` | `>= v1.31` | Target cluster running OSCAR |
| `OSCAR` | Any compatible control plane | Reachable endpoint for serverless model lifecycle |
| `Envoy Gateway` | `v1.9.3` | Auto-provisioned by `oscar-im init` |
| `Envoy AI Gateway` | `v1.2.0` | Auto-provisioned by `oscar-im init` |

## Quick Start

### 1. Install Host Dependencies

```bash
./scripts/production/install-dependencies.sh
```

### 2. Build the CLI Binary

Compile the standalone `oscar-im` binary from source:

```bash
go build -C src -o bin/oscar-im ./cmd/oscar-im
# Or navigate to src and build directly:
# cd src && go build -o bin/oscar-im ./cmd/oscar-im
```

### 3. Initialize the Mesh

`oscar-im init` provisions Envoy Gateway and Envoy AI Gateway via Helm in Kubernetes and always deploys the EPP as a hardened, non-root, read-only Kubernetes Pod & Service (`oscar-inferencemesh-epp`) with `/livez` and `/readyz` probes and automatic drift/Secret checksum reconciliation:

```bash
# Standard initialization (builds the EPP image locally with Docker; loads into Kind only when kubectl current-context is kind-<cluster>)
./src/bin/oscar-im init

# Production initialization without local Docker (use a pinned versioned registry image)
./src/bin/oscar-im init --no-build --epp-image <registry>/oscar-inferencemesh-epp:v0.2.0

# High-availability deployment (2 replicas + conditional PodDisruptionBudget + Lease leader election)
./src/bin/oscar-im init --replicas 2 --no-build --epp-image <registry>/oscar-inferencemesh-epp:v0.2.0
```

### 4. Verify Inference

```bash
# Simple smoke request
./examples/requests/curl-inference.sh "¿Qué es la arquitectura hexagonal?"

# Phase 2.2 (FG-02) end-to-end routing, spoof override, flip, outage/recovery, and 0-worker 503 suite
./scripts/development/verify-fg02-e2e.sh
```

### 5. Restart or Tear Down

```bash
# Restart the mesh (remove followed by init)
./src/bin/oscar-im restart --keep-gateway

# Remove all deployed components
./src/bin/oscar-im remove
```
