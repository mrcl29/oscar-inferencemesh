#!/usr/bin/env bash
# deploy-envoy-ai-gateway.sh: Deploy or uninstall Envoy Gateway and Envoy AI Gateway for dev clusters.
#
# Usage: ./deploy-envoy-ai-gateway.sh [--uninstall|--clean] [--help]
# Key env vars: ENVOY_GATEWAY_VERSION (default: 1.9.3), AI_GATEWAY_VERSION (default: 1.2.0),
#               FORCE (default: false).
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=utils/logger.sh
source "$SCRIPT_DIR/utils/logger.sh"

ENVOY_GATEWAY_VERSION="${ENVOY_GATEWAY_VERSION:-1.9.3}"
AI_GATEWAY_VERSION="${AI_GATEWAY_VERSION:-1.2.0}"
INFERENCE_POOL_RBAC_NAME="envoy-gateway-inferencepool-reader"

UNINSTALL=false
while [[ $# -gt 0 ]]; do
    case "$1" in
        --uninstall | --clean)
            UNINSTALL=true
            shift
            ;;
        --help | -h)
            echo "Usage: $0 [OPTIONS]"
            echo ""
            echo "Options:"
            echo "  --uninstall, --clean   Uninstall Envoy Gateway and Envoy AI Gateway"
            echo "  --help, -h             Display this help message"
            exit 0
            ;;
        *)
            log_err "Unknown option: $1"
            exit 1
            ;;
    esac
done

if ! command -v helm &> /dev/null; then
    log_err "helm not found in PATH. Please install Helm first."
    exit 1
fi
if ! command -v kubectl &> /dev/null; then
    log_err "kubectl not found in PATH."
    exit 1
fi

HELM_EXTRA_ARGS=()
HELM_VERSION_RAW=$(helm version --short 2> /dev/null || true)
if [[ "$HELM_VERSION_RAW" =~ ^v([0-9]+)\. ]] && ((BASH_REMATCH[1] >= 4)); then
    HELM_EXTRA_ARGS+=(--force-conflicts)
fi

REQUIRED_AIGW_CRDS=(
    "aigatewayroutes.aigateway.envoyproxy.io"
    "aiservicebackends.aigateway.envoyproxy.io"
)

# Wait for a CRD with a deletionTimestamp to finish terminating before reinstalling.
wait_if_crd_terminating() {
    local crd="$1"
    local del_ts
    del_ts=$(kubectl get crd "$crd" -o jsonpath='{.metadata.deletionTimestamp}' 2> /dev/null || true)
    if [ -n "$del_ts" ]; then
        log_warn "CRD '$crd' is still terminating from a previous uninstall; waiting for deletion to finish..."
        kubectl wait --for=delete "crd/${crd}" --timeout=60s || true
    fi
}

if [ "$UNINSTALL" = true ]; then
    log_step "Uninstalling Envoy AI Gateway and Envoy Gateway..."

    if helm status aieg -n envoy-ai-gateway-system &> /dev/null; then
        log_info "Uninstalling Envoy AI Gateway controller Helm release..."
        helm uninstall aieg -n envoy-ai-gateway-system --wait || true
    fi

    if helm status aieg-crd -n envoy-ai-gateway-system &> /dev/null; then
        log_info "Uninstalling Envoy AI Gateway CRD Helm release..."
        helm uninstall aieg-crd -n envoy-ai-gateway-system --wait || true
    fi

    for crd in "${REQUIRED_AIGW_CRDS[@]}"; do
        if kubectl get crd "$crd" &> /dev/null; then
            log_info "Waiting for CRD '$crd' deletion to finalize..."
            kubectl wait --for=delete "crd/${crd}" --timeout=60s || true
        fi
    done

    if helm status eg -n envoy-gateway-system &> /dev/null; then
        log_info "Uninstalling Envoy Gateway Helm release..."
        helm uninstall eg -n envoy-gateway-system --wait || true
    fi

    log_info "Cleaning up Envoy Gateway InferencePool RBAC..."
    kubectl delete clusterrolebinding "$INFERENCE_POOL_RBAC_NAME" --ignore-not-found=true
    kubectl delete clusterrole "$INFERENCE_POOL_RBAC_NAME" --ignore-not-found=true

    log_info "Cleaning up namespaces..."
    kubectl delete namespace envoy-ai-gateway-system --ignore-not-found=true
    kubectl delete namespace envoy-gateway-system --ignore-not-found=true

    log_info "Envoy Gateway and Envoy AI Gateway uninstalled successfully."
    exit 0
fi

# Idempotency check: are both deployments running, Backend + InferencePool extensionManager enabled, and AI Gateway CRDs established?
eg_ready=false
aieg_ready=false
backend_enabled=false
inference_pool_enabled=false
inference_pool_rbac_ready=false
aigw_crds_ready=false

