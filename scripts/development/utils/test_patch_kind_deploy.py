"""Offline unit tests for patch_kind_deploy.py."""

import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from patch_kind_deploy import patch_kind_deploy  # noqa: E402


SAMPLE_KIND_DEPLOY = """#!/usr/bin/env bash
use_knative="y"
local_reg="y"
if [ "$SKIP_PROMPTS" == "true" ]; then
    echo "[*] Running in non-interactive mode: Knative, local registry, OSCAR devel branch, and default storage backend ($STORAGE_BACKEND) enabled."
fi

createKindCluster(){
    echo -e "\\n[*] Creating kind cluster"
    kind create cluster --image kindest/node:v1.33.1 --config=$CONFIG_FILEPATH --name="$CLUSTER_NAME"

    if ! kubectl cluster-info --context "$KIND_CONTEXT" &> /dev/null; then
        echo -e "$RED[*]$END_COLOR Kind cluster not found."
        echo "Stopping execution ...."
        if [ -f $CONFIG_FILEPATH ]; then 
            rm $CONFIG_FILEPATH
        fi
        exit
    fi
    installCalico
}

waitForTraefik(){
            echo -e "\\n$RED[!]$END_COLOR Error: Timeout: Traefik pod status: $traefik_status"
            exit
}

# Local registry config
cat > $CONFIG_FILEPATH <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
- role: control-plane
  extraPortMappings:
  - containerPort: ${KIND_HTTP_CONTAINER_PORT}
    hostPort: ${HOST_HTTP_PORT}
    protocol: TCP
  - containerPort: ${KIND_HTTPS_CONTAINER_PORT}
    hostPort: ${HOST_HTTPS_PORT}
    protocol: TCP
  - containerPort: 31080
    hostPort: ${HOST_TRAEFIK_DASHBOARD_PORT}
    protocol: TCP
  - containerPort: ${HOST_MINIO_API_PORT}
    hostPort: ${HOST_MINIO_API_PORT}
    protocol: TCP
  - containerPort: ${HOST_MINIO_CONSOLE_PORT}
    hostPort: ${HOST_MINIO_CONSOLE_PORT}
    protocol: TCP
EOF

# Default config
cat > $CONFIG_FILEPATH <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
- role: control-plane
  extraPortMappings:
  - containerPort: ${KIND_HTTP_CONTAINER_PORT}
    hostPort: ${HOST_HTTP_PORT}
    protocol: TCP
  - containerPort: ${KIND_HTTPS_CONTAINER_PORT}
    hostPort: ${HOST_HTTPS_PORT}
    protocol: TCP
  - containerPort: 31080
    hostPort: ${HOST_TRAEFIK_DASHBOARD_PORT}
    protocol: TCP
EOF
"""


