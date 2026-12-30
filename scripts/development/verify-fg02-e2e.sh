#!/usr/bin/env bash
# verify-fg02-e2e.sh: Run Phase 2.2 (FG-02) E2E data-plane routing tests against a live cluster.
#
# Usage: ./verify-fg02-e2e.sh [--namespace NAME] [--gateway-url URL] [--gateway-name NAME]
#        [--live-model NAME] [--skip-live-model] [--fail-open-mode observe|strict]
#        [--mock-image IMAGE] [--keep] [--help]
# Covers telemetry-driven steering, load flips, EPP outage (FailOpen), 0-worker 503 handling,
# and optional live vLLM correlation using mock_vllm_worker.py pods.
set -Eeuo pipefail

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=utils/logger.sh
source "$SCRIPT_DIR/utils/logger.sh"

NAMESPACE="oscar-svc"
GATEWAY_URL="http://localhost:8080"
GATEWAY_NAME="envoy-ai-gateway"
EPP_DEPLOYMENT="oscar-inferencemesh-epp"
EPP_SERVICE="oscar-inferencemesh-epp"
EPP_GRPC_PORT="9002"
EPP_HTTP_PORT="9091"
LIVE_MODEL="qwen2-5-05b-instruct"
SKIP_LIVE_MODEL=false
FAIL_OPEN_MODE="observe"
MOCK_IMAGE="ghcr.io/grycap/kserve-vllm-openai-cpu:v0.22.1"
KEEP_RESOURCES=false

MOCK_MODEL="fg02-e2e-mock"
MOCK_CM="fg02-e2e-mock-server"
MOCK_POD_A="fg02-e2e-worker-a"
MOCK_POD_B="fg02-e2e-worker-b"
MOCK_POOL="fg02-e2e-mock-pool"
MOCK_ROUTE="fg02-e2e-mock-ai-route"
MOCK_SCRIPT="$SCRIPT_DIR/utils/mock_vllm_worker.py"

ORIG_EPP_REPLICAS=""
EPP_SCALED=false
TMP_DIR=""

# Print CLI usage instructions and test phase summary.
usage() {
    cat << EOF
Usage: $0 [OPTIONS]

Runs the Phase 2.2 (FG-02) end-to-end data-plane routing verification against
a live Kubernetes cluster with Envoy AI Gateway, InferencePool, and EPP.

Phases:
  A. Telemetry-driven steering (Worker B idle vs Worker A saturated) + spoof override
  B. Load flip steering (Worker A idle vs Worker B saturated)
  C. FailOpen delivery when EPP deployment is scaled to 0
  D. 503 Service Unavailable when 0 ready workers exist
  E. Live real vLLM correlation (unless --skip-live-model)

Options:
  --namespace NAME       Target namespace (default: $NAMESPACE)
  --gateway-url URL      Envoy AI Gateway HTTP URL (default: $GATEWAY_URL)
  --gateway-name NAME    Gateway resource name (default: $GATEWAY_NAME)
  --live-model NAME      Real vLLM model name for Phase E (default: $LIVE_MODEL)
  --skip-live-model      Skip Phase E live vLLM verification
  --fail-open-mode MODE  Phase C EPP outage handling: observe|strict
                         (default: $FAIL_OPEN_MODE; observe records EG v1.9.3
                         fail-closed HTTP 500 without failing the suite)
  --mock-image IMAGE     Container image with python3 for mock workers
                         (default: $MOCK_IMAGE)
  --keep                 Do not delete temporary fg02-e2e-* resources on exit
  --help, -h             Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --namespace)
            [[ $# -ge 2 ]] || {
                log_err "Option $1 requires a value."
                usage
                exit 1
            }
            NAMESPACE="$2"
            shift 2
            ;;
        --gateway-url)
            [[ $# -ge 2 ]] || {
                log_err "Option $1 requires a value."
                usage
                exit 1
            }
            GATEWAY_URL="$2"
            shift 2
            ;;
        --gateway-name)
            [[ $# -ge 2 ]] || {
                log_err "Option $1 requires a value."
                usage
                exit 1
            }
            GATEWAY_NAME="$2"
            shift 2
            ;;
        --live-model)
            [[ $# -ge 2 ]] || {
                log_err "Option $1 requires a value."
                usage
                exit 1
            }
            LIVE_MODEL="$2"
            shift 2
            ;;
        --skip-live-model)
            SKIP_LIVE_MODEL=true
            shift
            ;;
        --fail-open-mode)
            [[ $# -ge 2 ]] || {
                log_err "Option $1 requires a value."
                usage
                exit 1
            }
            FAIL_OPEN_MODE="$2"
            shift 2
            ;;
        --mock-image)
            [[ $# -ge 2 ]] || {
                log_err "Option $1 requires a value."
                usage
                exit 1
            }
            MOCK_IMAGE="$2"
            shift 2
            ;;
        --keep)
            KEEP_RESOURCES=true
            shift
            ;;
        --help | -h)
            usage
            exit 0
            ;;
        *)
            log_err "Unknown option: $1"
            usage
            exit 1
            ;;
    esac
