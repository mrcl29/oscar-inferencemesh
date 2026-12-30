---
title: Benchmarking and Testing
description: Reproducible SSE streaming TTFT/TPOT/E2E benchmarking with streaming_ttft.py and run_matrix.py, Chapter 4 comparison matrix, and full Go/Python/Bash automated test suite guide.
weight: 40
---

Use `benchmarks/` for reproducible OpenAI-compatible SSE streaming measurements (Python 3 standard library only) and run the Go, Python, and Bash suites below to verify changes offline or against a live cluster.

## Streaming TTFT Benchmark Workflow

### Single-Endpoint Run (`benchmarks/streaming_ttft.py`)

```bash
python3 benchmarks/streaming_ttft.py \
  --url http://localhost:8080/v1/chat/completions \
  --model qwen2-5-05b-instruct \
  --scenario gateway_composite_score \
  --routing-mode composite_score \
  --phase warm \
  --prompt-tokens 64 \
  --max-tokens 64 \
  --concurrency 4 \
  --repetitions 20 \
  --warmup 4 \
  --seed 42 \
  --output results/composite.json \
  --csv-output results/composite.csv
```

### Multi-Scenario Matrix (`benchmarks/run_matrix.py`)

```bash
python3 benchmarks/run_matrix.py \
  --model qwen2-5-05b-instruct \
  --target direct_vllm:direct=http://localhost:8000/v1/chat/completions \
  --target gateway_pass_through:pass_through=http://localhost:8080/v1/chat/completions \
  --target gateway_composite_score:composite_score=http://localhost:8080/v1/chat/completions \
  --prompt-tokens 64 \
  --max-tokens 64 \
  --concurrency 4 \
  --repetitions 20 \
  --warmup 4 \
  --seed 42 \
  --output-dir results/matrix
```

`run_matrix.py` writes `<scenario>.json`, `<scenario>.csv`, `matrix_summary.json`, and `matrix_summary.md`, failing if `prompt_sha256` differs across scenarios. When `direct_vllm` is present, it calculates `overhead_vs_direct_vllm` (`ttft_p50_delta_ms`, `ttft_p95_delta_ms`, `e2e_p50_delta_ms`, `e2e_p95_delta_ms`).

## Strict SSE Measurement Semantics

`streaming_ttft.py` uses `http.client` directly with `time.perf_counter()` and enforces strict token detection:

| Metric                  | Start → End                                                                                                                                           | What Is Ignored / Notes                                                                                                                        |
| :---------------------- | :---------------------------------------------------------------------------------------------------------------------------------------------------- | :--------------------------------------------------------------------------------------------------------------------------------------------- |
| **`header_latency_ms`** | Request sent → HTTP status/headers received                                                                                                           | Not reported as TTFT.                                                                                                                          |
| **`ttft_ms`**           | Request sent → **first non-empty generated token chunk** (`choices[].delta.content`, `choices[].delta.reasoning_content`, or legacy `choices[].text`) | HTTP headers, SSE comments (`:`), role-only deltas, empty strings, and usage-only frames are ignored and counted in `metadata_chunks_ignored`. |
| **`tpot_ms`**           | `(t_last_token - t_first_token) / (token_chunks - 1)`                                                                                                 | `0.0` when `token_chunks == 1`; `null` when `0`.                                                                                               |
| **`e2e_latency_ms`**    | Request sent → stream close / `[DONE]`                                                                                                                | Always recorded, including failed requests.                                                                                                    |
| **`output_tokens`**     | `usage.completion_tokens` (when `--include-usage` returns it)                                                                                         | Falls back to `token_chunks`.                                                                                                                  |

### Error Classification (Never Dropped)

Every failed sample stays in `samples` and is aggregated in `summary.error_counts` and `summary.error_rate`:

| `error_type`       | Trigger                                                      |
| :----------------- | :----------------------------------------------------------- |
| `http_error`       | Non-`200` HTTP status code (stores first 200 chars of body). |
| `timeout`          | `TimeoutError` / `socket.timeout`.                           |
| `connection_error` | `OSError` / `http.client.HTTPException`.                     |
| `malformed_sse`    | Invalid JSON payload after `data:`.                          |
| `truncated_stream` | Stream EOF reached before `data: [DONE]`.                    |
| `no_tokens`        | Stream reached `[DONE]` with `token_chunks == 0`.            |

### Header Redaction

Custom `--header` values (such as `Authorization: Bearer ...`) are **never** written to JSON/CSV artifacts. Only sorted header **names** are stored under `metadata.environment.custom_header_keys`.

## Chapter 4 Comparison Matrix

Keep `--phase warm` and `--phase cold_start` runs strictly separate so cold-start outliers never skew steady-state percentiles:

