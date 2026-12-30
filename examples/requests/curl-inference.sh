#!/usr/bin/env bash
# curl-inference.sh: Send a single chat completion smoke request to the Envoy AI Gateway.
#
# Usage: ./curl-inference.sh [PROMPT]
# Key env vars: GATEWAY_URL (default: http://localhost:8080),
#               MODEL_NAME (default: qwen2-5-05b-instruct).
set -euo pipefail

# Endpoint & model configuration
GATEWAY_URL="${GATEWAY_URL:-"http://localhost:8080"}"
MODEL_NAME="${MODEL_NAME:-"qwen2-5-05b-instruct"}"
PROMPT="${1:-"Write a short poem about clouds"}"

# Execute inference smoke request
# For reproducible streaming TTFT/TPOT benchmarks, use benchmarks/streaming_ttft.py
# and benchmarks/run_matrix.py (see benchmarks/README.md).
curl --connect-timeout 5 -sS -X POST "${GATEWAY_URL}/v1/chat/completions" \
    -H "Content-Type: application/json" \
    -H "x-ai-eg-model: ${MODEL_NAME}" \
    -d '{
        "model": "'"${MODEL_NAME}"'",
        "messages": [
            {"role": "user", "content": "'"${PROMPT}"'"}
        ],
        "max_tokens": 50
    }'
echo ""
