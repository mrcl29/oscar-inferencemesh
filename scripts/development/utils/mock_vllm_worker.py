#!/usr/bin/env python3
"""Lightweight stdlib mock vLLM worker for FG-02 in-cluster E2E routing tests.

Serves Prometheus metrics matching vLLM v1 gauge names, OpenAI-compatible
/v1/chat/completions responses identifying the serving pod, and /_control/*
endpoints for deterministic load steering and request correlation.
"""

from __future__ import annotations

import json
import math
import os
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any


def _safe_float(value: Any, default: float = 0.0) -> float:
    """Parse value as a finite non-negative float, returning default on invalid input."""
    try:
        parsed = float(value)
    except (TypeError, ValueError):
        return default
    if not math.isfinite(parsed):
        return default
    if parsed < 0.0:
        return 0.0
    return parsed


def _safe_int(value: Any, default: int = 0) -> int:
    """Parse value as a non-negative int, returning default on invalid input."""
    try:
        parsed = int(value)
    except (TypeError, ValueError):
        return default
    if parsed < 0:
        return 0
    return parsed


class WorkerState:
    """Thread-safe state for a mock vLLM worker pod."""

    def __init__(self, pod_name: str, pod_ip: str, model_name: str) -> None:
        """Initialize mock worker identity, metrics gauges, and request tracking counters."""
        self.pod_name = pod_name
        self.pod_ip = pod_ip
        self.model_name = model_name
        self._lock = threading.Lock()
        self.kv_cache: float = 0.0
        self.waiting: int = 0
        self.running: int = 0
        self.prompt_tokens_total: int = 0
        self.total_requests: int = 0
        self.request_ids: list[str] = []
        self.test_ids: list[str] = []
        self.last_request_headers: dict[str, str] = {}

    def set_metrics(
        self, kv_cache: float | None, waiting: int | None, running: int | None
    ) -> dict[str, Any]:
        """Update any provided synthetic vLLM gauge values and return the current trio."""
        with self._lock:
            if kv_cache is not None:
                self.kv_cache = _safe_float(kv_cache)
            if waiting is not None:
                self.waiting = _safe_int(waiting)
            if running is not None:
                self.running = _safe_int(running)
            return {
                "kv_cache": self.kv_cache,
                "waiting": self.waiting,
                "running": self.running,
            }

    def record_request(
        self,
        req_id: str,
        headers: dict[str, str],
        prompt_tokens: int = 10,
        test_id: str = "",
    ) -> dict[str, Any]:
        """Record an incoming chat completion call, its token count, IDs, and routing headers."""
        with self._lock:
            self.total_requests += 1
            self.prompt_tokens_total += prompt_tokens
            if req_id:
                self.request_ids.append(req_id)
            if test_id:
                self.test_ids.append(test_id)
            self.last_request_headers = dict(headers)
            return {
                "total_requests": self.total_requests,
                "prompt_tokens_total": self.prompt_tokens_total,
            }

    def stats(self) -> dict[str, Any]:
        """Return a thread-safe snapshot of worker identity, request history, and gauge values."""
        with self._lock:
            return {
                "pod_name": self.pod_name,
                "pod_ip": self.pod_ip,
                "model_name": self.model_name,
                "total_requests": self.total_requests,
                "request_ids": list(self.request_ids),
                "test_ids": list(self.test_ids),
                "last_request_headers": dict(self.last_request_headers),
                "metrics": {
                    "kv_cache": self.kv_cache,
                    "waiting": self.waiting,
                    "running": self.running,
                    "prompt_tokens_total": self.prompt_tokens_total,
                },
            }

    def reset(self) -> dict[str, Any]:
        """Clear recorded request counters, IDs, headers, and prompt token totals."""
        with self._lock:
            self.total_requests = 0
            self.request_ids = []
            self.test_ids = []
            self.last_request_headers = {}
            self.prompt_tokens_total = 0
            return {"status": "reset", "pod_name": self.pod_name}

    def render_metrics(self) -> str:
        """Format current worker gauges and counters in Prometheus text exposition format."""
        with self._lock:
            labels = f'engine="0",model_name="{self.model_name}"'
            lines = [
                "# HELP vllm:kv_cache_usage_perc KV-cache usage. 1 means 100 percent usage.",
                "# TYPE vllm:kv_cache_usage_perc gauge",
                f"vllm:kv_cache_usage_perc{{{labels}}} {self.kv_cache:.6f}",
                "# HELP vllm:num_requests_waiting Number of requests waiting to be processed.",
                "# TYPE vllm:num_requests_waiting gauge",
                f"vllm:num_requests_waiting{{{labels}}} {float(self.waiting):.1f}",
                "# HELP vllm:num_requests_running Number of requests currently running on GPU.",
                "# TYPE vllm:num_requests_running gauge",
                f"vllm:num_requests_running{{{labels}}} {float(self.running):.1f}",
                "# HELP vllm:prompt_tokens_total Number of prefill tokens processed.",
                "# TYPE vllm:prompt_tokens_total counter",
                f"vllm:prompt_tokens_total{{{labels}}} {float(self.prompt_tokens_total):.1f}",
                "# HELP fg02_requests_total Total chat completion requests served by mock worker.",
                "# TYPE fg02_requests_total counter",
                f'fg02_requests_total{{pod="{self.pod_name}"}} {float(self.total_requests):.1f}',
            ]
            return "\n".join(lines) + "\n"


