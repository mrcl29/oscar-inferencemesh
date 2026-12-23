# Inference experiment harness (`FG-09` — Harness Complete)

The reproducible SSE streaming harness and local fixture tests are implemented:
- [`streaming_ttft.py`](streaming_ttft.py): stdlib-only TTFT/TPOT/latency/throughput harness with deterministic seeded prompts, strict first-token parsing, error accounting, metadata capture, and JSON/CSV export.
- [`run_matrix.py`](run_matrix.py): multi-scenario comparison matrix runner verifying shared `prompt_sha256` and generating `matrix_summary.json` / `matrix_summary.md` (with `overhead_vs_direct_vllm` deltas).
- [`test_streaming_ttft.py`](test_streaming_ttft.py): deterministic local SSE fixture tests.

Keep `examples/requests/curl-inference.sh` as the simple smoke request.

Remaining work (requires authorized target hardware/cluster):
- Execute the Chapter 4 comparison matrix (direct vLLM, gateway `pass_through`, active routing modes, separated warm vs. cold-start runs, and multi-cluster if available) and archive raw JSON/CSV artifacts.