1. **`direct_vllm`** — baseline directly against a vLLM worker.
2. **`gateway_pass_through`** — Envoy AI Gateway + EPP (`pass_through`) to isolate `ext_proc` overhead.
3. **`gateway_composite_score` / `gateway_least_kv_cache` / `gateway_least_queue_depth`** — active routing across 2+ replicas under heterogeneous concurrent load.
4. **`cold_start`** (`--phase cold_start`) — scale-from-zero provisioning latency.
5. **`multi_cluster`** — cross-cluster distribution across 2+ federated clusters.

## Automated Test Suites

### Go Unit and Offline E2E Tests

Run from `src/`:

```bash
# Full unit test suite with race detector
cd src && go test -race ./...

# Offline E2E suite (no Kubernetes cluster required)
cd src && go test -race -tags e2e -v ./e2e/...
```

Offline E2E tests in `src/e2e/`:

| File                            | Test Function                                           | What It Covers                                                                                         |
| :------------------------------ | :------------------------------------------------------ | :----------------------------------------------------------------------------------------------------- |
| `cli_config_e2e_test.go`        | `TestE2E_01_CLIConfigAndValidation`                     | Config precedence, `config set` validation, rejection of `min_replicas`/`max_replicas`.                |
| `cli_config_e2e_test.go`        | `TestE2E_02_MeshLifecycleDeployerContract`              | Deployer idempotency, manifest rendering, Secret checksums, PDB reconciliation.                        |
| `telemetry_routing_e2e_test.go` | `TestE2E_03_TelemetryHardeningAndBoundedScraping`       | Bounded Prometheus scraping, stale-cache TTL, unreachable worker fallback.                             |
| `telemetry_routing_e2e_test.go` | `TestE2E_04_DataPlaneRoutingModesSpoofAndFailures`      | All 4 routing modes, spoofed `x-gateway-destination-endpoint` stripping/override, 0-worker `503`.      |
| `oscar_security_e2e_test.go`    | `TestE2E_05_OscarControlPlaneAndSecurity`               | OSCAR v4 REST auth precedence, TLS verification, `cluster_id` mismatch rejection, scale bounds.        |
| `future_phases_e2e_test.go`     | `TestE2E_06_ActiveAutoscalingAndCooldown`               | `ActiveAutoscalerPolicy` upscale/downscale thresholds, hysteresis, cooldowns.                          |
| `future_phases_e2e_test.go`     | `TestE2E_07_BackgroundControllerAndColdStartCoalescing` | `ReconciliationController` loop, cold-start coalescing, leader election gating.                        |
| `future_phases_e2e_test.go`     | `TestE2E_08_MultiClusterDiscoveryAndFederation`         | `MultiClusterDiscoveryAdapter` concurrency, partial-failure isolation, `pod_ip` vs `routable_address`. |
| `future_phases_e2e_test.go`     | `TestE2E_09_StreamingTTFTBenchmarkHarness`              | End-to-end invocation of the Python streaming benchmark harness.                                       |
| `future_phases_e2e_test.go`     | `TestE2E_MultiModelDynamicGatewayAutoscaling`           | Dynamic multi-model discovery from `AIGatewayRoute` with isolated per-model autoscalers.               |
| `future_phases_e2e_test.go`     | `TestE2E_KServeWorkloadScalerScaleToZeroAndColdStart`   | Surgical `LLMInferenceService` `spec.replicas` patch, scale-to-zero, and cold-start wake-up.           |
| `live_cluster_e2e_test.go`      | `TestE2E_LiveClusterSuite`                              | Opt-in wrapper around `verify-fg02-e2e.sh` (skipped unless `E2E_LIVE_CLUSTER=1`).                      |

### Live-Cluster Data-Plane E2E (`verify-fg02-e2e.sh`)

```bash
# Directly against active cluster
./scripts/development/verify-fg02-e2e.sh --namespace oscar-svc --gateway-url http://localhost:8080

# Or via Go test wrapper
cd src && E2E_LIVE_CLUSTER=1 go test -tags e2e -v -run TestE2E_LiveClusterSuite ./e2e/...
```

Phases verified: **A** telemetry steering + spoof override, **B** load flip steering, **C** EPP outage & recovery (`--fail-open-mode observe|strict`; default `observe` records Envoy Gateway `v1.9.3` HTTP `500`), **D** HTTP `503` with 0 ready workers, **E** live real vLLM correlation (unless `--skip-live-model`).

### Python Unit Tests

```bash
# Benchmark harness tests (6 tests using local ThreadingHTTPServer SSE fixtures)
PYTHONPATH=benchmarks python3 -m unittest discover -s benchmarks -p 'test_*.py' -v

# Development utility tests (mock_vllm_worker.py + patch_kind_deploy.py, 4 tests)
PYTHONPATH=scripts/development/utils python3 -m unittest discover -s scripts/development/utils -p 'test_*.py' -v
```

### Bash Script Tests

```bash
bash scripts/development/install-oscar-im.test.sh
bash scripts/development/install-oscar-prereqs.test.sh
```
