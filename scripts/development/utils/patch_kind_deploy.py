#!/usr/bin/env python3
"""
Utility script to patch OSCAR's kind-deploy.sh for non-interactive execution,
fail-fast cluster creation, loopback-bound extraPortMappings (avoiding collisions
with interface-specific listeners like Tailscale on :443), resilient apiserver
readiness polling, and internal DNS resolution.
"""

import re
import sys


def disable_optional_non_interactive_components(content: str) -> str:
    """Disable Knative Serving and local Docker registry in non-interactive mode."""
    content = re.sub(
        r'^use_knative="y"$', 'use_knative="n"', content, flags=re.MULTILINE
    )
    content = re.sub(r'^local_reg="y"$', 'local_reg="n"', content, flags=re.MULTILINE)
    content = content.replace(
        'echo "[*] Running in non-interactive mode: Knative, local registry, OSCAR devel branch, and default storage backend ($STORAGE_BACKEND) enabled."',
        'echo "[*] Running in non-interactive mode: Traefik, KServe, and default storage backend ($STORAGE_BACKEND) enabled (Knative and local registry disabled)."',
    )
    return content


def wrap_kind_create_cluster(content: str) -> str:
    """Ensure every kind create cluster invocation exits immediately on failure instead of polling."""
    pattern = re.compile(r"^([ \t]*)(kind create cluster[^\n]*)$", re.MULTILINE)

    def _replace(match: re.Match[str]) -> str:
        indent, cmd = match.group(1), match.group(2)
        return (
            f"{indent}if ! {cmd}; then\n"
            f'{indent}    echo -e "$RED[!]$END_COLOR Failed to create Kind cluster."\n'
            f'{indent}    [ -f "$CONFIG_FILEPATH" ] && rm -f "$CONFIG_FILEPATH"\n'
            f"{indent}    exit 1\n"
            f"{indent}fi"
        )

    return pattern.sub(_replace, content)


def _ensure_listen_address_on_item(
    item_lines: list[str], item_indent: str = "  "
) -> list[str]:
    """Insert listenAddress: "127.0.0.1" into an extraPortMappings item if missing."""
    if any(re.match(r"^\s*listenAddress:", line) for line in item_lines):
        return item_lines

    listen_line = f'{item_indent}  listenAddress: "127.0.0.1"\n'
    for idx, line in enumerate(item_lines):
        if re.match(r"^\s*protocol:", line):
            return item_lines[:idx] + [listen_line] + item_lines[idx:]
    if item_lines and not item_lines[-1].endswith("\n"):
        item_lines = item_lines[:-1] + [item_lines[-1] + "\n"]
    return item_lines + [listen_line]


def patch_extra_port_mappings(content: str) -> str:
    """Add Envoy AI Gateway NodePort 30880->8080 and bind every mapping to 127.0.0.1."""
    lines = content.splitlines(keepends=True)
    result: list[str] = []
    i = 0

    while i < len(lines):
        line = lines[i]
        m = re.match(r"^([ \t]*)extraPortMappings:\s*$", line)
        if m:
            indent = m.group(1)
            item_prefix = f"{indent}- "
            cont_prefix = f"{indent}  "
            result.append(line)
            i += 1

            block_lines: list[str] = []
            while i < len(lines):
                curr = lines[i]
                if curr.startswith(item_prefix) or curr.startswith(cont_prefix):
                    block_lines.append(curr)
                    i += 1
                else:
                    break

            # Split the extraPortMappings block into individual YAML list items
            items: list[list[str]] = []
            current_item: list[str] = []
            for bl in block_lines:
                if bl.startswith(item_prefix):
                    if current_item:
                        items.append(current_item)
                    current_item = [bl]
                else:
                    current_item.append(bl)
            if current_item:
                items.append(current_item)

            has_30880 = any(
                re.search(r"\bcontainerPort:\s*30880\b", bl)
                for item in items
                for bl in item
            )
            if not has_30880:
                items.insert(
                    0,
                    [
                        f"{item_prefix}containerPort: 30880\n",
                        f"{cont_prefix}hostPort: 8080\n",
                        f'{cont_prefix}listenAddress: "127.0.0.1"\n',
                        f"{cont_prefix}protocol: TCP\n",
                    ],
                )

            for item in items:
                result.extend(_ensure_listen_address_on_item(item, item_indent=indent))
            continue

        result.append(line)
        i += 1

    return "".join(result)


def patch_kind_deploy(filepath: str) -> None:
    """Apply all non-interactive, fail-fast, DNS, and loopback port-mapping patches in place."""
    with open(filepath, "r", encoding="utf-8") as f:
        content = f.read()

    # 0. Disable Knative Serving and local Docker registry (not needed for OSCAR + KServe / oscar-im)
    content = disable_optional_non_interactive_components(content)

    # 1. Fail fast if kind create cluster fails
    content = wrap_kind_create_cluster(content)

    # 2. Inject DNS fix and retry loop in createKindCluster
    target1_pattern = re.compile(
        r'    if ! kubectl cluster-info --context "\$KIND_CONTEXT" &> /dev/null; then[ \t]*\n'
        r'        echo -e "\$RED\[\*\]\$END_COLOR Kind cluster not found\."[ \t]*\n'
        r'        echo "Stopping execution \.\.\.\."[ \t]*\n'
        r"        if \[ -f \$CONFIG_FILEPATH \]; then[ \t]*\n"
        r"            rm \$CONFIG_FILEPATH[ \t]*\n"
        r"        fi[ \t]*\n"
        r"        exit[ \t]*\n"
        r"    fi"
    )

    replacement1 = """    echo "[*] Ensuring DNS resolver inside Kind node..."
    docker exec "$CLUSTER_NAME-control-plane" bash -c "echo -e \\\"nameserver 1.1.1.1\\nnameserver 8.8.8.8\\\" > /etc/resolv.conf" 2>/dev/null || true
    echo "[*] Waiting for Kubernetes control plane to be responsive..."
    local ready=false
    for i in $(seq 1 30); do
        if kubectl cluster-info --context "$KIND_CONTEXT" &> /dev/null; then
            ready=true
            break
        fi
        sleep 2
    done
    if [ "$ready" != "true" ]; then
        echo -e "$RED[*]$END_COLOR Kind cluster apiserver not responding after 60 seconds."
        [ -f "$CONFIG_FILEPATH" ] && rm "$CONFIG_FILEPATH"
        exit 1
    fi"""

    content = target1_pattern.sub(lambda _m: replacement1, content)

    # 3. Ensure Traefik status timeout fails with exit 1 instead of continuing
    content = re.sub(
        r'(echo -e "\\n\$RED\[!\]\$END_COLOR Error: Timeout: Traefik pod status: \$traefik_status"\n[ \t]*exit)(?=[ \t]*(?:\n|$))',
        r"\1 1",
        content,
    )

    # 4. Expose Envoy AI Gateway NodePort (30880->8080) and bind all extraPortMappings to 127.0.0.1
    content = patch_extra_port_mappings(content)

    with open(filepath, "w", encoding="utf-8") as f:
        f.write(content)


if __name__ == "__main__":
    if len(sys.argv) < 2:
        print("Usage: patch_kind_deploy.py <path_to_kind_deploy.sh>", file=sys.stderr)
        sys.exit(1)
    patch_kind_deploy(sys.argv[1])
