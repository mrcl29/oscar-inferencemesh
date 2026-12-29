# EPP Binary Entrypoint (`src/cmd/epp`)

This directory contains the `main` package and composition root for the OSCAR InferenceMesh Endpoint Picker (`epp`) binary.

## Files

| File                 | Type      | Description                                                                                                                                                                                                                        |
| :------------------- | :-------- | :--------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`main.go`](main.go) | Go Source | Wires the Hexagonal ports and adapters (`k8s` discovery, `KServeWorkloadScaler`, `metrics`, read-only `oscar` policy bounds, `application`, `extproc`) and supports `--self-check` one-shot verification or HTTP server execution. |

## Usage

> [!NOTE]
> Production and mesh deployments via `oscar-im init` always run the EPP as an in-cluster Kubernetes Pod (`oscar-inferencemesh-epp:9002`) so Envoy `ext_proc` and vLLM Pod IP `/metrics` scraping work inside the cluster network. Running `go -C src run ./cmd/epp` directly on the host is intended for local development and `--self-check` diagnostics.

```bash
# Run one-shot verification from the repository root
go -C src run ./cmd/epp --self-check

# Start the HTTP verification server on port 9091
go -C src run ./cmd/epp --port 9091
```
