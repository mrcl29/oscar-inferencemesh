---
title: Scripts, Examples & Benchmarks Reference
description: Complete catalog of scripts/production/, scripts/development/, scripts/development/utils/, examples/, and CLI flags/outputs of benchmarks/streaming_ttft.py and run_matrix.py.
weight: 60
---

Quick reference catalog of every automation script, example manifest, and benchmark CLI in the repository.

## Production Scripts (`scripts/production/`)

| Script                       | Flags / Key Env Vars                                                                                                                                                         | Purpose & Notes                                                                                                                                                                                                                                                                                          |
| :--------------------------- | :--------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `install-dependencies.sh`    | `--check-only` (`--check`), `--with-docker`, `--with-kind`, `--help`; `KUBECTL_VERSION` (`v1.31.2`), `KIND_VERSION` (`v0.27.0`)                                              | Installs `curl`, `gettext`/`envsubst`, `ca-certificates`, `kubectl`, Helm v3, and optionally Docker/Kind.                                                                                                                                                                                                |
| `deploy-gateway.sh`          | `--uninstall` (`--clean`), `--help`; `ENVOY_GATEWAY_VERSION` (`1.9.3`), `AI_GATEWAY_VERSION` (`1.2.0`), `FORCE` (`false`), `K8S_MAX_RETRIES` (`15`), `K8S_RETRY_DELAY` (`2`) | Installs/uninstalls Envoy Gateway, `InferencePool` RBAC, AI Gateway CRDs, and AI Gateway controller via Helm (adds `--force-conflicts` on Helm v4+). Called by `oscar-im init` and `remove` when in a repo checkout.                                                                                     |
| `deploy-epp.sh`              | `--force`, `--delete` (`--clean`), `--no-build`, `--help`; `NAMESPACE`, `EPP_IMAGE`, `EPP_HTTP_PORT`, `EPP_GRPC_PORT`, `EPP_REPLICAS`, `EPP_*`, `OSCAR_*`                    | Builds/loads EPP image, syncs auth Secret as base64 `data:` (+ SHA-256), computes federation Secret SHA-256, renders `epp-deployment.yaml` with an explicit `envsubst` allowlist, reconciles PDB. **Not called by `oscar-im init`** (used by `oscar-im remove` with `--delete` when in a repo checkout). |
| `deploy-extension-policy.sh` | `--force`, `--delete` (`--clean`), `--help`; `NAMESPACE`, `GATEWAY_NAME`, `EPP_SERVICE_NAME`, `EPP_GRPC_PORT`, `EXTENSION_POLICY_NAME`                                       | Applies or deletes the legacy gateway-wide `EnvoyExtensionPolicy`. Called by `oscar-im remove --delete` when in a repo checkout.                                                                                                                                                                         |

## Development Scripts (`scripts/development/`)

| Script                            | Flags / Key Env Vars                                                                                             | Purpose                                                                                                                                          |
| :-------------------------------- | :--------------------------------------------------------------------------------------------------------------- | :----------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------- |
| `init-oscar-local-development.sh` | _(none)_; sets `GODEBUG=tlsmlkem=0`                                                                              | Wrapper running `install-oscar-prereqs.sh`, `deploy-oscar-local.sh`, and `setup-oscar-cli.sh`.                                                   |
| `install-oscar-prereqs.sh`        | _(root/sudo)_                                                                                                    | Installs local dev prerequisites (Docker, `kubectl`, Kind, Helm) and patches unreachable `172.17.0.1` Docker DNS if present.                     |
| `deploy-oscar-local.sh`           | _(none)_                                                                                                         | Idempotently clones `grycap/oscar`, patches `kind-deploy.sh` via `patch_kind_deploy.py`, deploys Kind + Traefik + KServe (`--traefik --kserve`). |
| `setup-oscar-cli.sh`              | _(none)_                                                                                                         | Downloads `oscar-cli` to `~/.local/bin`, extracts credentials from `deployment/oscar`, configures cluster `local` (`http://localhost.direct`).   |
| `install-oscar-im.sh`             | `--install-dir DIR`, `--help`                                                                                    | Builds `oscar-im` from source checkout and installs it to `~/.local/bin` (or `DIR`).                                                             |
| `deploy-envoy-ai-gateway.sh`      | `--uninstall` (`--clean`), `--help`; `ENVOY_GATEWAY_VERSION` (`1.9.3`), `AI_GATEWAY_VERSION` (`1.2.0`)           | Development counterpart for deploying/uninstalling Envoy Gateway and Envoy AI Gateway.                                                           |
| `deploy-qwen-two-pods.sh`         | `--replicas`/`-r N` (default `1`), `--clean`/`-c`, `--help`, `[MODEL_YAML] [SERVICE_YAML]`                       | Registers model in OSCAR and deploys KServe `LLMInferenceService` without Gateway or routes.                                                     |
| `run-prototype-v1.sh`             | `--clean`/`-c`, `--clean-all`, `--help`, `[MODEL_YAML] [SERVICE_YAML] [GATEWAY_YAML] [ROUTE_YAML]`               | End-to-end prototype script deploying model, service, gateway, and route templates together.                                                     |
| `verify-fg02-e2e.sh`              | `--namespace`, `--gateway-url`, `--gateway-name`, `--live-model`, `--skip-live-model`, `--fail-open-mode observe | strict`, `--mock-image`, `--keep`, `--help`                                                                                                      | Runs live-cluster FG-02 verification phases A–E (telemetry steering, load flip, EPP outage/recovery, 0-worker `503`, live vLLM correlation). |
| `install-oscar-im.test.sh`        | _(none)_                                                                                                         | Shell unit test for `install-oscar-im.sh` using a fake `go` binary.                                                                              |
| `install-oscar-prereqs.test.sh`   | _(none)_                                                                                                         | Shell unit test for `install-oscar-prereqs.sh`.                                                                                                  |

