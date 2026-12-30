#!/usr/bin/env python3
"""Offline unit tests for parse_model_manifest.py."""

from __future__ import annotations

import os
import subprocess
import sys
import tempfile
import unittest

SCRIPT_DIR = os.path.dirname(os.path.abspath(__file__))
SCRIPT_PATH = os.path.join(SCRIPT_DIR, "parse_model_manifest.py")
sys.path.insert(0, SCRIPT_DIR)

import parse_model_manifest  # noqa: E402


class ParseModelManifestTest(unittest.TestCase):
    """Unit tests covering shell quoting, cluster key selection, args parsing, and null safety."""

    def _write_yaml(self, tmpdir: str, content: str, name: str = "model.yml") -> str:
        path = os.path.join(tmpdir, name)
        with open(path, "w", encoding="utf-8") as f:
            f.write(content)
        return path

    def test_shell_injection_is_neutralized_under_eval(self) -> None:
        """Verify malicious YAML values cannot execute commands when eval'd in bash."""
        with tempfile.TemporaryDirectory() as tmpdir:
            marker = os.path.join(tmpdir, "pwned")
            payload = f"evil$(touch {marker}); `touch {marker}`"
            path = self._write_yaml(
                tmpdir,
                f"""functions:
  oscar:
    - local:
        name: "{payload}"
        kserve:
          storage_uri: "oci://example/$(touch {marker})"
          llm_inference:
            runtime_image: "img:1;touch {marker}"
          cpu: "2$(touch {marker})"
          memory: "4Gi'$(touch {marker})"
          args:
            - "--max-model-len"
            - "1024$(touch {marker})"
          env:
            VLLM_CPU_KVCACHE_SPACE: "2$(touch {marker})"
""",
            )
            output = subprocess.check_output(
                [sys.executable, SCRIPT_PATH, path], text=True
            )
            parsed = subprocess.check_output(
                [
                    "bash",
                    "-c",
                    'eval "$1"; printf "%s\\n" "$PARSED_MODEL_NAME" "$PARSED_STORAGE_URI" "$PARSED_MAX_MODEL_LEN"',
                    "--",
                    output,
                ],
                text=True,
            ).splitlines()
            self.assertFalse(os.path.exists(marker), "shell injection executed!")
            self.assertEqual(parsed[0], payload)
            self.assertEqual(parsed[1], f"oci://example/$(touch {marker})")
            self.assertEqual(parsed[2], f"1024$(touch {marker})")

    def test_non_local_cluster_key_and_local_preference(self) -> None:
        """Verify non-local cluster keys work and 'local' is preferred when present."""
        with tempfile.TemporaryDirectory() as tmpdir:
            edge_only = self._write_yaml(
                tmpdir,
                """functions:
  oscar:
    - edge-cluster:
        name: "edge-model"
        kserve:
          storage_uri: "oci://example/edge:latest"
          cpu: 4
          memory: 8Gi
""",
                "edge.yml",
            )
            vals = parse_model_manifest.parse_manifest(edge_only)
            self.assertEqual(vals["PARSED_MODEL_NAME"], "edge-model")
            self.assertEqual(vals["PARSED_STORAGE_URI"], "oci://example/edge:latest")
            self.assertEqual(vals["PARSED_CPU"], "4")
            self.assertEqual(vals["PARSED_MEMORY"], "8Gi")

            both = self._write_yaml(
                tmpdir,
                """functions:
  oscar:
    - edge-cluster:
        name: "edge-model"
      local:
        name: "local-model"
""",
                "both.yml",
            )
            vals_both = parse_model_manifest.parse_manifest(both)
            self.assertEqual(vals_both["PARSED_MODEL_NAME"], "local-model")

    def test_max_model_len_two_token_equals_and_exact_flag_matching(self) -> None:
        """Verify both --max-model-len forms parse and prefix-similar flags are ignored."""
        self.assertEqual(
            parse_model_manifest.parse_max_model_len(
                ["--max-model-len-foo=9999", "--max-model-len", "4096"], "2048"
            ),
            "4096",
        )
        self.assertEqual(
            parse_model_manifest.parse_max_model_len(
                ["--max-model-len-foo", "9999", "--max-model-len=8192"], "2048"
            ),
            "8192",
        )
        self.assertEqual(
            parse_model_manifest.parse_max_model_len(
                ["--max-model-len-foo=9999", "--max-model-len-bar", "7777"], "2048"
            ),
            "2048",
        )

    def test_yaml_null_sections_fall_back_safely(self) -> None:
        """Verify YAML null values in any nested section do not raise or crash."""
        cases = [
            "",
            "functions: null\n",
            "functions:\n  oscar: null\n",
            "functions:\n  oscar:\n    - null\n",
            "functions:\n  oscar:\n    - local: null\n",
            """functions:
  oscar:
    - local:
        name: null
        kserve:
          storage_uri: null
          llm_inference: null
          args: null
          env: null
""",
        ]
        with tempfile.TemporaryDirectory() as tmpdir:
            for idx, doc in enumerate(cases):
                with self.subTest(idx=idx):
                    path = self._write_yaml(tmpdir, doc, f"null_{idx}.yml")
                    vals = parse_model_manifest.parse_manifest(path)
                    self.assertEqual(vals["PARSED_MODEL_NAME"], "qwen2-5-05b-instruct")
                    self.assertEqual(vals["PARSED_MAX_MODEL_LEN"], "2048")


if __name__ == "__main__":
    unittest.main()
