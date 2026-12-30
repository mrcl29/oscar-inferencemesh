#!/usr/bin/env bash
# install-oscar-prereqs.test.sh: Offline unit tests for fix_docker_daemon_dns in install-oscar-prereqs.sh.
#
# Usage: ./install-oscar-prereqs.test.sh
# Stubs systemctl in a temporary directory and verifies DNS repair and restart behavior.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

mkdir -p "$TMP_DIR/bin"
cat > "$TMP_DIR/bin/systemctl" << 'FAKE_SYSTEMCTL'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$SYSTEMCTL_LOG"
FAKE_SYSTEMCTL
chmod +x "$TMP_DIR/bin/systemctl"

export PATH="$TMP_DIR/bin:$PATH"
export SYSTEMCTL_LOG="$TMP_DIR/systemctl.log"

# shellcheck source=install-oscar-prereqs.sh
source "$SCRIPT_DIR/install-oscar-prereqs.sh"

# Truncate the fake systemctl invocation log before a test case.
reset_log() {
    : > "$SYSTEMCTL_LOG"
}

# Fail the test case if the fake systemctl stub recorded any call.
assert_no_systemctl_calls() {
    local label="$1"
    if [ -s "$SYSTEMCTL_LOG" ]; then
        echo "FAIL [$label]: expected no systemctl calls, got: $(cat "$SYSTEMCTL_LOG")" >&2
        exit 1
    fi
}

# Fail the test case unless systemctl was invoked exactly once with "restart docker".
assert_single_restart() {
    local label="$1"
    local count
    count=$(wc -l < "$SYSTEMCTL_LOG" | tr -d ' ')
    if [ "$count" != "1" ] || [ "$(cat "$SYSTEMCTL_LOG")" != "restart docker" ]; then
        echo "FAIL [$label]: expected single 'restart docker', got: $(cat "$SYSTEMCTL_LOG")" >&2
        exit 1
    fi
}

# Case 1: bip contains 172.17.0.1/16, dns is already [1.1.1.1, 8.8.8.8] -> no change, no restart
case1="$TMP_DIR/daemon-bip-only.json"
cat > "$case1" << 'EOF'
{
    "log-driver": "json-file",
    "log-opts": { "max-size": "10m", "max-file": "5" },
    "dns": ["1.1.1.1", "8.8.8.8"],
    "bip": "172.17.0.1/16"
}
EOF
cp "$case1" "$case1.orig"
reset_log
fix_docker_daemon_dns "$case1"
cmp -s "$case1" "$case1.orig" || {
    echo "FAIL [bip-only]: file was unexpectedly modified" >&2
    exit 1
}
assert_no_systemctl_calls "bip-only"

# Case 2: dns is ["172.17.0.1"] and bip is "172.17.0.1/16" -> fix dns, keep bip, restart once
case2="$TMP_DIR/daemon-fix-single.json"
cat > "$case2" << 'EOF'
{
    "dns": ["172.17.0.1"],
    "bip": "172.17.0.1/16"
}
EOF
reset_log
fix_docker_daemon_dns "$case2"
python3 - "$case2" << 'EOF'
import json, sys
with open(sys.argv[1], "r", encoding="utf-8") as f:
    data = json.load(f)
assert data["dns"] == ["1.1.1.1", "8.8.8.8"], data
assert data["bip"] == "172.17.0.1/16", data
EOF
assert_single_restart "fix-single"

# Case 3: multiline dns array with 172.17.0.1 and 9.9.9.9 -> preserve 9.9.9.9, restart once
case3="$TMP_DIR/daemon-multiline.json"
cat > "$case3" << 'EOF'
{
    "dns": [
        "172.17.0.1",
        "9.9.9.9"
    ]
}
EOF
reset_log
fix_docker_daemon_dns "$case3"
python3 - "$case3" << 'EOF'
import json, sys
with open(sys.argv[1], "r", encoding="utf-8") as f:
    data = json.load(f)
assert data["dns"] == ["1.1.1.1", "8.8.8.8", "9.9.9.9"], data
EOF
assert_single_restart "multiline"

# Case 4: missing file -> return 0, no restart
reset_log
fix_docker_daemon_dns "$TMP_DIR/does-not-exist.json"
assert_no_systemctl_calls "missing-file"

# Case 5: invalid JSON -> return 0, file untouched, no restart
case5="$TMP_DIR/daemon-invalid.json"
printf '{ invalid json\n' > "$case5"
cp "$case5" "$case5.orig"
reset_log
fix_docker_daemon_dns "$case5"
cmp -s "$case5" "$case5.orig" || {
    echo "FAIL [invalid-json]: file was unexpectedly modified" >&2
    exit 1
}
assert_no_systemctl_calls "invalid-json"

# Non-Python fallback: build a minimal PATH containing only core utilities and fake systemctl.
NO_PY_BIN="$TMP_DIR/no-py-bin"
mkdir -p "$NO_PY_BIN"
cp "$TMP_DIR/bin/systemctl" "$NO_PY_BIN/systemctl"
for tool in env bash grep sed sha256sum awk; do
    ln -s "$(command -v "$tool")" "$NO_PY_BIN/$tool"
done

# Case 6: non-Python fallback rewrites spaced single-entry 172.17.0.1 dns array and restarts once
case6="$TMP_DIR/daemon-fallback-single.json"
cat > "$case6" << 'EOF'
{
    "dns" : [ "172.17.0.1" ],
    "bip": "172.17.0.1/16"
}
EOF
reset_log
(
    export PATH="$NO_PY_BIN"
    if command -v python3 &> /dev/null; then
        echo "FAIL [fallback-setup]: python3 unexpectedly present in minimal PATH" >&2
        exit 1
    fi
    fix_docker_daemon_dns "$case6"
)
python3 - "$case6" << 'EOF'
import json, sys
with open(sys.argv[1], "r", encoding="utf-8") as f:
    data = json.load(f)
assert data["dns"] == ["1.1.1.1", "8.8.8.8"], data
assert data["bip"] == "172.17.0.1/16", data
EOF
assert_single_restart "fallback-single"

# Case 7: non-Python fallback leaves multi-entry dns array untouched and warns without restarting
case7="$TMP_DIR/daemon-fallback-multi.json"
cat > "$case7" << 'EOF'
{
    "dns": ["172.17.0.1", "9.9.9.9"]
}
EOF
cp "$case7" "$case7.orig"
reset_log
fallback_multi_out=$(
    export PATH="$NO_PY_BIN"
    fix_docker_daemon_dns "$case7" 2>&1
)
cmp -s "$case7" "$case7.orig" || {
    echo "FAIL [fallback-multi]: file was unexpectedly modified" >&2
    exit 1
}
assert_no_systemctl_calls "fallback-multi"
grep -q "python3" <<< "$fallback_multi_out" || {
    echo "FAIL [fallback-multi]: expected python3 warning, got: $fallback_multi_out" >&2
    exit 1
}

# Case 8: non-Python fallback ignores bip-only 172.17.0.1 and does not restart
case8="$TMP_DIR/daemon-fallback-bip-only.json"
cat > "$case8" << 'EOF'
{
    "dns": ["1.1.1.1", "8.8.8.8"],
    "bip": "172.17.0.1/16"
}
EOF
cp "$case8" "$case8.orig"
reset_log
(
    export PATH="$NO_PY_BIN"
    fix_docker_daemon_dns "$case8"
)
cmp -s "$case8" "$case8.orig" || {
    echo "FAIL [fallback-bip-only]: file was unexpectedly modified" >&2
    exit 1
}
assert_no_systemctl_calls "fallback-bip-only"

echo "install-oscar-prereqs tests passed"
