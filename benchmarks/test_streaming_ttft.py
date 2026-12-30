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

    def test_chunked_transfer_encoding_splits_json_and_utf8(self) -> None:
        """Verify HTTP/1.1 chunked decoding handles split JSON lines, split UTF-8, and 0 terminator without close."""

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def do_POST(self):
                _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Transfer-Encoding", "chunked")
                self.send_header("Connection", "close")
                self.end_headers()
                frame1 = 'data: {"id":"c1","choices":[{"delta":{"content":"café"}}]}\n\n'.encode(
                    "utf-8"
                )
                # Split right in the middle of the JSON line and inside the 2-byte UTF-8 'é' (0xc3 0xa9).
                split_idx = frame1.index(b"\xc3\xa9") + 1
                frame2 = b"data: [DONE]\n\n"
                for part in (frame1[:split_idx], frame1[split_idx:], frame2):
                    self.wfile.write(
                        f"{len(part):x}\r\n".encode("ascii") + part + b"\r\n"
                    )
                    self.wfile.flush()
                    time.sleep(0.01)
                self.wfile.write(b"0\r\n\r\n")
                self.wfile.flush()
                # Keep socket open briefly to prove client stops on chunked terminator.
                time.sleep(0.35)

            def log_message(self, format, *args):
                return

        srv, url = _start_server(Handler)
        start = time.perf_counter()
        try:
            report = streaming_ttft.run_benchmark(
                url=url, model="m", repetitions=1, timeout=2.0
            )
            elapsed = time.perf_counter() - start
        finally:
            srv.shutdown()
            srv.server_close()

        sample = report["samples"][0]
        self.assertTrue(sample["ok"], sample["error_message"])
        self.assertEqual(sample["token_chunks"], 1)
        self.assertTrue(sample["saw_done"])
        self.assertLess(elapsed, 0.30)

    def test_multiline_sse_data_event(self) -> None:
        """Verify multi-line data: fields are joined with '\\n' and strip at most one leading space."""

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.end_headers()
                self.wfile.write(b'data: {"id":"c1",\n')
                self.wfile.write(b'data:  "choices":[{"delta":{"content":"hi"}}]}\n\n')
                self.wfile.write(b"data: [DONE]\n\n")
                self.wfile.flush()

            def log_message(self, format, *args):
                return

        srv, url = _start_server(Handler)
        try:
            report = streaming_ttft.run_benchmark(url=url, model="m", repetitions=1)
        finally:
            srv.shutdown()
            srv.server_close()

        sample = report["samples"][0]
        self.assertTrue(sample["ok"], sample["error_message"])
        self.assertEqual(sample["token_chunks"], 1)
        self.assertTrue(sample["saw_done"])

    def test_keepalive_comments_respect_total_deadline(self) -> None:
        """Verify periodic SSE keepalive comments cannot extend a request past its total timeout."""

        stop_event = threading.Event()

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.end_headers()
                try:
                    while not stop_event.is_set():
                        self.wfile.write(b": keepalive\n\n")
                        self.wfile.flush()
                        time.sleep(0.04)
                except OSError:
                    return

            def log_message(self, format, *args):
                return

        srv, url = _start_server(Handler)
        start = time.perf_counter()
        try:
            report = streaming_ttft.run_benchmark(
                url=url, model="m", repetitions=1, timeout=0.16
            )
            elapsed = time.perf_counter() - start
        finally:
            stop_event.set()
            srv.shutdown()
            srv.server_close()

        sample = report["samples"][0]
        self.assertFalse(sample["ok"])
        self.assertEqual(sample["error_type"], "timeout")
        self.assertLess(elapsed, 0.8)

    def test_single_token_tpot_is_none(self) -> None:
        """Verify a single-token stream reports tpot_ms=None and count=0 in summary."""

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.end_headers()
                self.wfile.write(
                    b'data: {"id":"c1","choices":[{"delta":{"content":"only"}}]}\n\n'
                )
                self.wfile.write(b"data: [DONE]\n\n")
                self.wfile.flush()

            def log_message(self, format, *args):
                return

        srv, url = _start_server(Handler)
        try:
            report = streaming_ttft.run_benchmark(url=url, model="m", repetitions=1)
        finally:
            srv.shutdown()
            srv.server_close()

        self.assertIsNone(report["samples"][0]["tpot_ms"])
        self.assertEqual(report["summary"]["tpot_ms"], {"count": 0})

    def test_ipv6_host_header_is_bracketed(self) -> None:
        """Verify IPv6 literal hosts are bracketed in the generated Host header."""
        conn, path, host_hdr = streaming_ttft._build_connection(
            "http://[::1]:8080/v1/chat/completions", timeout=1.0, insecure=False
        )
        conn.close()
        self.assertEqual(path, "/v1/chat/completions")
        self.assertEqual(host_hdr, "[::1]:8080")

        conn2, _, host_hdr2 = streaming_ttft._build_connection(
            "http://[::1]/v1/chat/completions", timeout=1.0, insecure=False
        )
        conn2.close()
        self.assertEqual(host_hdr2, "[::1]")

    def test_case_insensitive_header_override(self) -> None:
        """Verify duplicate CLI headers and default headers are overridden case-insensitively."""
        parsed = streaming_ttft.parse_extra_headers(
            ["X-Custom: first", "x-custom: second", "X-AI-EG-Model: override-model"]
        )
        self.assertEqual(
            parsed, {"x-custom": "second", "X-AI-EG-Model": "override-model"}
        )

        captured = {}

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                captured.update({k.lower(): v for k, v in self.headers.items()})
                captured["_model_header_count"] = sum(
                    1 for k in self.headers.keys() if k.lower() == "x-ai-eg-model"
                )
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
            report = streaming_ttft.run_benchmark(
                url=url,
                model="default-model",
                repetitions=1,
                extra_headers=parsed,
            )
        finally:
            srv.shutdown()
            srv.server_close()

        self.assertTrue(report["samples"][0]["ok"])
        self.assertEqual(captured["x-ai-eg-model"], "override-model")
        self.assertEqual(captured["_model_header_count"], 1)

    def test_concurrency_gt_one_thread_pool(self) -> None:
        """Verify concurrency > 1 runs across threads and returns samples ordered by request_index."""

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.end_headers()
                time.sleep(0.02)
                self.wfile.write(
                    b'data: {"id":"c1","choices":[{"delta":{"content":"ok"}}]}\n\n'
                )
                self.wfile.write(b"data: [DONE]\n\n")
                self.wfile.flush()

            def log_message(self, format, *args):
                return

        srv, url = _start_server(Handler)
        try:
            report = streaming_ttft.run_benchmark(
                url=url, model="m", concurrency=3, repetitions=6
            )
        finally:
            srv.shutdown()
            srv.server_close()

        self.assertEqual(report["summary"]["successful_requests"], 6)
        self.assertEqual(
            [s["request_index"] for s in report["samples"]], [0, 1, 2, 3, 4, 5]
        )

    def test_zero_wall_time_and_invalid_token_bounds(self) -> None:
        """Verify wall_time_sec=0 yields 0.0 throughput and invalid token counts raise ValueError."""
        sample = streaming_ttft.SampleResult(
            request_index=0,
            is_warmup=False,
            ok=True,
            status_code=200,
            error_type="",
            error_message="",
            header_latency_ms=1.0,
            ttft_ms=2.0,
            e2e_latency_ms=3.0,
            tpot_ms=None,
            token_chunks=1,
            output_tokens=5,
            metadata_chunks_ignored=0,
            saw_done=True,
            selected_worker="",
            selected_cluster="",
            selected_endpoint="",
            epp_mode="",
            epp_telemetry="",
            epp_request_id="",
        )
        summary = streaming_ttft.summarize_samples([sample], wall_time_sec=0.0)
        self.assertEqual(summary["request_throughput_rps"], 0.0)
        self.assertEqual(summary["output_token_throughput_tps"], 0.0)

        with self.assertRaises(ValueError):
            streaming_ttft.run_benchmark(
                url="http://127.0.0.1:1/v1/chat/completions",
                model="m",
                max_tokens=0,
            )
        with self.assertRaises(ValueError):
            streaming_ttft.run_benchmark(
                url="http://127.0.0.1:1/v1/chat/completions",
                model="m",
                prompt_tokens=0,
            )

    def test_run_matrix_cli_overrides_config_and_fail_on_error(self) -> None:
        """Verify CLI flags override config values and --fail-on-error exits 1 while writing artifacts."""

        class OkHandler(BaseHTTPRequestHandler):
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

        class FailHandler(BaseHTTPRequestHandler):
            def do_POST(self):
                _ = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                self.send_response(500)
                self.send_header("Content-Type", "text/plain")
                self.end_headers()
                self.wfile.write(b"boom")
                self.wfile.flush()

            def log_message(self, format, *args):
                return

        srv_fail, url_fail = _start_server(FailHandler)
        srv_ok, url_ok = _start_server(OkHandler)
        try:
            with tempfile.TemporaryDirectory() as tmp:
                cfg_path = os.path.join(tmp, "cfg.json")
                out_dir = os.path.join(tmp, "out")
                with open(cfg_path, "w", encoding="utf-8") as f:
                    json.dump(
                        {
                            "model": "cfg-model",
                            "workload": {
                                "prompt_tokens": 12,
                                "max_tokens": 16,
                                "repetitions": 5,
                                "seed": 11,
                            },
                            "targets": [
                                {"scenario": "direct_vllm", "url": url_fail},
                                {"scenario": "gateway_ok", "url": url_ok},
                            ],
                        },
                        f,
                    )

                rc = run_matrix.main(
                    [
                        "--config",
                        cfg_path,
                        "--repetitions",
                        "1",
                        "--seed",
                        "99",
                        "--output-dir",
                        out_dir,
                        "--fail-on-error",
                    ]
                )
                self.assertEqual(rc, 1)

                with open(
                    os.path.join(out_dir, "matrix_summary.json"), encoding="utf-8"
                ) as f:
                    summary = json.load(f)
                with open(
                    os.path.join(out_dir, "matrix_summary.md"), encoding="utf-8"
                ) as f:
                    md = f.read()

                # CLI flags override config while untouched config values remain.
                self.assertEqual(summary["workload"]["repetitions"], 1)
                self.assertEqual(summary["workload"]["seed"], 99)
                self.assertEqual(summary["workload"]["prompt_tokens"], 12)
                self.assertEqual(summary["workload"]["max_tokens"], 16)
                # Failed baseline yields empty deltas and no literal None in Markdown.
                self.assertEqual(summary["overhead_vs_direct_vllm"], {})
                self.assertNotIn("None", md)
        finally:
            srv_fail.shutdown()
            srv_fail.server_close()
            srv_ok.shutdown()
            srv_ok.server_close()

    def test_run_matrix_rejects_invalid_and_duplicate_scenarios(self) -> None:
        """Verify traversal, invalid, and duplicate scenario names exit with status 2."""
        with tempfile.TemporaryDirectory() as tmp:
            for bad_name in ("../escape", "a/b", ".", "..", "bad name"):
                with self.subTest(bad_name=bad_name):
                    rc = run_matrix.main(
                        [
                            "--model",
                            "m",
                            "--target",
                            f"{bad_name}=http://127.0.0.1:1/v1/chat/completions",
                            "--output-dir",
                            tmp,
                        ]
                    )
                    self.assertEqual(rc, 2)

            rc_dup = run_matrix.main(
                [
                    "--model",
                    "m",
                    "--target",
                    "same=http://127.0.0.1:1/v1/chat/completions",
                    "--target",
                    "same=http://127.0.0.1:2/v1/chat/completions",
                    "--output-dir",
                    tmp,
                ]
            )
            self.assertEqual(rc_dup, 2)

            bad_cfg = os.path.join(tmp, "bad.json")
            with open(bad_cfg, "w", encoding="utf-8") as f:
                f.write("{not valid json")
            rc_bad_cfg = run_matrix.main(["--config", bad_cfg, "--output-dir", tmp])
            self.assertEqual(rc_bad_cfg, 2)


if __name__ == "__main__":
    unittest.main()