class PatchKindDeployTest(unittest.TestCase):
    """Unit tests verifying kind-deploy.sh patching behavior and idempotency."""

    def _write_and_patch(self, content: str) -> str:
        """Write sample script text to a temp file, run patch_kind_deploy, and return the result."""
        with tempfile.TemporaryDirectory() as tmpdir:
            path = os.path.join(tmpdir, "kind-deploy.sh")
            with open(path, "w", encoding="utf-8") as f:
                f.write(content)
            patch_kind_deploy(path)
            with open(path, "r", encoding="utf-8") as f:
                return f.read()

    def test_patches_all_sections_and_is_idempotent(self) -> None:
        """Verify all kind-deploy.sh patches apply cleanly and a second run produces no diff."""
        with tempfile.TemporaryDirectory() as tmpdir:
            path = os.path.join(tmpdir, "kind-deploy.sh")
            with open(path, "w", encoding="utf-8") as f:
                f.write(SAMPLE_KIND_DEPLOY)

            patch_kind_deploy(path)
            with open(path, "r", encoding="utf-8") as f:
                first_pass = f.read()

            # 0. Knative and local registry disabled for lean OSCAR + KServe cluster
            self.assertIn('use_knative="n"', first_pass)
            self.assertIn('local_reg="n"', first_pass)
            self.assertNotIn('use_knative="y"', first_pass)
            self.assertNotIn('local_reg="y"', first_pass)
            self.assertIn(
                "Traefik, KServe, and default storage backend ($STORAGE_BACKEND) enabled (Knative and local registry disabled).",
                first_pass,
            )

            # 1. Fail-fast kind create cluster
            self.assertIn(
                'if ! kind create cluster --image kindest/node:v1.33.1 --config=$CONFIG_FILEPATH --name="$CLUSTER_NAME"; then',
                first_pass,
            )
            self.assertIn("Failed to create Kind cluster.", first_pass)

            # 2. Existing DNS + apiserver retry loop preserved
            self.assertIn("Ensuring DNS resolver inside Kind node...", first_pass)
            self.assertIn(
                "Kind cluster apiserver not responding after 60 seconds.",
                first_pass,
            )

            # 3. Traefik timeout exits with code 1
            self.assertIn(
                'Error: Timeout: Traefik pod status: $traefik_status"\n            exit 1',
                first_pass,
            )

            # 4. Both extraPortMappings blocks have 30880->8080 and listenAddress on every entry
            self.assertEqual(first_pass.count("containerPort: 30880"), 2)
            # 2 blocks: (1 + 5) + (1 + 3) = 10 mappings total
            self.assertEqual(first_pass.count("  - containerPort:"), 10)
            self.assertEqual(first_pass.count('    listenAddress: "127.0.0.1"'), 10)

            # 5. Idempotency
            patch_kind_deploy(path)
            with open(path, "r", encoding="utf-8") as f:
                second_pass = f.read()
            self.assertEqual(first_pass, second_pass)

    def test_respects_existing_listen_address(self) -> None:
        """Verify existing listenAddress values are preserved while missing entries get 127.0.0.1."""
        custom = """  extraPortMappings:
  - containerPort: 30880
    hostPort: 8080
    listenAddress: "0.0.0.0"
    protocol: TCP
  - containerPort: 30080
    hostPort: 80
    protocol: TCP
"""
        patched = self._write_and_patch(custom)
        self.assertEqual(patched.count("containerPort: 30880"), 1)
        self.assertIn('    listenAddress: "0.0.0.0"', patched)
        self.assertEqual(patched.count('    listenAddress: "127.0.0.1"'), 1)

    def test_no_trailing_newline_before_listen_address(self) -> None:
        """Verify listenAddress starts on a new line even when the item lacks a trailing newline."""
        custom = "  extraPortMappings:   \n  - containerPort: 30080\n    hostPort: 80"
        patched = self._write_and_patch(custom)
        self.assertIn('    hostPort: 80\n    listenAddress: "127.0.0.1"\n', patched)
        self.assertIn("  - containerPort: 30880\n", patched)

    def test_then_without_trailing_space_and_multiple_kind_create(self) -> None:
        """Verify target1 matches without trailing space after then and all kind create calls wrap."""
        custom = """createFirst(){
    kind create cluster --name=a
    if ! kubectl cluster-info --context "$KIND_CONTEXT" &> /dev/null; then
        echo -e "$RED[*]$END_COLOR Kind cluster not found."
        echo "Stopping execution ...."
        if [ -f $CONFIG_FILEPATH ]; then
            rm $CONFIG_FILEPATH
        fi
        exit
    fi
}
createSecond(){
    kind create cluster --name=b
}
"""
        patched = self._write_and_patch(custom)
        self.assertIn("Ensuring DNS resolver inside Kind node...", patched)
        self.assertEqual(patched.count("if ! kind create cluster"), 2)
        self.assertIn("if ! kind create cluster --name=a; then", patched)
        self.assertIn("if ! kind create cluster --name=b; then", patched)

    def test_container_port_308801_does_not_suppress_30880_injection(self) -> None:
        """Verify containerPort: 308801 is not treated as already exposing port 30880."""
        custom = """  extraPortMappings:
  - containerPort: 308801
    hostPort: 8081
    protocol: TCP
"""
        patched = self._write_and_patch(custom)
        self.assertRegex(patched, r"containerPort:\s*30880\b")
        self.assertIn("containerPort: 308801", patched)
        self.assertEqual(patched.count('    listenAddress: "127.0.0.1"'), 2)


if __name__ == "__main__":
    unittest.main()
