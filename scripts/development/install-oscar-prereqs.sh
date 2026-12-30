#!/usr/bin/env bash
# install-oscar-prereqs.sh: Install local development prerequisites for OSCAR Kind clusters.
#
# Usage: sudo ./install-oscar-prereqs.sh
# Installs Docker, kubectl (v1.33.1), Kind (v0.27.0), Helm v3, envsubst, repairs unreachable
# Docker daemon DNS (172.17.0.1), and ensures localhost.direct resolves to 127.0.0.1.
# Key env vars: SUDO_USER, USER (used to add the non-root caller to the docker group).
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=utils/logger.sh
source "$SCRIPT_DIR/utils/logger.sh"

# Replace unreachable 172.17.0.1 DNS entries in Docker's daemon.json and restart Docker if changed.
fix_docker_daemon_dns() {
    local daemon_json="${1:-/etc/docker/daemon.json}"
    local needs_fix=false

    if [ ! -f "$daemon_json" ]; then
        return 0
    fi

    if command -v python3 &> /dev/null; then
        local py_rc=0
        python3 - "$daemon_json" << 'EOF' || py_rc=$?
import json
import os
import stat
import sys
import tempfile

path = sys.argv[1]
try:
    with open(path, "r", encoding="utf-8") as f:
        data = json.load(f)
except (OSError, ValueError):
    sys.exit(2)

if not isinstance(data, dict):
    sys.exit(2)

dns = data.get("dns")
if not isinstance(dns, list) or "172.17.0.1" not in dns:
    sys.exit(3)

if dns == ["172.17.0.1"]:
    new_dns = ["1.1.1.1", "8.8.8.8"]
else:
    new_dns = []
    for entry in dns:
        candidates = ["1.1.1.1", "8.8.8.8"] if entry == "172.17.0.1" else [entry]
        for item in candidates:
            if item not in new_dns:
                new_dns.append(item)

data["dns"] = new_dns
orig_mode = stat.S_IMODE(os.stat(path).st_mode)
target_dir = os.path.dirname(os.path.abspath(path))
fd, tmp_path = tempfile.mkstemp(dir=target_dir, prefix=".daemon.json.")
try:
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        json.dump(data, f, indent=4)
        f.write("\n")
    os.chmod(tmp_path, orig_mode)
    os.replace(tmp_path, path)
except BaseException:
    if os.path.exists(tmp_path):
        os.unlink(tmp_path)
    raise
EOF
        if [ "$py_rc" -eq 0 ]; then
            needs_fix=true
        elif [ "$py_rc" -eq 2 ]; then
            log_warn "Skipping Docker DNS fix: invalid JSON in $daemon_json."
            return 0
        elif [ "$py_rc" -eq 3 ]; then
            return 0
        else
            return "$py_rc"
        fi
    else
        if grep -Eq '"dns"[[:space:]]*:[[:space:]]*\[[^]]*"172\.17\.0\.1"[^]]*\]' "$daemon_json" 2> /dev/null; then
            local before_hash after_hash
            before_hash=$(sha256sum "$daemon_json" | awk '{print $1}')
            sed -i -E 's/"dns"[[:space:]]*:[[:space:]]*\[[[:space:]]*"172\.17\.0\.1"[[:space:]]*\]/"dns": ["1.1.1.1", "8.8.8.8"]/' "$daemon_json"
            after_hash=$(sha256sum "$daemon_json" | awk '{print $1}')
            if [ "$before_hash" != "$after_hash" ]; then
                needs_fix=true
            else
                log_warn "Skipping Docker DNS fix: install python3 to rewrite multi-entry dns arrays in $daemon_json."
            fi
        fi
    fi

    if [ "$needs_fix" = true ]; then
        log_warn "Fixed unreachable DNS (172.17.0.1) in $daemon_json to [1.1.1.1, 8.8.8.8]. Restarting Docker..."
        systemctl restart docker 2> /dev/null || true
    fi
}

PREREQ_TMP_DIR=""