### Development Utilities (`scripts/development/utils/`)

| File                           | Purpose                                                                                                                                                                     |
| :----------------------------- | :-------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `logger.sh`                    | Shared ANSI log helpers (`log_info`, `log_warn`, `log_err`, `log_step`) and `export GODEBUG="tlsmlkem=0"`.                                                                  |
| `mock_vllm_worker.py`          | Synthetic vLLM HTTP server emitting vLLM v1 Prometheus gauges, OpenAI `/v1/chat/completions`, and `/_control/{metrics,stats,reset}` endpoints for `verify-fg02-e2e.sh`.     |
| `parse_model_manifest.py`      | Parses OSCAR FDL YAML (`qwen.yml`) into `shlex.quote`-escaped shell variable assignments (`PARSED_*`), supporting non-`local` cluster keys and two-token `--max-model-len`. |
| `patch_kind_deploy.py`         | Patches OSCAR's `kind-deploy.sh` for non-interactive runs, loopback `extraPortMappings`, fail-fast cluster creation, and disabled Knative/local registry.                   |
| `test_mock_vllm_worker.py`     | Offline `unittest` suite for `mock_vllm_worker.py` (proxy-isolated).                                                                                                        |
| `test_parse_model_manifest.py` | Offline `unittest` suite verifying `shlex.quote` injection safety, cluster keys, two-token args, and YAML `null` handling.                                                  |
| `test_patch_kind_deploy.py`    | Offline `unittest` suite for `patch_kind_deploy.py`.                                                                                                                        |

## Examples (`examples/`)

| Path                                                   | Type                | Description                                                                                                                                       |
| :----------------------------------------------------- | :------------------ | :------------------------------------------------------------------------------------------------------------------------------------------------ |
| `examples/inference-models/qwen.yml`                   | OSCAR FDL YAML      | `qwen2-5-05b-instruct` with KServe `llm_inference`, `min_scale: 0`, `max_scale: 2`, `cpu: "2.0"`, `memory: 5.5Gi`, `VLLM_CPU_KVCACHE_SPACE: "1"`. |
| `examples/inference-models/script.sh`                  | Shell stub          | Minimal placeholder referenced by `qwen.yml` (`script: script.sh`).                                                                               |
| `examples/inference-services/llminferenceservice.yaml` | KServe CRD template | `serving.kserve.io/v1alpha2` `LLMInferenceService` template with `kserve-config-llm-scheduler` `baseRefs`.                                        |
| `examples/gateways/envoy-ai-gateway.yaml`              | Gateway template    | `EnvoyProxy`, `GatewayClass` (`eg`), and `Gateway` listener template matching embedded manifest.                                                  |
| `examples/gateways/aigateway-route.yaml`               | Route template      | `InferencePool` + `AIGatewayRoute` template matching embedded manifest.                                                                           |
| `examples/requests/curl-inference.sh`                  | Smoke script        | Sends a single `POST /v1/chat/completions` with `x-ai-eg-model` header (`GATEWAY_URL`, `MODEL_NAME`, optional prompt arg `$1`).                   |

