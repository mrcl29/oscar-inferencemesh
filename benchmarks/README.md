# Streaming TTFT & Comparison Benchmarks (`benchmarks/`)

Reproducible, Python 3 stdlib-only benchmark tooling for measuring **Time to First Token (TTFT)**, **inter-token latency (TPOT)**, **end-to-end latency**, **throughput**, **selected-worker evidence**, and **error counts** across OpenAI-compatible SSE `/v1/chat/completions` endpoints.

For a quick single-request smoke test, keep using [`examples/requests/curl-inference.sh`](../examples/requests/curl-inference.sh).

## Quick Path

```bash
# 1. Run deterministic local SSE fixture tests (no cluster required)
PYTHONPATH=benchmarks python3 -m unittest discover -s benchmarks -p 'test_*.py' -v

# 2. Benchmark a single endpoint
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

# 3. Run the comparison matrix with identical workload parameters
python3 benchmarks/run_matrix.py \
  --model qwen2-5-05b-instruct \
  --target direct_vllm:direct=http://localhost:8000/v1/chat/completions \
  --target gateway_pass_through:pass_through=http://localhost:8080/v1/chat/completions \
  --prompt-tokens 64 \
  --max-tokens 64 \
  --concurrency 4 \
  --repetitions 20 \
  --warmup 4 \
  --seed 42 \
  --output-dir results/matrix
```

## Files

| File | Purpose |
| :--- | :--- |
| [`streaming_ttft.py`](streaming_ttft.py) | Single-endpoint SSE streaming benchmark harness (stdlib-only) with deterministic seeded prompts, strict TTFT parsing, metadata capture, and JSON/CSV export. |
| [`run_matrix.py`](run_matrix.py) | Executes identical workloads across multiple scenarios, verifies matching `prompt_sha256`, and writes `matrix_summary.json` (including `overhead_vs_direct_vllm` deltas) and `matrix_summary.md`. |
| [`test_streaming_ttft.py`](test_streaming_ttft.py) | Deterministic `unittest` suite using local `ThreadingHTTPServer` SSE fixtures covering metadata-only chunks, truncation, timeouts, malformed SSE, HTTP errors, matrix reproducibility, and header redaction. |
| [`TODO.md`](TODO.md) | Scoped notes tracking harness implementation vs. pending live Chapter 4 campaign runs. |

## TTFT Measurement Semantics

`streaming_ttft.py` streams responses directly via `http.client` and records timestamps with `time.perf_counter()`:

- **`header_latency_ms`:** request sent → HTTP status/headers received.
- **`ttft_ms`:** request sent → **first non-empty generated token chunk** (`choices[].delta.content`, `choices[].delta.reasoning_content`, or legacy `choices[].text`). HTTP headers, SSE comments (`:`), role-only deltas (`{"delta":{"role":"assistant"}}`), empty content strings, and usage-only frames are **ignored** and counted in `metadata_chunks_ignored`.
- **`tpot_ms`:** mean inter-token interval between first and last generated token chunk (`(t_last - t_first) / (token_chunks - 1)`).
- **`e2e_latency_ms`:** request sent → stream completion/closure.
- **Errors are never dropped:** HTTP non-200 (`http_error`), socket timeouts (`timeout`), connection failures (`connection_error`), malformed JSON (`malformed_sse`), EOF before `data: [DONE]` (`truncated_stream`), and empty token streams (`no_tokens`) are all recorded in `samples` and aggregated in `summary.error_counts`.
- **Security:** `--header` values (e.g., `Authorization`) are never written to metadata; only sorted header names are recorded in `metadata.environment.custom_header_keys`.

## Chapter 4 Comparison Matrix

Use `--phase warm` for steady-state latency and `--phase cold_start` for scale-from-zero transitions so the two distributions are never mixed:

1. `direct_vllm` — baseline directly against a vLLM worker.
2. `gateway_pass_through` — Envoy AI Gateway + EPP (`pass_through`) to isolate `ext_proc` interception overhead.
3. `gateway_composite_score` / `gateway_least_kv_cache` / `gateway_least_queue_depth` — active routing under concurrent heterogeneous load across 2+ replicas.
4. `cold_start` (`--phase cold_start`) — cold-start provisioning latency measured separately from warm traffic.
5. `multi_cluster` — cross-cluster distribution across 2+ federated clusters.