# Verify root privileges, install missing tools, fix Docker DNS, and configure /etc/hosts.
main() {
    # Require root/sudo privileges
    if [ "$EUID" -ne 0 ]; then
        log_err "Please run this script with sudo: sudo $0"
        exit 1
    fi

    PREREQ_TMP_DIR=$(mktemp -d)
    trap 'if [ -n "${PREREQ_TMP_DIR:-}" ]; then rm -rf "$PREREQ_TMP_DIR"; fi' EXIT

    # Fallback safely when neither SUDO_USER nor USER is set (e.g. minimal container environments)
    ACTUAL_USER="${SUDO_USER:-${USER:-$(id -un 2> /dev/null || echo '')}}"

    # 1. Architecture detection (amd64 / arm64)
    ARCH=$(uname -m)
    case "$ARCH" in
        x86_64) BIN_ARCH="amd64" ;;
        aarch64) BIN_ARCH="arm64" ;;
        *)
            log_err "Unsupported architecture: $ARCH"
            exit 1
            ;;
    esac
    log_info "Detected architecture: $ARCH ($BIN_ARCH)"

    # 2. Install Docker via detected package manager (capability detection)
    if command -v docker &> /dev/null; then
        log_info "Docker is already installed."
    else
        log_info "Installing Docker via package manager..."
        if command -v pacman &> /dev/null; then
            pacman -Sy --noconfirm curl ca-certificates docker gettext
        elif command -v apt-get &> /dev/null; then
            apt-get update -y && apt-get install -y ca-certificates curl docker.io gettext-base
        elif command -v dnf &> /dev/null; then
            dnf install -y curl ca-certificates moby-engine gettext
        else
            log_err "No supported package manager found (pacman, apt-get, or dnf)."
            exit 1
        fi

        # Enable systemd service if running on a booted systemd host (skipped in standard containers)
        if [ -d /run/systemd/system ] && command -v systemctl &> /dev/null; then
            systemctl enable --now docker || true
        fi

        if [ -n "$ACTUAL_USER" ] && [ "$ACTUAL_USER" != "root" ]; then
            usermod -aG docker "$ACTUAL_USER" || true
            log_warn "Added user '$ACTUAL_USER' to docker group. Run 'newgrp docker' or re-login to apply changes."
        fi
    fi

    # Fix internal Docker DNS in daemon.json only if the dns array actually contains 172.17.0.1
    fix_docker_daemon_dns /etc/docker/daemon.json

    # Ensure curl is available for standalone binary downloads
    if ! command -v curl &> /dev/null; then
        log_err "curl is required to download binaries but is not installed."
        exit 1
    fi

    # 3. Install kubectl matching OSCAR kindest/node version (v1.33.1)
    TARGET_KUBECTL_VERSION="v1.33.1"
    need_kubectl=false
    if command -v kubectl &> /dev/null; then
        installed_ver=$(kubectl version --client 2> /dev/null | grep -oE 'v1\.[0-9]+' | head -n 1 || echo "")
        if [ "$installed_ver" != "v1.33" ]; then
            log_warn "Current kubectl version ($installed_ver) differs from OSCAR cluster ($TARGET_KUBECTL_VERSION). Updating..."
            need_kubectl=true
        else
            log_info "kubectl $TARGET_KUBECTL_VERSION is already installed."
        fi
    else
        need_kubectl=true
    fi

    if [ "$need_kubectl" = true ]; then
        log_info "Installing kubectl $TARGET_KUBECTL_VERSION ($BIN_ARCH)..."
        curl -fsSL -o "$PREREQ_TMP_DIR/kubectl" "https://dl.k8s.io/release/${TARGET_KUBECTL_VERSION}/bin/linux/${BIN_ARCH}/kubectl"
        install -o root -g root -m 0755 "$PREREQ_TMP_DIR/kubectl" /usr/local/bin/kubectl
        rm -f "$PREREQ_TMP_DIR/kubectl"
        log_info "kubectl installed to /usr/local/bin/kubectl."
    fi

    # 4. Install Kind (official release binary)
    if command -v kind &> /dev/null; then
        log_info "Kind is already installed."
    else
        log_info "Installing Kind ($BIN_ARCH)..."
        KIND_VERSION="v0.27.0"
        curl -fsSL -o "$PREREQ_TMP_DIR/kind" "https://kind.sigs.k8s.io/dl/${KIND_VERSION}/kind-linux-${BIN_ARCH}"
        install -o root -g root -m 0755 "$PREREQ_TMP_DIR/kind" /usr/local/bin/kind
        rm -f "$PREREQ_TMP_DIR/kind"
        log_info "Kind installed."
    fi

    # 5. Install Helm (official installer script)
    if command -v helm &> /dev/null; then
        log_info "Helm is already installed."
    else
        log_info "Installing Helm..."
        curl -fsSL https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-3 | bash
        log_info "Helm installed."
    fi

    # 6. Ensure envsubst is available
    if command -v envsubst &> /dev/null; then
        log_info "envsubst is already installed."
    else
        log_info "Installing gettext for envsubst..."
        if command -v pacman &> /dev/null; then
            pacman -Sy --noconfirm gettext
        elif command -v apt-get &> /dev/null; then
            apt-get update -y && apt-get install -y gettext-base
        elif command -v dnf &> /dev/null; then
            dnf install -y gettext
        fi
        if ! command -v envsubst &> /dev/null; then
            log_err "envsubst is required but could not be installed automatically. Please install gettext manually."
            exit 1
        fi
    fi

    # 7. Ensure localhost.direct resolves locally without relying on external DNS
    if ! grep -qE '^[[:space:]]*[^#].*\blocalhost\.direct\b' /etc/hosts; then
        log_info "Adding localhost.direct mapping to /etc/hosts..."
        echo "127.0.0.1 localhost.direct" >> /etc/hosts
    fi

    log_info "All tools are verified and ready to use."
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
    main "$@"
fi