## Benchmarks (`benchmarks/`)

### `benchmarks/streaming_ttft.py` Flags

| Flag              | Type       | Default      | Description                                                  |
| :---------------- | :--------- | :----------- | :----------------------------------------------------------- |
| `--url`           | string     | _(required)_ | Target `/v1/chat/completions` URL.                           |
| `--model`         | string     | _(required)_ | Target model name (sent as `model` and `x-ai-eg-model`).     |
| `--scenario`      | string     | `"custom"`   | Scenario label in metadata/summary.                          |
| `--routing-mode`  | string     | `"unknown"`  | Routing mode label in metadata/summary.                      |
| `--phase`         | choice     | `"warm"`     | `"warm"` or `"cold_start"`.                                  |
| `--prompt-tokens` | int        | `64`         | Approximate generated prompt word count.                     |
| `--max-tokens`    | int        | `64`         | `max_tokens` sent in request body.                           |
| `--concurrency`   | int        | `1`          | Worker threads (`ThreadPoolExecutor` when `> 1`).            |
| `--repetitions`   | int        | `3`          | Measured requests (excluding warmup).                        |
| `--warmup`        | int        | `0`          | Unmeasured warmup requests run first.                        |
| `--seed`          | int        | `42`         | Deterministic prompt RNG seed (warmup uses `seed + 100000`). |
| `--timeout`       | float      | `30.0`       | Per-request socket timeout in seconds.                       |
| `--include-usage` | bool       | `false`      | Sends `stream_options.include_usage=true`.                   |
| `--header`        | repeatable | `[]`         | Extra `'Key: Value'` header (values redacted from metadata). |
| `--insecure`      | bool       | `false`      | Disables TLS certificate verification.                       |
| `--output`        | path       | `None`       | Writes JSON report (`metadata`, `summary`, `samples`).       |
| `--csv-output`    | path       | `None`       | Writes flat per-request CSV (`CSV_FIELDS`).                  |
| `--fail-on-error` | bool       | `false`      | Exits `1` if `summary.failed_requests > 0`.                  |

### `benchmarks/run_matrix.py` Flags

| Flag                                                                                                                                                                              | Type       | Default                         | Description                                                                                                                                                   |
| :-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | :--------- | :------------------------------ | :------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `--config`                                                                                                                                                                        | path       | `None`                          | Optional JSON file specifying `model`, `workload`, and `targets`.                                                                                             |
| `--model`                                                                                                                                                                         | string     | _(required if not in config)_   | Target model name.                                                                                                                                            |
| `--target`                                                                                                                                                                        | repeatable | `[]`                            | `'<scenario>[:<routing_mode>]=<url>'`.                                                                                                                        |
| `--output-dir`                                                                                                                                                                    | path       | _(required)_                    | Directory for `<scenario>.json`, `<scenario>.csv`, `matrix_summary.json`, and `matrix_summary.md`.                                                            |
| `--phase`, `--prompt-tokens`, `--max-tokens`, `--concurrency`, `--repetitions`, `--warmup`, `--seed`, `--timeout`, `--include-usage`, `--header`, `--insecure`, `--fail-on-error` | —          | _(same as `streaming_ttft.py`)_ | Shared workload parameters enforced across all targets (CLI overrides `--config`; fails if `prompt_sha256` differs or scenario names are invalid/duplicated). |

### Output Artifacts & CSV Columns

`streaming_ttft.py` CSV columns (`CSV_FIELDS`): `request_index`, `is_warmup`, `ok`, `status_code`, `error_type`, `error_message`, `header_latency_ms`, `ttft_ms`, `e2e_latency_ms`, `tpot_ms`, `token_chunks`, `output_tokens`, `metadata_chunks_ignored`, `saw_done`, `selected_worker`, `selected_cluster`, `selected_endpoint`, `epp_mode`, `epp_telemetry`, `epp_request_id` (`tpot_ms` is `None` when `token_chunks <= 1`).

`run_matrix.py` additionally writes `matrix_summary.json` (including `overhead_vs_direct_vllm` when a target is named `direct_vllm`) and `matrix_summary.md`.
