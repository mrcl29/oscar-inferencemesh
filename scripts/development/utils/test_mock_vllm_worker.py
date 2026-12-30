#!/usr/bin/env python3
"""Offline unit tests for mock_vllm_worker.py."""

from __future__ import annotations

import json
import threading
import unittest
import urllib.request
from http.server import ThreadingHTTPServer

import mock_vllm_worker as m


class MockVLLMWorkerTest(unittest.TestCase):
    """Integration-style unit tests against an in-process mock_vllm_worker HTTP server."""

    def setUp(self) -> None:
        """Start an isolated mock vLLM worker server on an ephemeral localhost port."""
        self.state = m.WorkerState(
            pod_name="fg02-e2e-worker-a",
            pod_ip="10.244.0.10",
            model_name="fg02-e2e-mock",
        )
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), m.make_handler(self.state))
        self.port = self.server.server_address[1]
        self.base = f"http://127.0.0.1:{self.port}"
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    def tearDown(self) -> None:
        """Shut down the test HTTP server and join its background thread."""
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=2)

    def _get(self, path: str) -> tuple[int, str]:
        """Issue a GET request to the test server and return (status_code, text_body)."""
        with urllib.request.urlopen(f"{self.base}{path}") as resp:
            return resp.status, resp.read().decode("utf-8")

    def _post_json(
        self, path: str, payload: dict, headers: dict | None = None
    ) -> tuple[int, dict]:
        """POST a JSON payload to the test server and return (status_code, parsed_json)."""
        req = urllib.request.Request(
            f"{self.base}{path}",
            data=json.dumps(payload).encode("utf-8"),
            headers={"Content-Type": "application/json", **(headers or {})},
            method="POST",
        )
        with urllib.request.urlopen(req) as resp:
            return resp.status, json.loads(resp.read().decode("utf-8"))

    def test_health_and_metrics_control(self) -> None:
        """Verify /health, /_control/metrics updates, and Prometheus /metrics output."""
        status, body = self._get("/health")
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(body)["pod"], "fg02-e2e-worker-a")

        status, updated = self._post_json(
            "/_control/metrics", {"kv_cache": 0.9, "waiting": 8, "running": 4}
        )
        self.assertEqual(status, 200)
        self.assertAlmostEqual(updated["kv_cache"], 0.9)
        self.assertEqual(updated["waiting"], 8)

        status, metrics = self._get("/metrics")
        self.assertEqual(status, 200)
        self.assertIn(
            'vllm:kv_cache_usage_perc{engine="0",model_name="fg02-e2e-mock"} 0.900000',
            metrics,
        )
        self.assertIn(
            'vllm:num_requests_waiting{engine="0",model_name="fg02-e2e-mock"} 8.0',
            metrics,
        )
        self.assertIn(
            'vllm:num_requests_running{engine="0",model_name="fg02-e2e-mock"} 4.0',
            metrics,
        )

    def test_chat_completion_stats_and_reset(self) -> None:
        """Verify /v1/chat/completions records routing headers/IDs and /_control/reset clears stats."""
        status, resp = self._post_json(
            "/v1/chat/completions",
            {"model": "fg02-e2e-mock", "messages": [{"role": "user", "content": "hi"}]},
            headers={
                "x-request-id": "req-abc",
                "x-fg02-test-id": "fg02-t-1",
                "x-oscar-epp-selected-worker": "fg02-e2e-worker-a",
                "x-gateway-destination-endpoint": "10.244.0.10:8000",
            },
        )
        self.assertEqual(status, 200)
        self.assertEqual(
            resp["choices"][0]["message"]["content"],
            "served-by:fg02-e2e-worker-a:10.244.0.10",
        )

        _, stats_raw = self._get("/_control/stats")
        stats = json.loads(stats_raw)
        self.assertEqual(stats["total_requests"], 1)
        self.assertEqual(stats["request_ids"], ["req-abc"])
        self.assertEqual(stats["test_ids"], ["fg02-t-1"])
        self.assertEqual(
            stats["last_request_headers"]["x-oscar-epp-selected-worker"],
            "fg02-e2e-worker-a",
        )

        status, _ = self._post_json("/_control/reset", {})
        self.assertEqual(status, 200)
        _, stats_raw = self._get("/_control/stats")
        self.assertEqual(json.loads(stats_raw)["total_requests"], 0)


if __name__ == "__main__":
    unittest.main()