done

# EXIT trap: restore EPP replicas, remove temporary fg02-e2e-* resources unless --keep, and delete TMP_DIR.
cleanup() {
    local exit_code=$?
    set +e
    if [[ "$EPP_SCALED" == "true" && -n "$ORIG_EPP_REPLICAS" ]]; then
        log_step "Restoring deployment/$EPP_DEPLOYMENT to $ORIG_EPP_REPLICAS replica(s)"
        kubectl -n "$NAMESPACE" scale "deployment/$EPP_DEPLOYMENT" --replicas="$ORIG_EPP_REPLICAS" > /dev/null 2>&1
        kubectl -n "$NAMESPACE" rollout status "deployment/$EPP_DEPLOYMENT" --timeout=120s > /dev/null 2>&1
    fi
    if [[ "$KEEP_RESOURCES" != "true" ]]; then
        kubectl -n "$NAMESPACE" delete aigatewayroute "$MOCK_ROUTE" --ignore-not-found=true > /dev/null 2>&1
        kubectl -n "$NAMESPACE" delete inferencepool "$MOCK_POOL" --ignore-not-found=true > /dev/null 2>&1
        kubectl -n "$NAMESPACE" delete pod "$MOCK_POD_A" "$MOCK_POD_B" --ignore-not-found=true --wait=false > /dev/null 2>&1
        kubectl -n "$NAMESPACE" delete configmap "$MOCK_CM" --ignore-not-found=true > /dev/null 2>&1
    else
        log_warn "--keep enabled: leaving temporary $MOCK_MODEL resources in namespace $NAMESPACE"
    fi
    if [[ -n "$TMP_DIR" && -d "$TMP_DIR" ]]; then
        rm -rf "$TMP_DIR"
    fi
    exit "$exit_code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Log an error message and exit with status 1.
fail() {
    log_err "$1"
    exit 1
}

# Fail immediately if the specified executable is missing from PATH.
require_bin() {
    if ! command -v "$1" &> /dev/null; then
        fail "Required binary '$1' not found in PATH."
    fi
}

# Wait until a namespaced Kubernetes resource reaches the given status condition.
wait_for_condition() {
    local kind="$1"
    local name="$2"
    local condition="$3"
    local timeout="${4:-60s}"
    kubectl -n "$NAMESPACE" wait --for="condition=$condition" "${kind}/${name}" --timeout="$timeout" > /dev/null
}

# Poll an InferencePool until both Accepted and ResolvedRefs parent conditions are True.
wait_for_inferencepool_ready() {
    local pool="$1"
    local deadline=$((SECONDS + 60))
    while ((SECONDS < deadline)); do
        local accepted resolved
        accepted=$(kubectl -n "$NAMESPACE" get inferencepool "$pool" -o jsonpath='{.status.parents[0].conditions[?(@.type=="Accepted")].status}' 2> /dev/null || true)
        resolved=$(kubectl -n "$NAMESPACE" get inferencepool "$pool" -o jsonpath='{.status.parents[0].conditions[?(@.type=="ResolvedRefs")].status}' 2> /dev/null || true)
        if [[ "$accepted" == "True" && "$resolved" == "True" ]]; then
            return 0
        fi
        sleep 2
    done
    kubectl -n "$NAMESPACE" describe inferencepool "$pool" >&2 || true
    fail "Timed out waiting for InferencePool '$pool' Accepted=True and ResolvedRefs=True"
}

# Poll an AIGatewayRoute until its Accepted condition is True.
wait_for_aigatewayroute_accepted() {
    local route="$1"
    local deadline=$((SECONDS + 60))
    while ((SECONDS < deadline)); do
        local accepted
        accepted=$(kubectl -n "$NAMESPACE" get aigatewayroute "$route" -o jsonpath='{.status.conditions[?(@.type=="Accepted")].status}' 2> /dev/null || true)
        if [[ "$accepted" == "True" ]]; then
            return 0
        fi
        sleep 2
    done
    kubectl -n "$NAMESPACE" describe aigatewayroute "$route" >&2 || true
    fail "Timed out waiting for AIGatewayRoute '$route' Accepted=True"
}

# Poll until the count of pods matching a label selector equals expected.
wait_for_pod_count() {
    local selector="$1"
    local expected="$2"
    local timeout_sec="${3:-60}"
    local deadline=$((SECONDS + timeout_sec))
    while ((SECONDS < deadline)); do
        local count
        count=$(kubectl -n "$NAMESPACE" get pods -l "$selector" --no-headers 2> /dev/null | wc -l | tr -d ' ')
        if [[ "$count" -eq "$expected" ]]; then
            return 0
        fi
        sleep 1
    done
    fail "Timed out waiting for $expected pod(s) matching selector '$selector'"
}

# Update synthetic kv_cache, waiting, and running gauges on a mock worker pod via /_control/metrics.
mock_set_metrics() {
    local pod="$1"
    local kv="$2"
    local waiting="$3"
    local running="$4"
    kubectl -n "$NAMESPACE" exec "$pod" -- python3 -c "
import json, urllib.request
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
req = urllib.request.Request(
    'http://127.0.0.1:8000/_control/metrics',
    data=json.dumps({'kv_cache': ${kv}, 'waiting': ${waiting}, 'running': ${running}}).encode(),
    headers={'Content-Type': 'application/json'},
    method='POST',
)
with opener.open(req, timeout=5) as resp:
    assert resp.status == 200
"
}

# Reset request counters and recorded IDs on a mock worker pod via /_control/reset.
mock_reset_stats() {
    local pod="$1"
    kubectl -n "$NAMESPACE" exec "$pod" -- python3 -c "
import urllib.request
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
req = urllib.request.Request('http://127.0.0.1:8000/_control/reset', data=b'{}', method='POST')
with opener.open(req, timeout=5) as resp:
    assert resp.status == 200
"
}

# Fetch JSON request stats and current gauge values from a mock worker pod via /_control/stats.
mock_get_stats() {
    local pod="$1"
    kubectl -n "$NAMESPACE" exec "$pod" -- python3 -c "
import urllib.request
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
with opener.open('http://127.0.0.1:8000/_control/stats', timeout=5) as resp:
    print(resp.read().decode())
"
}

# Query the EPP /verify HTTP endpoint from inside the EPP pod.
epp_get_verify() {
    kubectl -n "$NAMESPACE" exec "deployment/$EPP_DEPLOYMENT" -- wget -qO- "http://127.0.0.1:${EPP_HTTP_PORT}/verify"
}

# POST a chat completion request to the gateway, saving headers/body and printing the HTTP status code.
send_chat_request() {
    local model="$1"
    local test_id="$2"
    local extra_header="${3:-}"
    local max_time="${4:-45}"
    local body_file="$5"
    local hdr_file="$6"
    local curl_args=(
        -sS
        --connect-timeout 5
        --max-time "$max_time"
        -D "$hdr_file"
        -o "$body_file"
        -w '%{http_code}'
        -X POST "${GATEWAY_URL}/v1/chat/completions"
        -H "Content-Type: application/json"
        -H "x-ai-eg-model: ${model}"
        -H "x-request-id: ${test_id}"
        -H "x-fg02-test-id: ${test_id}"
    )
    if [[ -n "$extra_header" ]]; then
        curl_args+=(-H "$extra_header")
    fi
    curl_args+=(-d "{\"model\":\"${model}\",\"messages\":[{\"role\":\"user\",\"content\":\"ping\"}],\"max_tokens\":8}")
    curl "${curl_args[@]}"
}

# Extract the last value of a response header (case-insensitive) from a curl dump file.
get_header_value() {
    local hdr_file="$1"
    local key="$2"
    python3 -c '
import sys
path, key = sys.argv[1], sys.argv[2].lower()
found = ""
with open(path, "r", encoding="utf-8", errors="replace") as f:
    for line in f:
        if ":" not in line:
            continue
        k, v = line.split(":", 1)
        if k.strip().lower() == key:
            found = v.strip()
print(found)
' "$hdr_file" "$key"
}

# Assert a mock worker pod served expected_count requests and recorded every given test ID.
assert_stats() {
    local pod="$1"
    local expected_count="$2"
    shift 2
    local stats_json
    stats_json=$(mock_get_stats "$pod")
    python3 -c '
import json, sys
stats = json.loads(sys.argv[1])
pod = sys.argv[2]
expected = int(sys.argv[3])
expected_ids = sys.argv[4:]
actual = stats["total_requests"]
test_ids = stats["test_ids"]
if actual != expected:
    raise SystemExit(f"{pod}: total_requests={actual}, expected {expected} (test_ids={test_ids})")
for test_id in expected_ids:
    if test_id not in test_ids:
        raise SystemExit(f"{pod}: missing test_id {test_id} in {test_ids}")
print(f"OK {pod}: total_requests={actual} test_ids={test_ids}")
' "$stats_json" "$pod" "$expected_count" "$@"
}

# Assert a response header in a curl dump file matches the expected value (case-insensitive key).
assert_header_value() {
    local hdr_file="$1"
    local key="$2"
    local expected="$3"
    python3 -c '
import sys
path, key, expected = sys.argv[1], sys.argv[2].lower(), sys.argv[3]
found = None
with open(path, "r", encoding="utf-8", errors="replace") as f:
    for line in f:
        if ":" not in line:
            continue
        k, v = line.split(":", 1)
        if k.strip().lower() == key:
            found = v.strip()
if found != expected:
    raise SystemExit(f"header {key}={found!r}, expected {expected!r}")
' "$hdr_file" "$key" "$expected"
}

# Scrape vllm:prompt_tokens_total from a live vLLM worker pod via the EPP pod network.
get_live_prompt_tokens() {
    local pod_ip="$1"
    kubectl -n "$NAMESPACE" exec "deployment/$EPP_DEPLOYMENT" -- wget -qO- "http://${pod_ip}:8000/metrics" | python3 -c '
import sys
for line in sys.stdin:
    if line.startswith("vllm:prompt_tokens_total{"):
        print(line.strip().split()[-1])
        raise SystemExit(0)
raise SystemExit("vllm:prompt_tokens_total not found")
'
}

# ==================== 1. Preflight ====================
require_bin kubectl
require_bin curl
require_bin python3
[[ "$FAIL_OPEN_MODE" == "observe" || "$FAIL_OPEN_MODE" == "strict" ]] ||
    fail "Invalid --fail-open-mode '$FAIL_OPEN_MODE' (expected 'observe' or 'strict')"
[[ -f "$MOCK_SCRIPT" ]] || fail "Mock worker script not found: $MOCK_SCRIPT"
TMP_DIR=$(mktemp -d)

log_step "Preflight: verifying cluster, Gateway, and EPP"
kubectl cluster-info --request-timeout=10s > /dev/null || fail "Kubernetes cluster unreachable."
wait_for_condition gateway "$GATEWAY_NAME" Programmed 30s
wait_for_condition deployment "$EPP_DEPLOYMENT" Available 60s
ORIG_EPP_REPLICAS=$(kubectl -n "$NAMESPACE" get deployment "$EPP_DEPLOYMENT" -o jsonpath='{.spec.replicas}')
log_info "EPP deployment '$EPP_DEPLOYMENT' available (replicas=$ORIG_EPP_REPLICAS)"

# ==================== 2. Provision 2-Pod Synthetic Pool ====================
log_step "Provisioning synthetic 2-pod pool '$MOCK_MODEL' in namespace '$NAMESPACE'"
kubectl -n "$NAMESPACE" create configmap "$MOCK_CM" \
    --from-file="mock_vllm_worker.py=$MOCK_SCRIPT" \
    --dry-run=client -o yaml | kubectl apply -f - > /dev/null

kubectl -n "$NAMESPACE" delete pod "$MOCK_POD_A" "$MOCK_POD_B" --ignore-not-found=true > /dev/null 2>&1 || true

# Create or update a synthetic mock vLLM worker Pod backed by the mock_vllm_worker.py ConfigMap.
apply_mock_pod() {
    local pod_name="$1"
    cat << EOF | kubectl apply -f - > /dev/null
apiVersion: v1
kind: Pod
metadata:
  name: ${pod_name}
  namespace: ${NAMESPACE}
  labels:
    app.kubernetes.io/name: ${MOCK_MODEL}
    app.kubernetes.io/component: workload
    kserve.io/component: workload
    oscar-inferencemesh.io/e2e: fg02
spec:
  restartPolicy: Never
  containers:
    - name: mock-vllm
      image: ${MOCK_IMAGE}
      imagePullPolicy: IfNotPresent
      command: ["python3", "-u", "/app/mock_vllm_worker.py"]
      env:
        - name: POD_NAME
          valueFrom:
            fieldRef:
              fieldPath: metadata.name
        - name: POD_IP
          valueFrom:
            fieldRef:
              fieldPath: status.podIP
        - name: MODEL_NAME
          value: "${MOCK_MODEL}"
      ports:
        - containerPort: 8000
          protocol: TCP
      volumeMounts:
        - name: server-code
          mountPath: /app
          readOnly: true
      resources:
        requests:
          cpu: 50m
          memory: 64Mi
        limits:
          cpu: 500m
          memory: 256Mi
      readinessProbe:
        httpGet:
          path: /health
          port: 8000
        initialDelaySeconds: 1
        periodSeconds: 2
  volumes:
    - name: server-code
      configMap:
        name: ${MOCK_CM}
EOF
}

apply_mock_pod "$MOCK_POD_A"
apply_mock_pod "$MOCK_POD_B"

cat << EOF | kubectl apply -f - > /dev/null
apiVersion: inference.networking.k8s.io/v1
kind: InferencePool
metadata:
  name: ${MOCK_POOL}
  namespace: ${NAMESPACE}
  labels:
    app.kubernetes.io/name: ${MOCK_POOL}
    app.kubernetes.io/part-of: oscar-inferencemesh
    oscar-inferencemesh.io/e2e: fg02
spec:
  targetPorts:
    - number: 8000
  selector:
    matchLabels:
      app.kubernetes.io/name: ${MOCK_MODEL}
      kserve.io/component: workload
  endpointPickerRef:
    group: ""
    kind: Service
    name: ${EPP_SERVICE}
    port:
      number: ${EPP_GRPC_PORT}
    failureMode: FailOpen
---
apiVersion: aigateway.envoyproxy.io/v1beta1
kind: AIGatewayRoute
metadata:
  name: ${MOCK_ROUTE}
  namespace: ${NAMESPACE}
  labels:
    app.kubernetes.io/name: ${MOCK_ROUTE}
    app.kubernetes.io/part-of: oscar-inferencemesh
    oscar-inferencemesh.io/e2e: fg02
spec:
  parentRefs:
    - name: ${GATEWAY_NAME}
      namespace: ${NAMESPACE}
      kind: Gateway
      group: gateway.networking.k8s.io
  rules:
    - name: ${MOCK_MODEL}-rule
      matches:
        - headers:
            - name: x-ai-eg-model
              value: ${MOCK_MODEL}
      backendRefs:
        - group: inference.networking.k8s.io
          kind: InferencePool
          name: ${MOCK_POOL}
          weight: 1
EOF

wait_for_condition pod "$MOCK_POD_A" Ready 60s
wait_for_condition pod "$MOCK_POD_B" Ready 60s
wait_for_inferencepool_ready "$MOCK_POOL"
wait_for_aigatewayroute_accepted "$MOCK_ROUTE"

POD_A_IP=$(kubectl -n "$NAMESPACE" get pod "$MOCK_POD_A" -o jsonpath='{.status.podIP}')
POD_B_IP=$(kubectl -n "$NAMESPACE" get pod "$MOCK_POD_B" -o jsonpath='{.status.podIP}')
log_info "Mock workers Ready: $MOCK_POD_A=$POD_A_IP, $MOCK_POD_B=$POD_B_IP"

METRICS_MAX_AGE_SEC=$(epp_get_verify | python3 -c 'import json,sys; d=json.load(sys.stdin); print(max(1, int(d["config"]["metrics_max_age"]/1e9)))')
WAIT_REFRESH_SEC=$((METRICS_MAX_AGE_SEC + 2))
log_info "EPP metrics_max_age=${METRICS_MAX_AGE_SEC}s (flip wait=${WAIT_REFRESH_SEC}s)"

# Wait for ai-gateway-extproc sidecar to reload the bundled route config (5s watch interval).
log_info "Waiting for ai-gateway-extproc config bundle sync..."
route_ready=false
for attempt in $(seq 1 10); do
    warm_code=$(send_chat_request "$MOCK_MODEL" "fg02-warmup-${attempt}" "" 15 "$TMP_DIR/warm.body" "$TMP_DIR/warm.hdr" || echo "000")
    if [[ "$warm_code" == "200" ]]; then
        route_ready=true
        break
    fi
    sleep 2
done
[[ "$route_ready" == "true" ]] || fail "Timed out waiting for ai-gateway-extproc to sync route '$MOCK_ROUTE' (last HTTP $warm_code: $(cat "$TMP_DIR/warm.body" 2> /dev/null || true))"

# ==================== 3. Phase A: Steer to Worker B + Spoof Override ====================
log_step "Phase A: Steering to idle $MOCK_POD_B (saturating $MOCK_POD_A) + spoofed header override"
mock_set_metrics "$MOCK_POD_A" 0.90 8 4
mock_set_metrics "$MOCK_POD_B" 0.05 0 0
mock_reset_stats "$MOCK_POD_A"
mock_reset_stats "$MOCK_POD_B"

# Wait past EPP metrics cache TTL so the warmup request's snapshot does not mask Phase A gauges.
log_info "Waiting ${WAIT_REFRESH_SEC}s for EPP metrics cache refresh after warmup..."
sleep "$WAIT_REFRESH_SEC"

phase_a_ids=("fg02-a-1" "fg02-a-2" "fg02-a-3-spoof")
last_epp_req_id=""
for idx in "${!phase_a_ids[@]}"; do
    req_id="${phase_a_ids[$idx]}"
    extra=""
    if [[ "$req_id" == "fg02-a-3-spoof" ]]; then
        extra="x-gateway-destination-endpoint: ${POD_A_IP}:8000"
    fi
    body_f="$TMP_DIR/${req_id}.body"
    hdr_f="$TMP_DIR/${req_id}.hdr"
    code=$(send_chat_request "$MOCK_MODEL" "$req_id" "$extra" 30 "$body_f" "$hdr_f" || echo "000")
    [[ "$code" == "200" ]] || fail "Phase A request $req_id returned HTTP $code: $(cat "$body_f")"
    grep -q "served-by:${MOCK_POD_B}:${POD_B_IP}" "$body_f" || fail "Phase A request $req_id hit wrong pod: $(cat "$body_f")"
    assert_header_value "$hdr_f" "x-oscar-epp-selected-worker" "$MOCK_POD_B"
    assert_header_value "$hdr_f" "x-oscar-epp-telemetry" "fresh"
    last_epp_req_id=$(get_header_value "$hdr_f" "x-oscar-epp-request-id")
    log_info "Request $req_id (epp_req_id=$last_epp_req_id) -> HTTP 200, served-by:${MOCK_POD_B}:${POD_B_IP} (response headers verified)"
done

assert_stats "$MOCK_POD_B" 3 "${phase_a_ids[@]}"
assert_stats "$MOCK_POD_A" 0

verify_a=$(epp_get_verify)
python3 -c '
import json, sys
d = json.loads(sys.argv[1])
want = sys.argv[2]
got = d["picker"]["last_decision"]["selected_endpoint"]
if got != want:
    raise SystemExit(f"EPP /verify last_decision.selected_endpoint={got!r}, want {want!r}")
print(f"OK EPP /verify last_decision.selected_endpoint={got}")
' "$verify_a" "${POD_B_IP}:8000"

[[ -n "$last_epp_req_id" ]] || fail "Missing x-oscar-epp-request-id response header for fg02-a-3-spoof"
kubectl -n "$NAMESPACE" logs -l "app.kubernetes.io/name=${EPP_DEPLOYMENT}" --tail=30 | grep -q "Routed request_id=${last_epp_req_id} .* -> endpoint=${POD_B_IP}:8000" ||
    fail "EPP logs did not record expected routing decision for request_id=${last_epp_req_id}"
log_info "Phase A PASSED: all 3 requests (including spoofed header) delivered exclusively to $MOCK_POD_B"

# ==================== 4. Phase B: Flip Load to Worker A ====================
log_step "Phase B: Flipping load (saturating $MOCK_POD_B, freeing $MOCK_POD_A)"
mock_set_metrics "$MOCK_POD_A" 0.02 0 0
mock_set_metrics "$MOCK_POD_B" 0.92 9 4
mock_reset_stats "$MOCK_POD_A"
mock_reset_stats "$MOCK_POD_B"

log_info "Waiting ${WAIT_REFRESH_SEC}s for EPP metrics cache expiration..."
sleep "$WAIT_REFRESH_SEC"

phase_b_ids=("fg02-b-1" "fg02-b-2" "fg02-b-3")
for req_id in "${phase_b_ids[@]}"; do
    body_f="$TMP_DIR/${req_id}.body"
    hdr_f="$TMP_DIR/${req_id}.hdr"
    code=$(send_chat_request "$MOCK_MODEL" "$req_id" "" 30 "$body_f" "$hdr_f" || echo "000")
    [[ "$code" == "200" ]] || fail "Phase B request $req_id returned HTTP $code: $(cat "$body_f")"
    grep -q "served-by:${MOCK_POD_A}:${POD_A_IP}" "$body_f" || fail "Phase B request $req_id hit wrong pod: $(cat "$body_f")"
    assert_header_value "$hdr_f" "x-oscar-epp-selected-worker" "$MOCK_POD_A"
    assert_header_value "$hdr_f" "x-oscar-epp-telemetry" "fresh"
    log_info "Request $req_id -> HTTP 200, served-by:${MOCK_POD_A}:${POD_A_IP} (response headers verified)"
done

assert_stats "$MOCK_POD_A" 3 "${phase_b_ids[@]}"
assert_stats "$MOCK_POD_B" 0

verify_b=$(epp_get_verify)
python3 -c '
import json, sys
d = json.loads(sys.argv[1])
want = sys.argv[2]
got = d["picker"]["last_decision"]["selected_endpoint"]
if got != want:
    raise SystemExit(f"EPP /verify last_decision.selected_endpoint={got!r}, want {want!r}")
print(f"OK EPP /verify last_decision.selected_endpoint={got}")
' "$verify_b" "${POD_A_IP}:8000"
log_info "Phase B PASSED: load flip steered all 3 requests exclusively to $MOCK_POD_A"

# ==================== 5. Phase C: EPP Outage (FailOpen) & Recovery ====================
log_step "Phase C: Verifying EPP outage behavior (mode=$FAIL_OPEN_MODE) and recovery"
mock_reset_stats "$MOCK_POD_A"
mock_reset_stats "$MOCK_POD_B"

EPP_SCALED=true
kubectl -n "$NAMESPACE" scale "deployment/$EPP_DEPLOYMENT" --replicas=0 > /dev/null
wait_for_pod_count "app.kubernetes.io/name=${EPP_DEPLOYMENT}" 0 60

outage_200_count=0
outage_500_count=0
for i in 1 2; do
    req_id="fg02-c-failopen-${i}"
    body_f="$TMP_DIR/${req_id}.body"
    hdr_f="$TMP_DIR/${req_id}.hdr"
    code=$(send_chat_request "$MOCK_MODEL" "$req_id" "" 30 "$body_f" "$hdr_f" || echo "000")
    if [[ "$code" == "200" ]] && grep -q "served-by:" "$body_f"; then
        outage_200_count=$((outage_200_count + 1))
        log_info "Outage request $req_id -> HTTP 200 ($(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["choices"][0]["message"]["content"])' "$body_f"))"
    elif [[ "$code" == "500" ]]; then
        outage_500_count=$((outage_500_count + 1))
        log_warn "Outage request $req_id -> HTTP 500 (body='$(cat "$body_f")')"
    else
        fail "Phase C request $req_id returned unexpected HTTP $code: $(cat "$body_f")"
    fi
done

if [[ "$outage_200_count" -eq 2 ]]; then
    stats_a=$(mock_get_stats "$MOCK_POD_A")
    stats_b=$(mock_get_stats "$MOCK_POD_B")
    python3 -c '
import json, sys
a = json.loads(sys.argv[1])["total_requests"]
b = json.loads(sys.argv[2])["total_requests"]
if a + b != 2:
    raise SystemExit(f"expected 2 total FailOpen requests across workers, got A={a}, B={b}")
print(f"OK FailOpen total worker requests: A={a} + B={b} = 2")
' "$stats_a" "$stats_b"
    log_info "Phase C (outage): FailOpen active (HTTP 200 delivered to workers while EPP=0)"
elif [[ "$FAIL_OPEN_MODE" == "observe" && "$outage_500_count" -eq 2 ]]; then
    log_warn "Phase C (outage): Envoy returned HTTP 500 while EPP=0 (expected known Envoy Gateway v1.9.3 limitation: InferencePool failureMode=FailOpen is translated as ORIGINAL_DST + ext_proc without failure_mode_allow=true, yielding ext_proc_error_gRPC_error_14)."
else
    fail "Phase C failed in mode='$FAIL_OPEN_MODE' (http_200=$outage_200_count, http_500=$outage_500_count)"
fi

kubectl -n "$NAMESPACE" scale "deployment/$EPP_DEPLOYMENT" --replicas="$ORIG_EPP_REPLICAS" > /dev/null
kubectl -n "$NAMESPACE" rollout status "deployment/$EPP_DEPLOYMENT" --timeout=120s > /dev/null
EPP_SCALED=false

rec_body="$TMP_DIR/fg02-c-recovered.body"
rec_hdr="$TMP_DIR/fg02-c-recovered.hdr"
rec_code="000"
for attempt in $(seq 1 10); do
    rec_code=$(send_chat_request "$MOCK_MODEL" "fg02-c-recovered-${attempt}" "" 30 "$rec_body" "$rec_hdr" || echo "000")
    if [[ "$rec_code" == "200" ]]; then
        break
    fi
    sleep 1
done
[[ "$rec_code" == "200" ]] || fail "Phase C post-recovery request returned HTTP $rec_code: $(cat "$rec_body")"
rec_worker=$(get_header_value "$rec_hdr" "x-oscar-epp-selected-worker")
[[ "$rec_worker" == "$MOCK_POD_A" || "$rec_worker" == "$MOCK_POD_B" ]] ||
    fail "Phase C post-recovery missing valid x-oscar-epp-selected-worker header (got '$rec_worker')"
log_info "Phase C PASSED: clean recovery to HTTP 200 after EPP restored (selected_worker=$rec_worker)"

# ==================== 6. Phase D: 503 with 0 Ready Workers ====================
log_step "Phase D: Verifying HTTP 503 from EPP when 0 ready workers exist"
kubectl -n "$NAMESPACE" delete pod "$MOCK_POD_A" "$MOCK_POD_B" --ignore-not-found=true > /dev/null
wait_for_pod_count "app.kubernetes.io/name=${MOCK_MODEL}" 0 60

body_d="$TMP_DIR/fg02-d-zero.body"
hdr_d="$TMP_DIR/fg02-d-zero.hdr"
start_ts=$(date +%s)
code_d=$(send_chat_request "$MOCK_MODEL" "fg02-d-zero-workers" "" 45 "$body_d" "$hdr_d" || echo "000")
elapsed_d=$(($(date +%s) - start_ts))
body_d_text=$(cat "$body_d")
log_info "Phase D response: HTTP ${code_d} in ${elapsed_d}s, body='${body_d_text}'"
[[ "$code_d" == "503" ]] || fail "Phase D expected HTTP 503 with 0 workers, got $code_d (body='$body_d_text')"
grep -q "no ready inference workers available" "$body_d" ||
    fail "Phase D expected EPP 503 body 'no ready inference workers available', got '$body_d_text'"
kubectl -n "$NAMESPACE" logs -l "app.kubernetes.io/name=${EPP_DEPLOYMENT}" --tail=20 | grep -qE "Returning 503 for model '${MOCK_MODEL}'.*no_ready_workers" ||
    fail "Phase D: EPP logs did not record Returning 503 / no_ready_workers for '$MOCK_MODEL'"
log_info "Phase D PASSED: EPP returned HTTP 503 ('no ready inference workers available') with 0 ready workers"

# ==================== 7. Phase E: Live Real vLLM Correlation ====================
if [[ "$SKIP_LIVE_MODEL" == "true" ]]; then
    log_warn "Phase E skipped (--skip-live-model)"
else
    live_pod=$(kubectl -n "$NAMESPACE" get pods -l "app.kubernetes.io/name=${LIVE_MODEL},kserve.io/component=workload" -o jsonpath='{.items[0].metadata.name}' 2> /dev/null || true)
    if [[ -z "$live_pod" ]]; then
        log_warn "Phase E skipped: no live worker pod found for model '$LIVE_MODEL'"
    else
        log_step "Phase E: Live real vLLM correlation against '$LIVE_MODEL' ($live_pod)"
        live_ip=$(kubectl -n "$NAMESPACE" get pod "$live_pod" -o jsonpath='{.status.podIP}')
        tokens_before=$(get_live_prompt_tokens "$live_ip")
        logs_before=$(kubectl -n "$NAMESPACE" logs "$live_pod" -c main | wc -l | tr -d ' ')

        body_e="$TMP_DIR/fg02-e-live.body"
        hdr_e="$TMP_DIR/fg02-e-live.hdr"
        code_e=$(send_chat_request "$LIVE_MODEL" "fg02-e-live-1" "" 60 "$body_e" "$hdr_e" || echo "000")
        [[ "$code_e" == "200" ]] || fail "Phase E live vLLM request returned HTTP $code_e: $(cat "$body_e")"

        tokens_after=$(get_live_prompt_tokens "$live_ip")
        python3 -c '
import sys
b, a = float(sys.argv[1]), float(sys.argv[2])
if a <= b:
    raise SystemExit(f"expected prompt_tokens_total to increase: before={b}, after={a}")
print(f"OK live vLLM prompt_tokens_total: {b} -> {a}")
' "$tokens_before" "$tokens_after"

        assert_header_value "$hdr_e" "x-oscar-epp-selected-worker" "$live_pod"
        assert_header_value "$hdr_e" "x-oscar-epp-telemetry" "fresh"
        verify_e=$(epp_get_verify)
        python3 -c '
import json, sys
d = json.loads(sys.argv[1])
want = sys.argv[2]
got = d["picker"]["last_decision"]["selected_endpoint"]
if got != want:
    raise SystemExit(f"EPP /verify last_decision.selected_endpoint={got!r}, want {want!r}")
print(f"OK EPP /verify last_decision.selected_endpoint={got}")
' "$verify_e" "${live_ip}:8000"

        new_logs=$(kubectl -n "$NAMESPACE" logs "$live_pod" -c main | tail -n +"$((logs_before + 1))")
        grep -q 'POST /v1/chat/completions HTTP/1.1" 200 OK' <<< "$new_logs" ||
            fail "Phase E: expected vLLM access log line for /v1/chat/completions 200 OK"
        log_info "Phase E PASSED: live vLLM pod '$live_pod' ($live_ip) served request matched by EPP"
    fi
fi

log_step "FG-02 E2E verification completed successfully"
