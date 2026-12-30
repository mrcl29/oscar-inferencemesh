# Gateway Manifests (`examples/gateways`)

This directory contains declarative manifests for configuring the ingress networking and routing layer using Kubernetes Gateway API, Gateway API Inference Extension (`InferencePool`), and Envoy AI Gateway.

## Files

| File                                             | Type                | Description                                                                                                                                                                                                                                |
| :----------------------------------------------- | :------------------ | :----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`envoy-ai-gateway.yaml`](envoy-ai-gateway.yaml) | Kubernetes Manifest | Deploys the Envoy Gateway infrastructure (`GatewayClass` `eg`, `EnvoyProxy`, and `Gateway`). Defines the public-facing entry point (HTTP listener on port `${GATEWAY_PORT}`, defaulting to `8080`) and permits routes from all namespaces. |
| [`aigateway-route.yaml`](aigateway-route.yaml)   | Kubernetes Manifest | Configures semantic AI routing (`InferencePool` and `AIGatewayRoute`). Matches OpenAI-compatible requests by header (`x-ai-eg-model`) and routes traffic through the EPP (`endpointPickerRef`) to matching vLLM worker pods.               |

## Usage

These manifests are parameterized templates intended to be dynamically rendered using `envsubst` during orchestration:

```bash
# Render and apply Gateway infrastructure
export GATEWAY_NAME="envoy-ai-gateway"
export GATEWAY_NAMESPACE="oscar-svc"
export GATEWAY_PORT="8080"
export GATEWAY_SERVICE_TYPE="NodePort"
export GATEWAY_SERVICE_PATCH="" # Optional StrategicMerge patch (e.g. to pin a NodePort)
envsubst < envoy-ai-gateway.yaml | kubectl apply -f -

# Render and apply InferencePool and AIGatewayRoute for a model
export ROUTE_NAME="qwen2-5-05b-instruct-ai-route"
export NAMESPACE="oscar-svc"
export GATEWAY_NAME="envoy-ai-gateway"
export GATEWAY_NAMESPACE="oscar-svc"
export ROUTE_RULE_NAME="qwen2-5-05b-instruct-inference-rule"
export MODEL_NAME="qwen2-5-05b-instruct"
export INFERENCE_POOL_NAME="qwen2-5-05b-instruct-pool"
export EPP_SERVICE_NAME="oscar-inferencemesh-epp"
export EPP_GRPC_PORT="9002"
export TARGET_BACKEND_PORT="8000"
envsubst < aigateway-route.yaml | kubectl apply -f -
```

Typically, both manifests are managed automatically by [`scripts/development/run-prototype-v1.sh`](../../scripts/development/run-prototype-v1.sh).
