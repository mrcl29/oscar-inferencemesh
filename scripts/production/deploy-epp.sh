#!/usr/bin/env bash
# deploy-epp.sh: Build and deploy (or delete) the OSCAR InferenceMesh EPP in Kubernetes.
#
# Usage: ./deploy-epp.sh [--force] [--no-build] [--delete|--clean] [--help]
# Key env vars: NAMESPACE, EPP_IMAGE, EPP_HTTP_PORT, EPP_GRPC_PORT, EPP_REPLICAS,
#               EPP_LEADER_ELECTION, EPP_FEDERATED_CLUSTERS_FILE, EPP_OSCAR_ENDPOINT,
#               OSCAR_ENDPOINT, OSCAR_CLUSTER_ID, OSCAR_VERIFY_SSL, OSCAR_AUTH_USER,
#               OSCAR_AUTH_PASSWORD, OSCAR_AUTH_TOKEN, EPP_ROUTING_MODE, EPP_WEIGHT_*,
#               EPP_METRICS_*, EPP_AUTOSCALER_MODE, EPP_KV_CACHE_*, EPP_QUEUE_*,
#               EPP_SCALE_*, EPP_RECONCILE_INTERVAL_SEC, EPP_WORKER_WAIT_TIMEOUT_SEC, FORCE.
set -Eeuo pipefail

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd "$SCRIPT_DIR/../.." && pwd)

GREEN='\033[0;32m'
YELLOW='\033[1;33m'
RED='\033[0;31m'
CYAN='\033[0;36m'
BOLD='\033[1m'
NC='\033[0m'

# Logging helpers for colored terminal output (errors go to stderr).
log_info() { printf "%b[INFO]%b %s\n" "$GREEN" "$NC" "$1"; }
log_warn() { printf "%b[WARN]%b %s\n" "$YELLOW" "$NC" "$1"; }
log_err() { printf "%b[ERROR]%b %s\n" "$RED" "$NC" "$1" >&2; }
log_step() { printf "\n%b%b===> %s%b\n" "$CYAN" "$BOLD" "$1" "$NC"; }

export NAMESPACE="${NAMESPACE:-oscar-svc}"
export EPP_IMAGE="${EPP_IMAGE:-oscar-inferencemesh-epp:latest}"
export EPP_HTTP_PORT="${EPP_HTTP_PORT:-9091}"
export EPP_GRPC_PORT="${EPP_GRPC_PORT:-9002}"
export EPP_REPLICAS="${EPP_REPLICAS:-1}"
export EPP_LEADER_ELECTION="${EPP_LEADER_ELECTION:-true}"
export EPP_FEDERATED_CLUSTERS_FILE="${EPP_FEDERATED_CLUSTERS_FILE:-}"
export OSCAR_ENDPOINT="${EPP_OSCAR_ENDPOINT:-${OSCAR_ENDPOINT:-http://oscar.oscar.svc.cluster.local:8080}}"
export OSCAR_CLUSTER_ID="${OSCAR_CLUSTER_ID:-local}"
export OSCAR_VERIFY_SSL="${OSCAR_VERIFY_SSL:-false}"
OSCAR_AUTH_SECRET_NAME="oscar-inferencemesh-epp-oscar-auth"
FEDERATION_SECRET_NAME="oscar-inferencemesh-epp-federation"
EPP_LEADER_LEASE_NAME="oscar-inferencemesh-epp-leader"
EPP_PDB_NAME="oscar-inferencemesh-epp"
OSCAR_AUTH_USER="${OSCAR_AUTH_USER:-}"
OSCAR_AUTH_PASSWORD="${OSCAR_AUTH_PASSWORD:-}"
OSCAR_AUTH_TOKEN="${OSCAR_AUTH_TOKEN:-}"

export EPP_ROUTING_MODE="${EPP_ROUTING_MODE:-composite_score}"
export EPP_WEIGHT_KV="${EPP_WEIGHT_KV:-1}"
export EPP_WEIGHT_WAITING="${EPP_WEIGHT_WAITING:-0.5}"
export EPP_WEIGHT_RUNNING="${EPP_WEIGHT_RUNNING:-0.1}"
export EPP_METRICS_TIMEOUT_SEC="${EPP_METRICS_TIMEOUT_SEC:-1.5}"
export EPP_METRICS_MAX_AGE_SEC="${EPP_METRICS_MAX_AGE_SEC:-10}"
export EPP_AUTOSCALER_MODE="${EPP_AUTOSCALER_MODE:-active}"
export EPP_KV_CACHE_THRESHOLD="${EPP_KV_CACHE_THRESHOLD:-0.8}"
export EPP_KV_CACHE_DOWNSCALE_THRESHOLD="${EPP_KV_CACHE_DOWNSCALE_THRESHOLD:-0.3}"
export EPP_QUEUE_THRESHOLD="${EPP_QUEUE_THRESHOLD:-5}"
export EPP_QUEUE_DOWNSCALE_THRESHOLD="${EPP_QUEUE_DOWNSCALE_THRESHOLD:-0}"
export EPP_SCALE_UP_COOLDOWN_SEC="${EPP_SCALE_UP_COOLDOWN_SEC:-30}"
export EPP_SCALE_DOWN_COOLDOWN_SEC="${EPP_SCALE_DOWN_COOLDOWN_SEC:-120}"
export EPP_RECONCILE_INTERVAL_SEC="${EPP_RECONCILE_INTERVAL_SEC:-10}"
export EPP_WORKER_WAIT_TIMEOUT_SEC="${EPP_WORKER_WAIT_TIMEOUT_SEC:-30}"