def make_handler(state: WorkerState) -> type[BaseHTTPRequestHandler]:
    """Build an HTTP request handler class bound to the given WorkerState."""

    class MockVLLMHandler(BaseHTTPRequestHandler):
        """HTTP handler exposing /health, /metrics, /_control/*, and /v1/chat/completions."""

        protocol_version = "HTTP/1.1"

        def log_message(self, format: str, *args: Any) -> None:  # noqa: A002
            """Suppress default BaseHTTPRequestHandler stderr access logs."""
            # Keep logs concise: access logging is emitted explicitly on inference calls.
            return

        def _send_bytes(self, status: int, content_type: str, body: bytes) -> None:
            """Write an HTTP response with explicit Content-Type and Content-Length headers."""
            self.send_response(status)
            self.send_header("Content-Type", content_type)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def _send_json(self, status: int, payload: dict[str, Any]) -> None:
            """Serialize payload as UTF-8 JSON and send it with the given HTTP status."""
            self._send_bytes(
                status, "application/json", json.dumps(payload).encode("utf-8")
            )

        def _read_json(self) -> dict[str, Any]:
            """Read and parse a JSON object request body, returning {} when empty."""
            if self.headers.get("Transfer-Encoding"):
                self.close_connection = True
            length = int(self.headers.get("Content-Length", "0") or "0")
            if length <= 0:
                return {}
            raw = self.rfile.read(length)
            if not raw:
                return {}
            parsed = json.loads(raw.decode("utf-8"))
            if not isinstance(parsed, dict):
                raise ValueError("JSON body must be an object")
            return parsed

        def do_GET(self) -> None:  # noqa: N802
            """Handle GET requests for /health, /metrics, and /_control/stats."""
            path = self.path.split("?", 1)[0]
            if path == "/health":
                self._send_json(
                    200, {"status": "ok", "pod": state.pod_name, "ip": state.pod_ip}
                )
                return
            if path == "/metrics":
                self._send_bytes(
                    200,
                    "text/plain; version=0.0.4; charset=utf-8",
                    state.render_metrics().encode("utf-8"),
                )
                return
            if path == "/_control/stats":
                self._send_json(200, state.stats())
                return
            self._send_json(404, {"error": "not found", "path": path})

        def do_POST(self) -> None:  # noqa: N802
            """Handle POST requests for /_control/metrics, /_control/reset, and /v1/chat/completions."""
            path = self.path.split("?", 1)[0]
            if path == "/_control/metrics":
                try:
                    data = self._read_json()
                except (ValueError, UnicodeDecodeError) as exc:
                    self._send_json(400, {"error": f"invalid json: {exc}"})
                    return
                updated = state.set_metrics(
                    data.get("kv_cache"), data.get("waiting"), data.get("running")
                )
                self._send_json(200, updated)
                return

            if path == "/_control/reset":
                self._send_json(200, state.reset())
                return

            if path == "/v1/chat/completions":
                try:
                    body = self._read_json()
                except (ValueError, UnicodeDecodeError):
                    body = {}
                lower_headers = {k.lower(): v for k, v in self.headers.items()}
                req_id = lower_headers.get("x-request-id", "")
                test_id = lower_headers.get("x-fg02-test-id", "")
                recorded_headers = {
                    k: v
                    for k, v in lower_headers.items()
                    if k.startswith("x-oscar-epp-")
                    or k
                    in (
                        "x-request-id",
                        "x-fg02-test-id",
                        "x-ai-eg-model",
                        "x-gateway-destination-endpoint",
                    )
                }
                counts = state.record_request(
                    req_id, recorded_headers, prompt_tokens=10, test_id=test_id
                )
                print(
                    f"[mock-vllm] pod={state.pod_name} ip={state.pod_ip} test_id={test_id} req_id={req_id} "
                    f"total={counts['total_requests']} dest={lower_headers.get('x-gateway-destination-endpoint', '')}",
                    flush=True,
                )
                model = str(body.get("model") or state.model_name)
                created = int(time.time())
                content = f"served-by:{state.pod_name}:{state.pod_ip}"
                response = {
                    "id": f"chatcmpl-{req_id or created}",
                    "object": "chat.completion",
                    "created": created,
                    "model": model,
                    "choices": [
                        {
                            "index": 0,
                            "message": {"role": "assistant", "content": content},
                            "finish_reason": "stop",
                        }
                    ],
                    "usage": {
                        "prompt_tokens": 10,
                        "completion_tokens": 4,
                        "total_tokens": 14,
                    },
                }
                self._send_json(200, response)
                return

            self._send_json(404, {"error": "not found", "path": path})

    return MockVLLMHandler


def main() -> None:
    """Start the mock vLLM HTTP server using BIND_HOST, PORT, POD_NAME, POD_IP, and MODEL_NAME."""
    host = os.environ.get("BIND_HOST", "0.0.0.0")
    port = int(os.environ.get("PORT", "8000"))
    pod_name = os.environ.get("POD_NAME", "mock-worker")
    pod_ip = os.environ.get("POD_IP", "127.0.0.1")
    model_name = os.environ.get("MODEL_NAME", "fg02-e2e-mock")
    state = WorkerState(pod_name=pod_name, pod_ip=pod_ip, model_name=model_name)
    server = ThreadingHTTPServer((host, port), make_handler(state))
    print(
        f"[mock-vllm] listening on http://{host}:{port} pod={pod_name} ip={pod_ip} model={model_name}",
        flush=True,
    )
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
