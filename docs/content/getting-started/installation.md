---
title: "Installation"
description: "Prerequisites, host tools, Kubernetes platform requirements, and building oscar-im and epp from source."
weight: 20
---

Audit your host first, install any missing tools, and compile or install `oscar-im`. A single script verifies every required tool without mutating your system.

## Quick Audit

```bash
./scripts/production/install-dependencies.sh --check-only
```

To install missing host dependencies automatically:

```bash
./scripts/production/install-dependencies.sh
```

## Host & Build Dependencies

| Dependency                 | Minimum Version                            | Requirement       | Purpose                                                                                     |
| :------------------------- | :----------------------------------------- | :---------------- | :------------------------------------------------------------------------------------------ |
| `kubectl`                  | `>= v1.31` (installer default `v1.31.2`)   | Required          | Cluster inspection and manifest reconciliation                                              |
| `helm`                     | `>= v3.8` (`v3` and `v4` supported)        | Required          | OCI chart installs (`eg`, `aieg-crd`, `aieg`); `--force-conflicts` auto-enabled on Helm v4+ |
| `envsubst` (`gettext`)     | Any modern release                         | Required          | Manifest templating in shell scripts                                                        |
| `curl` & `ca-certificates` | Any modern release                         | Required          | OCI/HTTPS verification and inference smoke tests                                            |
| `bash`                     | `>= 4.0`                                   | Required          | Production and development automation scripts                                               |
| `Go`                       | `>= 1.26.0` (per `src/go.mod`)             | Build from source | Compiling `oscar-im` and `epp`                                                              |
| `Docker`                   | `>= 20.10` (BuildKit)                      | Optional          | Building `deploy/Dockerfile.epp` locally (skip with `--no-build --epp-image <image>`)       |
| `kind`                     | `>= v0.27.0` (installer default `v0.27.0`) | Optional          | Local Kubernetes development clusters                                                       |
| `Python 3`                 | Any modern `3.x`                           | Optional          | Stdlib-only SSE benchmarks (`benchmarks/`) and mock vLLM worker                             |
| `Hugo`                     | Recent release (`v0.110+`)                 | Optional          | Previewing or building the `docs/` site                                                     |

## Cluster Platform Requirements

| Component            | Version                                                                   | Provisioned By                             | Notes                                                           |
| :------------------- | :------------------------------------------------------------------------ | :----------------------------------------- | :-------------------------------------------------------------- |
| **Kubernetes**       | `>= v1.31`                                                                | Cluster operator / Kind                    | Must support `coordination.k8s.io/v1` `Lease` for HA            |
| **OSCAR**            | `v4.4+`                                                                   | Cluster operator / `deploy-oscar-local.sh` | Live read-only source of `[min_scale, max_scale]` bounds        |
| **KServe**           | `LLMInferenceService` (`serving.kserve.io/v1alpha2`, fallback `v1alpha1`) | Cluster operator                           | Patched surgically on `spec.replicas` by `KServeWorkloadScaler` |
| **Envoy Gateway**    | `v1.9.3`                                                                  | `oscar-im init` (Helm `eg`)                | Installed automatically unless `--skip-gateway` is passed       |
| **Envoy AI Gateway** | `v1.2.0`                                                                  | `oscar-im init` (Helm `aieg-crd`, `aieg`)  | Provides `AIGatewayRoute` and `InferencePool` integration       |

## Build or Install `oscar-im`

Choose either a local binary inside the repository or a user-wide install in `~/.local/bin`:

```bash
# Option A: Build into src/bin/oscar-im
go build -C src -o bin/oscar-im ./cmd/oscar-im

# Option B: Install into ~/.local/bin/oscar-im and add to PATH
./scripts/development/install-oscar-im.sh
```

Verify the installed binary:

```bash
oscar-im version
# oscar-im CLI version 0.1.0
```

## Build the `epp` Container Image (Optional)

When running `oscar-im init` without `--no-build`, the CLI builds `deploy/Dockerfile.epp` automatically and loads it into Kind **only** when the active `kubectl` context matches `kind-<cluster>`.

To build and push manually for a remote cluster:

```bash
docker build -f deploy/Dockerfile.epp -t <registry>/oscar-inferencemesh-epp:v0.1.0 .
docker push <registry>/oscar-inferencemesh-epp:v0.1.0
```

`deploy/Dockerfile.epp` uses a two-stage build:

1. **Builder (`golang:alpine`):** Compiles a static Linux binary with `CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /bin/epp ./cmd/epp`.
2. **Runner (`alpine:3.20`):** Installs `ca-certificates`, `curl`, and `tzdata`, creates non-root user `epp` (`65532:65532`), exposes ports `9002` and `9091`, and sets `ENTRYPOINT ["/usr/local/bin/epp"]`.

## Installation Checklist

- [ ] `./scripts/production/install-dependencies.sh --check-only` passes for required tools.
- [ ] `kubectl cluster-info` reaches a Kubernetes `>= v1.31` cluster.
- [ ] OSCAR `v4.4+` REST API is reachable from inside the cluster (or locally for `init` discovery).
- [ ] `oscar-im version` prints `oscar-im CLI version 0.1.0`.

## Next Step

Run through the end-to-end deployment flow in **[Quick Start]({{< relref "/getting-started/quickstart.md" >}})**.