EPP_YAML="$REPO_ROOT/src/internal/infrastructure/k8s/manifests/epp-deployment.yaml"
DOCKERFILE="$REPO_ROOT/deploy/Dockerfile.epp"

DELETE_MODE=false
NO_BUILD=false
FORCE="${FORCE:-false}"

while [[ $# -gt 0 ]]; do
    case "$1" in
        --delete | --clean)
            DELETE_MODE=true
            shift
            ;;
        --no-build)
            NO_BUILD=true
            shift
            ;;
        --force)
            FORCE=true
            shift
            ;;
        --help | -h)
            printf "Usage: %s [OPTIONS]\n\n" "$0"
            printf "Builds and deploys the Endpoint Picker (EPP) container, Service, RBAC, and conditional PDB in Kubernetes.\n\n"
            printf "Options:\n"
            printf "  --force             Force rollout restart after applying manifests\n"
            printf "  --delete, --clean   Remove EPP Deployment, Service, PDB, Secrets, Lease, and RBAC\n"
            printf "  --no-build          Skip docker build (use existing image)\n"
            printf "  --help, -h          Display this help message\n"
            exit 0
            ;;
        *)
            log_err "Unknown option: $1"
            exit 1
            ;;
    esac
done

if ! command -v kubectl &> /dev/null; then
    log_err "kubectl not found in PATH."
    exit 1
fi

if [[ "$DELETE_MODE" == true ]]; then
    log_step "Deleting EPP resources from namespace '$NAMESPACE'..."
    kubectl delete deployment oscar-inferencemesh-epp -n "$NAMESPACE" --ignore-not-found=true
    kubectl delete service oscar-inferencemesh-epp -n "$NAMESPACE" --ignore-not-found=true
    kubectl delete poddisruptionbudget "$EPP_PDB_NAME" -n "$NAMESPACE" --ignore-not-found=true
    kubectl delete secret "$OSCAR_AUTH_SECRET_NAME" -n "$NAMESPACE" --ignore-not-found=true
    kubectl delete secret "$FEDERATION_SECRET_NAME" -n "$NAMESPACE" --ignore-not-found=true
    kubectl delete lease "$EPP_LEADER_LEASE_NAME" -n "$NAMESPACE" --ignore-not-found=true
    kubectl delete rolebinding oscar-inferencemesh-epp-rolebinding -n "$NAMESPACE" --ignore-not-found=true
    kubectl delete role oscar-inferencemesh-epp-role -n "$NAMESPACE" --ignore-not-found=true
    kubectl delete serviceaccount oscar-inferencemesh-epp -n "$NAMESPACE" --ignore-not-found=true
    log_info "EPP resources deleted successfully."
    exit 0
fi

if [[ ! "$EPP_REPLICAS" =~ ^[1-9][0-9]*$ ]]; then
    log_err "EPP_REPLICAS must be a positive integer, got '$EPP_REPLICAS'."
    exit 1
fi

for bin in envsubst python3; do
    if ! command -v "$bin" &> /dev/null; then
        log_err "Required tool '$bin' not found in PATH."
        exit 1
    fi
done

