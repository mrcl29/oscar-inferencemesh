"""Deterministic local SSE fixture tests for benchmarks/streaming_ttft.py and run_matrix.py."""

from __future__ import annotations

from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
import tempfile
import threading
import time
import unittest

import run_matrix
import streaming_ttft


def _start_server(handler_cls):
    """Start a threaded localhost HTTP server on an ephemeral port and return it with its chat URL."""
    server = ThreadingHTTPServer(("127.0.0.1", 0), handler_cls)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    host, port = server.server_address
    return server, f"http://{host}:{port}/v1/chat/completions"


class StreamingTTFTTests(unittest.TestCase):
    """Unit tests covering SSE parsing, failure accounting, redaction, and matrix outputs."""

    def test_ttft_ignores_headers_role_empty_and_usage_chunks(self) -> None:
        """Verify TTFT waits for the first non-empty token delta and ignores metadata frames."""

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("x-oscar-epp-selected-worker", "worker-a")
                self.send_header("x-oscar-epp-selected-cluster", "cluster-a")
                self.send_header("x-oscar-epp-mode", "composite_score")
                self.send_header("x-oscar-epp-telemetry", "fresh")
                self.end_headers()
                self.wfile.write(b": keepalive\n\n")
                self.wfile.write(
                    b'data: {"id":"c1","choices":[{"delta":{"role":"assistant"}}]}\n\n'
                )
                self.wfile.write(
                    b'data: {"id":"c1","choices":[{"delta":{"content":""}}]}\n\n'
                )
                self.wfile.flush()
                time.sleep(0.12)
                self.wfile.write(
                    b'data: {"id":"c1","choices":[{"delta":{"content":"Hello"}}]}\n\n'
                )
                self.wfile.flush()
                time.sleep(0.04)
                self.wfile.write(
                    b'data: {"id":"c1","choices":[{"delta":{"content":" world"}}]}\n\n'
                )
                self.wfile.write(
                    b'data: {"id":"c1","choices":[],"usage":{"completion_tokens":12}}\n\n'
                )
                self.wfile.write(b"data: [DONE]\n\n")
                self.wfile.flush()

            def log_message(self, format, *args):
                return

        srv, url = _start_server(Handler)
        try:
            report = streaming_ttft.run_benchmark(
                url=url,
                model="qwen2-5-05b-instruct",
                scenario="fixture",
                routing_mode="composite_score",
                repetitions=1,
            )
        finally:
            srv.shutdown()
            srv.server_close()

        self.assertEqual(report["summary"]["successful_requests"], 1)
        sample = report["samples"][0]
        self.assertTrue(sample["ok"])
        self.assertGreaterEqual(sample["ttft_ms"], 100.0)
        self.assertLess(sample["header_latency_ms"], sample["ttft_ms"] - 50.0)
        self.assertGreaterEqual(sample["tpot_ms"], 25.0)
        self.assertEqual(sample["token_chunks"], 2)
        self.assertEqual(sample["output_tokens"], 12)
        self.assertGreaterEqual(sample["metadata_chunks_ignored"], 3)
        self.assertEqual(sample["selected_worker"], "worker-a")
        self.assertEqual(sample["selected_cluster"], "cluster-a")
        self.assertEqual(sample["epp_mode"], "composite_score")

    def test_truncated_stream_is_counted_never_dropped(self) -> None:
        """Verify streams ending before [DONE] are recorded as truncated_stream failures."""
        counter = {"n": 0}
        lock = threading.Lock()

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                with lock:
                    counter["n"] += 1
                    n = counter["n"]
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.end_headers()
                self.wfile.write(
                    b'data: {"id":"c1","choices":[{"delta":{"content":"Hi"}}]}\n\n'
                )
                self.wfile.flush()
                if n != 2:
                    self.wfile.write(b"data: [DONE]\n\n")
                    self.wfile.flush()

            def log_message(self, format, *args):
                return

        srv, url = _start_server(Handler)
        try:
            report = streaming_ttft.run_benchmark(url=url, model="m", repetitions=3)
        finally:
            srv.shutdown()
            srv.server_close()

        summary = report["summary"]
        self.assertEqual(summary["total_requests"], 3)
        self.assertEqual(summary["successful_requests"], 2)
        self.assertEqual(summary["failed_requests"], 1)
        self.assertEqual(summary["error_counts"].get("truncated_stream"), 1)
        self.assertEqual(len(report["samples"]), 3)

    def test_timeout_stream_is_counted_and_bounded(self) -> None:
        """Verify stalled SSE streams time out promptly and are recorded as timeout failures."""

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.end_headers()
                self.wfile.write(
                    b'data: {"id":"c1","choices":[{"delta":{"role":"assistant"}}]}\n\n'
                )
                self.wfile.flush()
                time.sleep(0.6)

            def log_message(self, format, *args):
                return

        srv, url = _start_server(Handler)
        start = time.perf_counter()
        try:
            report = streaming_ttft.run_benchmark(
                url=url, model="m", repetitions=1, timeout=0.15
            )
        finally:
            elapsed = time.perf_counter() - start
            srv.shutdown()
            srv.server_close()

        sample = report["samples"][0]
        self.assertFalse(sample["ok"])
        self.assertEqual(sample["error_type"], "timeout")
        self.assertLess(elapsed, 1.0)

    def test_http_error_malformed_sse_and_no_tokens_classified(self) -> None:
        """Verify HTTP errors, invalid JSON SSE frames, and tokenless streams get distinct error types."""
        cases = [
            ("http_error", 500, b"boom"),
            ("malformed_sse", 200, b"data: {broken\n\n"),
            (
                "no_tokens",
                200,
                b'data: {"id":"c1","choices":[{"delta":{"role":"assistant"}}]}\n\ndata: [DONE]\n\n',
            ),
        ]
        for expected_error, status, payload in cases:
            with self.subTest(expected_error=expected_error):

                class Handler(BaseHTTPRequestHandler):
                    def do_POST(self):
                        _ = self.rfile.read(
                            int(self.headers.get("Content-Length", "0"))
                        )
                        self.send_response(status)
                        self.send_header("Content-Type", "text/event-stream")
                        self.end_headers()
                        self.wfile.write(payload)
                        self.wfile.flush()

                    def log_message(self, format, *args):
                        return

                srv, url = _start_server(Handler)
                try:
                    report = streaming_ttft.run_benchmark(
                        url=url, model="m", repetitions=1
                    )
                finally:
                    srv.shutdown()
                    srv.server_close()
                self.assertFalse(report["samples"][0]["ok"])
                self.assertEqual(report["samples"][0]["error_type"], expected_error)

    def test_matrix_runner_reproducible_workload_and_artifacts(self) -> None:
        """Verify run_matrix shares prompt_sha256 across scenarios and emits all expected artifacts."""

        def make_handler(delay_sec: float, worker: str):
            class Handler(BaseHTTPRequestHandler):
                def do_POST(self):
                    _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                    self.send_response(200)
                    self.send_header("Content-Type", "text/event-stream")
                    self.send_header("x-oscar-epp-selected-worker", worker)
                    self.end_headers()
                    time.sleep(delay_sec)
                    self.wfile.write(
                        b'data: {"id":"c1","choices":[{"delta":{"content":"ok"}}]}\n\n'
                    )
                    self.wfile.write(b"data: [DONE]\n\n")
                    self.wfile.flush()

                def log_message(self, format, *args):
                    return

            return Handler

        srv_direct, url_direct = _start_server(make_handler(0.01, "direct-0"))
        srv_gw, url_gw = _start_server(make_handler(0.04, "gw-0"))
        try:
            with tempfile.TemporaryDirectory() as tmp:
                rc = run_matrix.main(
                    [
                        "--model",
                        "qwen2-5-05b-instruct",
                        "--target",
                        f"direct_vllm:direct={url_direct}",
                        "--target",
                        f"gateway_pass_through:pass_through={url_gw}",
                        "--seed",
                        "77",
                        "--repetitions",
                        "2",
                        "--output-dir",
                        tmp,
                    ]
                )
                self.assertEqual(rc, 0)
                for fname in (
                    "direct_vllm.json",
                    "direct_vllm.csv",
                    "gateway_pass_through.json",
                    "gateway_pass_through.csv",
                    "matrix_summary.json",
                    "matrix_summary.md",
                ):
                    self.assertTrue(
                        os.path.exists(os.path.join(tmp, fname)), f"missing {fname}"
                    )

                with open(os.path.join(tmp, "direct_vllm.json"), encoding="utf-8") as f:
                    d_json = json.load(f)
                with open(
                    os.path.join(tmp, "gateway_pass_through.json"), encoding="utf-8"
                ) as f:
                    g_json = json.load(f)
                with open(
                    os.path.join(tmp, "matrix_summary.json"), encoding="utf-8"
                ) as f:
                    m_json = json.load(f)

                self.assertEqual(
                    d_json["metadata"]["workload"]["prompt_sha256"],
                    g_json["metadata"]["workload"]["prompt_sha256"],
                )
                self.assertIn("gateway_pass_through", m_json["overhead_vs_direct_vllm"])
        finally:
            srv_direct.shutdown()
            srv_direct.server_close()
            srv_gw.shutdown()
            srv_gw.server_close()

    def test_authorization_header_redacted_from_metadata(self) -> None:
        """Verify custom header values such as Authorization secrets are omitted from JSON reports."""

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.end_headers()
                self.wfile.write(
                    b'data: {"id":"c1","choices":[{"delta":{"content":"ok"}}]}\n\n'
                )
                self.wfile.write(b"data: [DONE]\n\n")
                self.wfile.flush()

            def log_message(self, format, *args):
                return

        srv, url = _start_server(Handler)
        try:
            with tempfile.TemporaryDirectory() as tmp:
                out_path = os.path.join(tmp, "out.json")
                rc = streaming_ttft.main(
                    [
                        "--url",
                        url,
                        "--model",
                        "m",
                        "--repetitions",
                        "1",
                        "--header",
                        "Authorization: Bearer super-secret-key",
                        "--output",
                        out_path,
                    ]
                )
                self.assertEqual(rc, 0)
                with open(out_path, encoding="utf-8") as f:
                    raw = f.read()
                self.assertNotIn("super-secret-key", raw)
                parsed = json.loads(raw)
                self.assertIn(
                    "Authorization",
                    parsed["metadata"]["environment"]["custom_header_keys"],
                )
        finally:
            srv.shutdown()
            srv.server_close()


if __name__ == "__main__":
    unittest.main()
