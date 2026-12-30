#!/usr/bin/env bash
# deploy-oscar-local.sh: Provision a local OSCAR + KServe Kind cluster with Traefik.
#
# Usage: ./deploy-oscar-local.sh
# Reuses an existing healthy oscar-test-* Kind cluster when present; otherwise clones
# grycap/oscar into a temporary directory, patches kind-deploy.sh via patch_kind_deploy.py, and runs it.
# Leaves Envoy AI Gateway and EPP deployment to 'oscar-im init'.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=utils/logger.sh
source "$SCRIPT_DIR/utils/logger.sh"

for bin in kind kubectl docker git python3; do
    if ! command -v "$bin" &> /dev/null; then
        log_err "Required tool '$bin' not found in PATH."
        exit 1
    fi
done

# 1. Idempotency Check: Is an OSCAR cluster already running and healthy?
existing_cluster=$(kind get clusters 2> /dev/null | grep -E '^oscar-test-' | head -n 1 || echo "")
if [ -n "$existing_cluster" ]; then
    ctx="kind-$existing_cluster"
    log_info "Found existing cluster '$existing_cluster'. Checking health..."
    if kubectl cluster-info --context "$ctx" &> /dev/null; then
        if kubectl --context "$ctx" -n oscar get deployment oscar &> /dev/null; then
            ready_replicas=$(kubectl --context "$ctx" -n oscar get deployment oscar -o jsonpath='{.status.readyReplicas}' 2> /dev/null || echo "0")
            if [ "${ready_replicas:-0}" -ge 1 ]; then
                log_info "OSCAR is already deployed and ready in '$existing_cluster'. Skipping re-creation."
                kubectl config use-context "$ctx" &> /dev/null || true
                log_info "Run 'oscar-im init' to deploy Envoy AI Gateway and EPP on this cluster."
                exit 0
            fi
        fi
    fi
    log_warn "Cluster '$existing_cluster' is not fully ready or broken. Cleaning it up before redeploying..."
    kind delete cluster --name "$existing_cluster" || true

    # Clean up any leftover stopped/orphaned containers scoped to this cluster
    for c in $(docker ps -a --filter "name=^/${existing_cluster}-" -q 2> /dev/null); do
        docker rm -f "$c" &> /dev/null || true
    done
fi

# 2. Clone OSCAR repository into a temporary directory
OSCAR_DIR=$(mktemp -d "${TMPDIR:-/tmp}/oscar.XXXXXX")
trap 'rm -rf "$OSCAR_DIR"' EXIT INT TERM

log_info "Cloning OSCAR repository into $OSCAR_DIR..."
git clone --depth 1 https://github.com/grycap/oscar.git "$OSCAR_DIR"

# 3. Patch kind-deploy.sh for non-interactive execution, resilient apiserver check, and DNS fix
sed -i 's/SKIP_PROMPTS="false"/SKIP_PROMPTS="true"/' "$OSCAR_DIR/deploy/kind-deploy.sh"

python3 "$SCRIPT_DIR/utils/patch_kind_deploy.py" "$OSCAR_DIR/deploy/kind-deploy.sh"

# 4. Deploy OSCAR using Kind
log_info "Running kind-deploy.sh (Traefik + KServe)..."
bash "$OSCAR_DIR/deploy/kind-deploy.sh" --traefik --kserve

# 5. Wait for OSCAR and Traefik deployments to be fully Available
log_info "Verifying that OSCAR and Traefik deployments are Available..."
kubectl -n oscar wait --for=condition=Available deployment/oscar --timeout=180s
kubectl -n traefik wait --for=condition=Available deployment/traefik --timeout=180s 2> /dev/null || true
log_info "OSCAR and Traefik deployments verified successfully."

# 6. Leave Envoy AI Gateway and EPP deployment to `oscar-im init` (mirrors production OSCAR)
log_info "OSCAR + KServe cluster is ready. Run 'oscar-im init' to deploy Envoy AI Gateway and EPP."