# Map host-local ingress/loopback aliases to in-cluster OSCAR Service DNS for Pod networking.
if [[ -z "${EPP_OSCAR_ENDPOINT:-}" ]]; then
    OSCAR_ENDPOINT=$(OSCAR_ENDPOINT="$OSCAR_ENDPOINT" python3 -c '
import os
from urllib.parse import urlsplit

default = "http://oscar.oscar.svc.cluster.local:8080"
raw = os.environ.get("OSCAR_ENDPOINT", "").strip()
if not raw:
    print(default)
else:
    parsed = urlsplit(raw)
    if not parsed.netloc:
        print(raw)
    elif (parsed.hostname or "").lower() in ("localhost", "127.0.0.1", "localhost.direct"):
        print(default)
    else:
        print(raw.rstrip("/"))
')
    export OSCAR_ENDPOINT
else
    while [[ "$OSCAR_ENDPOINT" == */ ]]; do
        OSCAR_ENDPOINT="${OSCAR_ENDPOINT%/}"
    done
    export OSCAR_ENDPOINT
fi

# 1. Build Docker image if not skipped
if [[ "$NO_BUILD" == false ]]; then
    if ! command -v docker &> /dev/null; then
        log_err "docker binary not found in PATH. Cannot build $EPP_IMAGE."
        exit 1
    fi
    log_step "1. Building EPP container image ($EPP_IMAGE)..."
    docker build -t "$EPP_IMAGE" -f "$DOCKERFILE" "$REPO_ROOT"
    log_info "Container image $EPP_IMAGE built successfully."

    # Only load into Kind when the active kubectl context targets an existing Kind cluster.
    CURRENT_CTX=$(kubectl config current-context 2> /dev/null || true)
    if [[ "$CURRENT_CTX" == kind-* ]] && command -v kind &> /dev/null; then
        KIND_CLUSTER="${CURRENT_CTX#kind-}"
        if [[ -n "$KIND_CLUSTER" ]] && kind get clusters 2> /dev/null | grep -Fxq "$KIND_CLUSTER"; then
            log_info "Active Kind cluster '$KIND_CLUSTER' detected from current-context. Loading $EPP_IMAGE..."
            kind load docker-image "$EPP_IMAGE" --name "$KIND_CLUSTER"
        fi
    elif [[ "$EPP_IMAGE" == *:latest || "$EPP_IMAGE" != */* ]]; then
        log_warn "Non-Kind context with unpinned/local image '$EPP_IMAGE'; consider a versioned registry tag with --no-build."
    fi
fi

# 2. Sync OSCAR credentials Secret (stdin only, never CLI flags or logs)
if [[ -z "$OSCAR_AUTH_USER" && -z "$OSCAR_AUTH_PASSWORD" && -z "$OSCAR_AUTH_TOKEN" ]]; then
    if kubectl -n oscar get deployment oscar &> /dev/null; then
        OSCAR_AUTH_USER=$(kubectl -n oscar get deployment oscar -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="OSCAR_USERNAME")].value}' 2> /dev/null || true)
        OSCAR_AUTH_PASSWORD=$(kubectl -n oscar get deployment oscar -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="OSCAR_PASSWORD")].value}' 2> /dev/null || true)
    fi
fi

export EPP_AUTH_SECRET_SHA256="none"
if [[ -n "$OSCAR_AUTH_USER" || -n "$OSCAR_AUTH_PASSWORD" || -n "$OSCAR_AUTH_TOKEN" ]]; then
    log_step "2. Applying OSCAR auth Secret '$OSCAR_AUTH_SECRET_NAME' in namespace '$NAMESPACE'..."
    EPP_AUTH_SECRET_SHA256=$(OSCAR_AUTH_USER="$OSCAR_AUTH_USER" OSCAR_AUTH_PASSWORD="$OSCAR_AUTH_PASSWORD" OSCAR_AUTH_TOKEN="$OSCAR_AUTH_TOKEN" python3 -c '
import hashlib, os
items = [
    ("auth_user", os.environ.get("OSCAR_AUTH_USER", "")),
    ("auth_password", os.environ.get("OSCAR_AUTH_PASSWORD", "")),
    ("auth_token", os.environ.get("OSCAR_AUTH_TOKEN", "")),
]
h = hashlib.sha256()
for k, v in sorted((k, v) for k, v in items if v):
    h.update(k.encode()); h.update(b"\x00"); h.update(v.encode()); h.update(b"\x00")
print(h.hexdigest())
')
    export EPP_AUTH_SECRET_SHA256
    OSCAR_AUTH_SECRET_NAME="$OSCAR_AUTH_SECRET_NAME" \
        NAMESPACE="$NAMESPACE" \
        OSCAR_AUTH_USER="$OSCAR_AUTH_USER" \
        OSCAR_AUTH_PASSWORD="$OSCAR_AUTH_PASSWORD" \
        OSCAR_AUTH_TOKEN="$OSCAR_AUTH_TOKEN" \
        python3 -c '
import base64, json, os

def b64(val):
    return base64.b64encode(val.encode("utf-8")).decode("ascii")

lines = [
    "apiVersion: v1",
    "kind: Secret",
    "type: Opaque",
    "metadata:",
    "  name: " + json.dumps(os.environ["OSCAR_AUTH_SECRET_NAME"]),
    "  namespace: " + json.dumps(os.environ["NAMESPACE"]),
    "  labels:",
    "    app.kubernetes.io/name: oscar-inferencemesh-epp",
    "    app.kubernetes.io/part-of: oscar-inferencemesh",
    "data:",
]
for key, env_name in [("auth_user", "OSCAR_AUTH_USER"), ("auth_password", "OSCAR_AUTH_PASSWORD"), ("auth_token", "OSCAR_AUTH_TOKEN")]:
    lines.append("  " + key + ": " + json.dumps(b64(os.environ.get(env_name, ""))))
print("\n".join(lines))
' | kubectl apply -f -
fi

export EPP_FEDERATION_SECRET_SHA256="none"
if [[ -n "$EPP_FEDERATED_CLUSTERS_FILE" ]]; then
    EXISTING_FED_DATA=$(kubectl -n "$NAMESPACE" get secret "$FEDERATION_SECRET_NAME" -o jsonpath='{.data}' 2> /dev/null || true)
    if [[ -n "$EXISTING_FED_DATA" && "$EXISTING_FED_DATA" != "{}" ]]; then
        EPP_FEDERATION_SECRET_SHA256=$(printf '%s' "$EXISTING_FED_DATA" | python3 -c '
import base64, hashlib, json, sys
raw = json.load(sys.stdin)
h = hashlib.sha256()
for k in sorted(raw):
    h.update(k.encode()); h.update(b"\x00"); h.update(base64.b64decode(raw[k])); h.update(b"\x00")
print(h.hexdigest())
')
        export EPP_FEDERATION_SECRET_SHA256
    fi
fi

# 3. Always apply EPP Deployment, Service, and RBAC (kubectl apply reconciles drift idempotently)
log_step "3. Applying EPP Deployment, Service & RBAC manifests..."
if [[ ! -f "$EPP_YAML" ]]; then
    log_err "Manifest file not found: $EPP_YAML"
    exit 1
fi

EPP_ENVSUBST_VARS='${NAMESPACE} ${EPP_GRPC_PORT} ${EPP_HTTP_PORT} ${EPP_REPLICAS} ${EPP_AUTH_SECRET_SHA256} ${EPP_FEDERATION_SECRET_SHA256} ${EPP_IMAGE} ${EPP_LEADER_ELECTION} ${EPP_FEDERATED_CLUSTERS_FILE} ${EPP_ROUTING_MODE} ${EPP_WEIGHT_KV} ${EPP_WEIGHT_WAITING} ${EPP_WEIGHT_RUNNING} ${EPP_METRICS_TIMEOUT_SEC} ${EPP_METRICS_MAX_AGE_SEC} ${EPP_AUTOSCALER_MODE} ${EPP_KV_CACHE_THRESHOLD} ${EPP_KV_CACHE_DOWNSCALE_THRESHOLD} ${EPP_QUEUE_THRESHOLD} ${EPP_QUEUE_DOWNSCALE_THRESHOLD} ${EPP_SCALE_UP_COOLDOWN_SEC} ${EPP_SCALE_DOWN_COOLDOWN_SEC} ${EPP_RECONCILE_INTERVAL_SEC} ${EPP_WORKER_WAIT_TIMEOUT_SEC} ${OSCAR_ENDPOINT} ${OSCAR_CLUSTER_ID} ${OSCAR_VERIFY_SSL}'
envsubst "$EPP_ENVSUBST_VARS" < "$EPP_YAML" | kubectl apply -f -

# 4. Conditional PodDisruptionBudget (only when replicas >= 2 to avoid blocking drains)
if ((EPP_REPLICAS >= 2)); then
    log_info "Applying PodDisruptionBudget '$EPP_PDB_NAME' (minAvailable: 1, replicas=$EPP_REPLICAS)..."
    kubectl apply -f - << EOF
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: ${EPP_PDB_NAME}
  namespace: ${NAMESPACE}
  labels:
    app.kubernetes.io/name: oscar-inferencemesh-epp
    app.kubernetes.io/part-of: oscar-inferencemesh
spec:
  minAvailable: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: oscar-inferencemesh-epp
EOF
else
    kubectl delete poddisruptionbudget "$EPP_PDB_NAME" -n "$NAMESPACE" --ignore-not-found=true
fi

if [[ "$FORCE" == true ]]; then
    log_info "Forcing EPP rollout restart (--force)..."
    kubectl -n "$NAMESPACE" rollout restart deployment/oscar-inferencemesh-epp
fi

log_info "Waiting for EPP rollout..."
kubectl -n "$NAMESPACE" rollout status deployment/oscar-inferencemesh-epp --timeout=120s
log_info "EPP is successfully deployed and running in namespace '$NAMESPACE' (replicas=$EPP_REPLICAS, http=$EPP_HTTP_PORT, grpc=$EPP_GRPC_PORT)."