if [ "${FORCE:-false}" != "true" ]; then
    if kubectl -n envoy-gateway-system wait --for=condition=Available deployment/envoy-gateway --timeout=1s &> /dev/null; then
        eg_ready=true
    fi
    if kubectl -n envoy-ai-gateway-system wait --for=condition=Available deployment/ai-gateway-controller --timeout=1s &> /dev/null; then
        aieg_ready=true
    fi
    eg_cfg=$(kubectl -n envoy-gateway-system get configmap envoy-gateway-config -o jsonpath='{.data.envoy-gateway\.yaml}' 2> /dev/null || true)
    if echo "$eg_cfg" | grep -q "enableBackend: true"; then
        backend_enabled=true
    fi
    if echo "$eg_cfg" | grep -q "InferencePool" && echo "$eg_cfg" | grep -q "ai-gateway-controller"; then
        inference_pool_enabled=true
    fi
    if kubectl auth can-i list inferencepools.inference.networking.k8s.io \
        --as=system:serviceaccount:envoy-gateway-system:envoy-gateway &> /dev/null; then
        inference_pool_rbac_ready=true
    fi
    if kubectl wait --for=condition=Established \
        crd/aigatewayroutes.aigateway.envoyproxy.io \
        crd/aiservicebackends.aigateway.envoyproxy.io \
        --timeout=1s &> /dev/null; then
        aigw_crds_ready=true
    fi

    if [ "$eg_ready" = true ] && [ "$aieg_ready" = true ] && [ "$backend_enabled" = true ] && [ "$inference_pool_enabled" = true ] && [ "$inference_pool_rbac_ready" = true ] && [ "$aigw_crds_ready" = true ]; then
        log_info "Envoy Gateway and Envoy AI Gateway are already deployed, CRDs established, and Available. Skipping installation."
        exit 0
    fi
fi

# 1. Deploy Envoy Gateway (with Backend API + AI Gateway extensionManager + InferencePool v1)
log_step "1. Deploying Envoy Gateway (v${ENVOY_GATEWAY_VERSION})..."
log_info "Ensuring Envoy Gateway RBAC for InferencePool (inference.networking.k8s.io)..."
kubectl apply -f - << 'EOF'
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: envoy-gateway-inferencepool-reader
rules:
  - apiGroups:
      - inference.networking.k8s.io
    resources:
      - inferencepools
      - inferencepools/status
    verbs:
      - get
      - list
      - watch
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: envoy-gateway-inferencepool-reader
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: envoy-gateway-inferencepool-reader
subjects:
  - kind: ServiceAccount
    name: envoy-gateway
    namespace: envoy-gateway-system
EOF
helm upgrade -i eg oci://docker.io/envoyproxy/gateway-helm \
    --version "$ENVOY_GATEWAY_VERSION" \
    --namespace envoy-gateway-system \
    --create-namespace \
    ${HELM_EXTRA_ARGS[@]+"${HELM_EXTRA_ARGS[@]}"} \
    -f - << 'EOF'
config:
  envoyGateway:
    gateway:
      controllerName: gateway.envoyproxy.io/gatewayclass-controller
    logging:
      level:
        default: info
    provider:
      type: Kubernetes
    extensionApis:
      enableBackend: true
      enableEnvoyPatchPolicy: true
    extensionManager:
      backendResources:
        - group: inference.networking.k8s.io
          kind: InferencePool
          version: v1
      hooks:
        xdsTranslator:
          translation:
            listener:
              includeAll: true
            route:
              includeAll: true
            cluster:
              includeAll: true
            secret:
              includeAll: true
          post:
            - Translation
            - Cluster
            - Route
      service:
        fqdn:
          hostname: ai-gateway-controller.envoy-ai-gateway-system.svc.cluster.local
          port: 1063
EOF

log_info "Waiting for Envoy Gateway controller rollout..."
kubectl -n envoy-gateway-system wait --for=condition=Available deployment/envoy-gateway --timeout=180s
log_info "Envoy Gateway is Available."

# 2. Deploy Envoy AI Gateway CRDs
log_step "2. Deploying Envoy AI Gateway CRDs (v${AI_GATEWAY_VERSION})..."
for crd in "${REQUIRED_AIGW_CRDS[@]}"; do
    wait_if_crd_terminating "$crd"
done
helm upgrade -i aieg-crd oci://docker.io/envoyproxy/ai-gateway-crds-helm \
    --version "$AI_GATEWAY_VERSION" \
    --namespace envoy-ai-gateway-system \
    --create-namespace \
    ${HELM_EXTRA_ARGS[@]+"${HELM_EXTRA_ARGS[@]}"}

log_info "Verifying Envoy AI Gateway CRDs are Established..."
kubectl wait --for=condition=Established \
    crd/aigatewayroutes.aigateway.envoyproxy.io \
    crd/aiservicebackends.aigateway.envoyproxy.io \
    --timeout=60s

# 3. Deploy Envoy AI Gateway Controller
log_step "3. Deploying Envoy AI Gateway Controller (v${AI_GATEWAY_VERSION})..."
helm upgrade -i aieg oci://docker.io/envoyproxy/ai-gateway-helm \
    --version "$AI_GATEWAY_VERSION" \
    --namespace envoy-ai-gateway-system \
    --create-namespace \
    ${HELM_EXTRA_ARGS[@]+"${HELM_EXTRA_ARGS[@]}"}

log_info "Waiting for Envoy AI Gateway controller rollout..."
kubectl -n envoy-ai-gateway-system wait --for=condition=Available deployment/ai-gateway-controller --timeout=180s
log_info "Envoy AI Gateway controller is Available."

log_info "Envoy Gateway and Envoy AI Gateway deployment completed successfully."
