---
title: "Local Development"
description: "Run a complete local OSCAR InferenceMesh cluster with Kind, OSCAR, two-pod vLLM or mock workers, and automated test suites."
weight: 40
---

You can develop and verify every routing, anti-spoofing, autoscaling, and cold-start behavior locally on Linux using **Kind** and the repository's development scripts — no external GPU cluster required.

## Bootstrap a Local Kind + OSCAR Environment

The development scripts under `scripts/development/` set up a local cluster step by step:

```bash
# 1. Install local prerequisites (Docker, Kind, kubectl, Helm, etc.)
./scripts/development/install-oscar-prereqs.sh

# 2. Initialize the local Kind cluster + OSCAR control plane
./scripts/development/init-oscar-local-development.sh

# 3. Install oscar-im into ~/.local/bin
./scripts/development/install-oscar-im.sh
```

If you only need to deploy or configure OSCAR on an existing Kind cluster:

```bash
./scripts/development/deploy-oscar-local.sh
./scripts/development/setup-oscar-cli.sh
```

## Deploy Test Workers

For multi-replica routing and failover testing, deploy two worker pods (real Qwen or mock vLLM):

```bash
# Two-pod Qwen deployment for real or mocked load-balancing verification
./scripts/development/deploy-qwen-two-pods.sh
```

When developing without a GPU, `scripts/development/utils/mock_vllm_worker.py` implements an OpenAI-compatible HTTP server with controllable Prometheus gauges (`vllm:gpu_cache_usage_perc`, `vllm:cpu_cache_usage_perc`, `vllm:kv_cache_usage_perc`, `vllm:num_requests_waiting`, `vllm:num_requests_running`) so you can deterministically trigger KV-cache pressure, queue depth flips, and stale-metric fallback.

## Initialize & Run the Live Verification Script

```bash
# Build deploy/Dockerfile.epp, load into Kind, install Gateway + EPP
oscar-im init

# Attach the model
oscar-im model add qwen2-5-05b-instruct

# Exercise routing, anti-spoofing, saturation flip, outage/recovery, and 0-worker 503
./scripts/development/verify-fg02-e2e.sh
```

{{< callout type="tip" title="Kind Endpoint Normalization" >}}
Inside the cluster, `oscar-im` and `epp` automatically map loopback OSCAR URLs (`localhost`, `127.0.0.1`, `localhost.direct`) to `http://oscar.oscar.svc.cluster.local:8080` via `NormalizeInClusterOscarEndpoint`. You do not need to rewrite your local `config.yaml` before deploying to Kind.
{{< /callout >}}

## Run Automated Tests Before Opening a PR

All unit and offline E2E tests run without a Kubernetes cluster:

```bash
# Go unit tests with race detector (excludes //go:build e2e)
go test -C src -race ./...

# Offline E2E suites (CLI subprocess + loopback TLS gRPC/HTTP/SSE)
go test -C src -tags=e2e -v ./e2e/...

# Live-cluster E2E suite (requires active Kind/Kubernetes + Envoy AI Gateway + OSCAR)
E2E_LIVE_CLUSTER=1 go test -C src -tags=e2e -v ./e2e/... -run TestE2E_LiveClusterSuite

# Python benchmark & dev utility tests (stdlib only)
PYTHONPATH=benchmarks python3 -m unittest discover -s benchmarks -p 'test_*.py' -v
PYTHONPATH=scripts/development/utils python3 -m unittest discover -s scripts/development/utils -p 'test_*.py' -v

# Shell script unit tests
bash scripts/development/install-oscar-im.test.sh
bash scripts/development/install-oscar-prereqs.test.sh
```

## Development Loop Tips

- Use `oscar-im restart --keep-gateway` after Go changes to rebuild and reload only EPP without reinstalling the Envoy Gateway Helm charts.
- Run `epp --self-check` locally to print a one-shot JSON reconciliation, verification report, and simulated routing decision without binding a persistent server.
- Check **[Benchmarking & Testing]({{< relref "/guides/benchmarking-and-testing.md" >}})** for running controlled SSE TTFT/TPOT benchmark matrices with `benchmarks/run_matrix.py`.
- Check **[Scripts & Examples Reference]({{< relref "/reference/scripts-and-examples.md" >}})** for the full catalog of helper scripts under `scripts/`.
