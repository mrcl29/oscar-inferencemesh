#!/usr/bin/env python3
"""Reproducible OpenAI-compatible SSE streaming TTFT benchmark harness.

Measures Time to First Token (TTFT) at the first non-empty generated token chunk
(ignoring HTTP headers, SSE comments, role-only deltas, empty deltas, and usage-only
metadata frames), inter-token latency (TPOT), end-to-end latency, throughput,
selected-worker evidence headers, and explicit failure counts (never dropping errors).

Uses Python 3 standard library only so it runs cleanly in constrained environments.
"""

from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor, as_completed
import csv
from dataclasses import asdict, dataclass
from datetime import datetime, timezone
import hashlib
import http.client
import json
import math
import os
import platform
import random
import socket
import ssl
import statistics
import subprocess
import sys
import time
from typing import Any, Dict, List, Optional, Sequence, Tuple
from urllib.parse import urlsplit

VOCABULARY = (
    "distributed",
    "inference",
    "cluster",
    "latency",
    "throughput",
    "cache",
    "token",
    "stream",
    "replica",
    "gateway",
    "routing",
    "queue",
    "scheduler",
    "serverless",
    "elastic",
    "scaling",
    "memory",
    "worker",
    "metric",
    "model",
    "prompt",
    "context",
    "batch",
    "request",
    "response",
    "tensor",
    "kernel",
    "replica",
    "endpoint",
    "federation",
    "telemetry",
    "cold",
    "warm",
    "start",
)

CSV_FIELDS = (
    "request_index",
    "is_warmup",
    "ok",
    "status_code",
    "error_type",
    "error_message",
    "header_latency_ms",
    "ttft_ms",
    "e2e_latency_ms",
    "tpot_ms",
    "token_chunks",
    "output_tokens",
    "metadata_chunks_ignored",
    "saw_done",
    "selected_worker",
    "selected_cluster",
    "selected_endpoint",
    "epp_mode",
    "epp_telemetry",
    "epp_request_id",
)


@dataclass
class SampleResult:
    """Timing, token, routing-header, and error telemetry for one request."""

    request_index: int
    is_warmup: bool
    ok: bool
    status_code: Optional[int]
    error_type: str
    error_message: str
    header_latency_ms: Optional[float]
    ttft_ms: Optional[float]
    e2e_latency_ms: float
    tpot_ms: Optional[float]
    token_chunks: int
    output_tokens: int
    metadata_chunks_ignored: int
    saw_done: bool
    selected_worker: str
    selected_cluster: str
    selected_endpoint: str
    epp_mode: str
    epp_telemetry: str
    epp_request_id: str


def generate_prompts(seed: int, prompt_tokens: int, count: int) -> List[str]:
    """Generate deterministic prompts from a fixed vocabulary and seed."""
    if count <= 0:
        return []
    length = max(1, prompt_tokens)
    rng = random.Random(seed)
    prompts: List[str] = []
    for i in range(count):
        words = [rng.choice(VOCABULARY) for _ in range(length)]
        prompts.append(f"Request {i}: " + " ".join(words))
    return prompts


def prompts_sha256(prompts: Sequence[str]) -> str:
    """Compute a SHA-256 hex digest over newline-delimited prompts."""
    h = hashlib.sha256()
    for p in prompts:
        h.update(p.encode("utf-8"))
        h.update(b"\n")
    return h.hexdigest()


def parse_extra_headers(raw_headers: Sequence[str]) -> Dict[str, str]:
    """Parse repeatable 'Key: Value' CLI header arguments into a dictionary."""
    headers: Dict[str, str] = {}
    for item in raw_headers:
        if ":" not in item:
            raise ValueError(f"invalid --header {item!r}: expected 'Key: Value'")
        key, val = item.split(":", 1)
        key = key.strip()
        if not key:
            raise ValueError(f"invalid --header {item!r}: empty header name")
        for existing in [k for k in headers if k.lower() == key.lower()]:
            del headers[existing]
        headers[key] = val.strip()
    return headers


def extract_generated_token_text(payload: Dict[str, Any]) -> str:
    """Return non-empty generated token text from an OpenAI SSE JSON chunk."""
    choices = payload.get("choices")
    if not isinstance(choices, list) or not choices:
        return ""
    for choice in choices:
        if not isinstance(choice, dict):
            continue
        delta = choice.get("delta")
        if isinstance(delta, dict):
            content = delta.get("content")
            if isinstance(content, str) and content != "":
                return content
            reasoning = delta.get("reasoning_content")
            if isinstance(reasoning, str) and reasoning != "":
                return reasoning
        text = choice.get("text")
        if isinstance(text, str) and text != "":
            return text
    return ""


def _build_connection(
    url: str,
    timeout: float,
    insecure: bool,
) -> Tuple[http.client.HTTPConnection, str, str]:
    """Create an HTTP(S) connection and return it with the request path and Host header."""
    parsed = urlsplit(url)
    if parsed.scheme not in ("http", "https") or not parsed.hostname:
        raise ValueError(f"unsupported endpoint URL: {url!r}")
    host = parsed.hostname
    port = parsed.port or (443 if parsed.scheme == "https" else 80)
    path = parsed.path or "/"
    if parsed.query:
        path = f"{path}?{parsed.query}"

    if parsed.scheme == "https":
        ctx = ssl.create_default_context()
        if insecure:
            ctx.check_hostname = False
            ctx.verify_mode = ssl.CERT_NONE
        conn: http.client.HTTPConnection = http.client.HTTPSConnection(
            host, port, timeout=timeout, context=ctx
        )
    else:
        conn = http.client.HTTPConnection(host, port, timeout=timeout)

    host_for_header = f"[{host}]" if ":" in host else host
    host_header = f"{host_for_header}:{port}" if parsed.port else host_for_header
    return conn, path, host_header


def _set_socket_timeout(
    conn: http.client.HTTPConnection,
    resp: Optional[http.client.HTTPResponse],
    remaining: float,
) -> None:
    """Update the active socket timeout to enforce the overall request deadline."""
    sock = conn.sock
    if sock is None and resp is not None:
        raw = getattr(resp.fp, "raw", None)
        sock = getattr(raw, "_sock", None)
    if sock is not None:
        try:
            sock.settimeout(remaining)
        except OSError:
            pass


def _get_header(headers: Dict[str, str], name: str) -> str:
    """Look up a response header value case-insensitively from lowercased keys."""
    return headers.get(name.lower(), "")


def execute_streaming_request(
    *,
    url: str,
    model: str,
    prompt: str,
    max_tokens: int,
    timeout: float,
    include_usage: bool,
    extra_headers: Dict[str, str],
    insecure: bool,
    request_index: int,
    is_warmup: bool = False,
) -> SampleResult:
    """Execute one streaming SSE chat completion request and collect timing evidence."""
    body_obj: Dict[str, Any] = {
        "model": model,
        "messages": [{"role": "user", "content": prompt}],
        "max_tokens": max_tokens,
        "stream": True,
    }
    if include_usage:
        body_obj["stream_options"] = {"include_usage": True}
    body_bytes = json.dumps(body_obj).encode("utf-8")

    headers = {
        "Content-Type": "application/json",
        "Accept": "text/event-stream",
        "x-ai-eg-model": model,
        "Connection": "close",
    }
    for key, val in extra_headers.items():
        for existing in [k for k in headers if k.lower() == key.lower()]:
            del headers[existing]
        headers[key] = val

    t_start = time.perf_counter()
    deadline = t_start + timeout
    t_headers: Optional[float] = None
    t_first_token: Optional[float] = None
    t_last_token: Optional[float] = None
    status_code: Optional[int] = None
    resp_headers: Dict[str, str] = {}
    token_chunks = 0
    metadata_chunks_ignored = 0
    usage_completion_tokens: Optional[int] = None
    saw_done = False
    error_type = ""
    error_message = ""
    conn: Optional[http.client.HTTPConnection] = None
    resp: Optional[http.client.HTTPResponse] = None

    def _remaining_timeout() -> float:
        remaining = deadline - time.perf_counter()
        if remaining <= 0:
            raise TimeoutError("request timed out")
        return remaining

    def _process_sse_event(data_str: str) -> bool:
        """Process one assembled SSE data payload; return True to stop reading."""
        nonlocal saw_done, error_type, error_message
        nonlocal metadata_chunks_ignored, usage_completion_tokens
        nonlocal t_first_token, t_last_token, token_chunks

        if data_str == "[DONE]":
            saw_done = True
            return True
        try:
            payload = json.loads(data_str)
        except json.JSONDecodeError as exc:
            error_type = "malformed_sse"
            error_message = f"invalid SSE JSON: {exc}"
            return True
        if not isinstance(payload, dict):
            metadata_chunks_ignored += 1
            return False

        usage = payload.get("usage")
        if isinstance(usage, dict):
            ct = usage.get("completion_tokens")
            if isinstance(ct, int) and ct >= 0:
                usage_completion_tokens = ct

        token_text = extract_generated_token_text(payload)
        if token_text:
            now = time.perf_counter()
            if t_first_token is None:
                t_first_token = now
            t_last_token = now
            token_chunks += 1
        else:
            metadata_chunks_ignored += 1
        return False

    try:
        conn, path, host_header = _build_connection(
            url, timeout=_remaining_timeout(), insecure=insecure
        )
        if "host" not in {k.lower() for k in headers}:
            headers["Host"] = host_header
        conn.timeout = _remaining_timeout()
        conn.request("POST", path, body=body_bytes, headers=headers)
        _set_socket_timeout(conn, None, _remaining_timeout())
        resp = conn.getresponse()
        t_headers = time.perf_counter()
        status_code = resp.status
        resp_headers = {k.lower(): v for k, v in resp.getheaders()}

        if status_code != 200:
            _set_socket_timeout(conn, resp, _remaining_timeout())
            err_body = resp.read(2048).decode("utf-8", errors="replace").strip()
            error_type = "http_error"
            error_message = f"HTTP {status_code}: {err_body[:200]}"
        else:
            data_lines: List[str] = []
            while True:
                _set_socket_timeout(conn, resp, _remaining_timeout())
                raw_line = resp.readline()
                if not raw_line:
                    if data_lines:
                        _process_sse_event("\n".join(data_lines))
                        data_lines.clear()
                    break
                line = raw_line.decode("utf-8", errors="replace").rstrip("\r\n")
                if not line:
                    if data_lines:
                        should_stop = _process_sse_event("\n".join(data_lines))
                        data_lines.clear()
                        if should_stop:
                            break
                    continue
                if line.startswith(":"):
                    continue
                if line.startswith("data:"):
                    field_val = line[5:]
                    if field_val.startswith(" "):
                        field_val = field_val[1:]
                    data_lines.append(field_val)

            if not error_type:
                if not saw_done:
                    error_type = "truncated_stream"
                    error_message = "SSE stream ended before data: [DONE]"
                elif token_chunks == 0:
                    error_type = "no_tokens"
                    error_message = (
                        "SSE stream completed without generated token chunks"
                    )

    except (TimeoutError, socket.timeout) as exc:
        error_type = "timeout"
        error_message = str(exc) or "request timed out"
    except (OSError, http.client.HTTPException) as exc:
        error_type = "connection_error"
        error_message = str(exc)
    finally:
        t_end = time.perf_counter()
        if resp is not None:
            try:
                resp.close()
            except OSError:
                pass
        if conn is not None:
            try:
                conn.close()
            except OSError:
                pass

    header_latency_ms = (
        (t_headers - t_start) * 1000.0 if t_headers is not None else None
    )
    ttft_ms = (t_first_token - t_start) * 1000.0 if t_first_token is not None else None
    e2e_latency_ms = (t_end - t_start) * 1000.0
    if token_chunks > 1 and t_first_token is not None and t_last_token is not None:
        tpot_ms: Optional[float] = ((t_last_token - t_first_token) * 1000.0) / (
            token_chunks - 1
        )
    else:
        tpot_ms = None

    output_tokens = (
        usage_completion_tokens if usage_completion_tokens is not None else token_chunks
    )
    return SampleResult(
        request_index=request_index,
        is_warmup=is_warmup,
        ok=(error_type == ""),
        status_code=status_code,
        error_type=error_type,
        error_message=error_message,
        header_latency_ms=round(header_latency_ms, 3)
        if header_latency_ms is not None
        else None,
        ttft_ms=round(ttft_ms, 3) if ttft_ms is not None else None,
        e2e_latency_ms=round(e2e_latency_ms, 3),
        tpot_ms=round(tpot_ms, 3) if tpot_ms is not None else None,
        token_chunks=token_chunks,
        output_tokens=output_tokens,
        metadata_chunks_ignored=metadata_chunks_ignored,
        saw_done=saw_done,
        selected_worker=_get_header(resp_headers, "x-oscar-epp-selected-worker"),
        selected_cluster=_get_header(resp_headers, "x-oscar-epp-selected-cluster"),
        selected_endpoint=_get_header(resp_headers, "x-oscar-epp-selected-endpoint"),
        epp_mode=_get_header(resp_headers, "x-oscar-epp-mode"),
        epp_telemetry=_get_header(resp_headers, "x-oscar-epp-telemetry"),
        epp_request_id=_get_header(resp_headers, "x-oscar-epp-request-id"),
    )


def _percentile(sorted_vals: Sequence[float], pct: float) -> float:
    """Compute a linearly interpolated percentile from pre-sorted numeric values."""
    if not sorted_vals:
        return 0.0
    if len(sorted_vals) == 1:
        return sorted_vals[0]
    rank = (pct / 100.0) * (len(sorted_vals) - 1)
    lo = math.floor(rank)
    hi = math.ceil(rank)
    if lo == hi:
        return sorted_vals[lo]
    weight = rank - lo
    return sorted_vals[lo] * (1.0 - weight) + sorted_vals[hi] * weight


def compute_stats(values: Sequence[float]) -> Dict[str, Any]:
    """Compute count, min, mean, percentile (p50/p90/p95/p99), max, and stdev stats."""
    if not values:
        return {"count": 0}
    ordered = sorted(values)
    return {
        "count": len(ordered),
        "min": round(ordered[0], 3),
        "mean": round(statistics.fmean(ordered), 3),
        "p50": round(_percentile(ordered, 50.0), 3),
        "p90": round(_percentile(ordered, 90.0), 3),
        "p95": round(_percentile(ordered, 95.0), 3),
        "p99": round(_percentile(ordered, 99.0), 3),
        "max": round(ordered[-1], 3),
        "stdev": round(statistics.stdev(ordered), 3) if len(ordered) > 1 else 0.0,
    }


def _count_values(items: Sequence[str]) -> Dict[str, int]:
    """Count occurrences of non-empty string values, returned sorted by key."""
    counts: Dict[str, int] = {}
    for item in items:
        if not item:
            continue
        counts[item] = counts.get(item, 0) + 1
    return dict(sorted(counts.items()))


def summarize_samples(
    samples: Sequence[SampleResult], wall_time_sec: float
) -> Dict[str, Any]:
    """Aggregate per-request samples into error rates, throughput, latency stats, and routing counts."""
    total = len(samples)
    ok_samples = [s for s in samples if s.ok]
    failed_samples = [s for s in samples if not s.ok]

    error_counts: Dict[str, int] = {}
    for s in failed_samples:
        key = s.error_type or "unknown"
        error_counts[key] = error_counts.get(key, 0) + 1

    total_output_tokens = sum(s.output_tokens for s in ok_samples)
    if wall_time_sec > 0:
        request_throughput_rps = round(len(ok_samples) / wall_time_sec, 4)
        output_token_throughput_tps = round(total_output_tokens / wall_time_sec, 4)
    else:
        request_throughput_rps = 0.0
        output_token_throughput_tps = 0.0

    return {
        "total_requests": total,
        "successful_requests": len(ok_samples),
        "failed_requests": len(failed_samples),
        "error_rate": round(len(failed_samples) / total, 4) if total > 0 else 0.0,
        "error_counts": dict(sorted(error_counts.items())),
        "wall_time_sec": round(wall_time_sec, 4),
        "total_output_tokens": total_output_tokens,
        "request_throughput_rps": request_throughput_rps,
        "output_token_throughput_tps": output_token_throughput_tps,
        "header_latency_ms": compute_stats(
            [s.header_latency_ms for s in ok_samples if s.header_latency_ms is not None]
        ),
        "ttft_ms": compute_stats(
            [s.ttft_ms for s in ok_samples if s.ttft_ms is not None]
        ),
        "e2e_latency_ms": compute_stats([s.e2e_latency_ms for s in ok_samples]),
        "tpot_ms": compute_stats(
            [s.tpot_ms for s in ok_samples if s.tpot_ms is not None]
        ),
        "selected_workers": _count_values([s.selected_worker for s in samples]),
        "selected_clusters": _count_values([s.selected_cluster for s in samples]),
        "epp_modes": _count_values([s.epp_mode for s in samples]),
        "epp_telemetry": _count_values([s.epp_telemetry for s in samples]),
    }


def _read_total_memory_bytes() -> Optional[int]:
    """Read total system RAM in bytes from /proc/meminfo, or return None if unavailable."""
    try:
        with open("/proc/meminfo", "r", encoding="utf-8") as f:
            for line in f:
                if line.startswith("MemTotal:"):
                    parts = line.split()
                    if len(parts) >= 2:
                        return int(parts[1]) * 1024
    except OSError:
        return None
    return None


def _git_info() -> Tuple[str, Optional[bool]]:
    """Return the short HEAD commit SHA and whether the working tree is dirty."""
    commit = ""
    dirty: Optional[bool] = None
    try:
        commit = subprocess.check_output(
            ["git", "rev-parse", "--short", "HEAD"],
            stderr=subprocess.DEVNULL,
            text=True,
            timeout=2,
        ).strip()
        status = subprocess.check_output(
            ["git", "status", "--porcelain"],
            stderr=subprocess.DEVNULL,
            text=True,
            timeout=2,
        )
        dirty = bool(status.strip())
    except (OSError, subprocess.SubprocessError):
        pass
    return commit, dirty


def collect_run_metadata(
    *,
    scenario: str,
    routing_mode: str,
    phase: str,
    url: str,
    model: str,
    prompt_tokens: int,
    max_tokens: int,
    concurrency: int,
    repetitions: int,
    warmup: int,
    seed: int,
    timeout: float,
    include_usage: bool,
    prompt_sha256: str,
    warmup_summary: Dict[str, int],
    custom_header_keys: Sequence[str],
) -> Dict[str, Any]:
    """Build reproducibility metadata for a run without recording custom header values."""
    git_commit, git_dirty = _git_info()
    return {
        "timestamp_utc": datetime.now(timezone.utc).isoformat(),
        "scenario": scenario,
        "routing_mode": routing_mode,
        "phase": phase,
        "endpoint_url": url,
        "model": model,
        "workload": {
            "prompt_tokens": prompt_tokens,
            "max_tokens": max_tokens,
            "concurrency": concurrency,
            "repetitions": repetitions,
            "warmup": warmup,
            "seed": seed,
            "timeout_sec": timeout,
            "include_usage": include_usage,
            "prompt_sha256": prompt_sha256,
        },
        "warmup_summary": warmup_summary,
        "environment": {
            "hostname": socket.gethostname(),
            "os": platform.system(),
            "os_release": platform.release(),
            "arch": platform.machine(),
            "cpu_count": os.cpu_count(),
            "memory_total_bytes": _read_total_memory_bytes(),
            "python_version": platform.python_version(),
            "git_commit": git_commit,
            "git_dirty": git_dirty,
            "custom_header_keys": sorted(custom_header_keys),
        },
    }


def run_benchmark(
    *,
    url: str,
    model: str,
    scenario: str = "custom",
    routing_mode: str = "unknown",
    phase: str = "warm",
    prompt_tokens: int = 64,
    max_tokens: int = 64,
    concurrency: int = 1,
    repetitions: int = 3,
    warmup: int = 0,
    seed: int = 42,
    timeout: float = 30.0,
    include_usage: bool = False,
    extra_headers: Optional[Dict[str, str]] = None,
    insecure: bool = False,
) -> Dict[str, Any]:
    """Run optional warmup and measured streaming requests and return the full report dict."""
    if prompt_tokens < 1:
        raise ValueError("prompt_tokens must be >= 1")
    if max_tokens < 1:
        raise ValueError("max_tokens must be >= 1")
    if concurrency < 1:
        raise ValueError("concurrency must be >= 1")
    if repetitions < 1:
        raise ValueError("repetitions must be >= 1")
    if warmup < 0:
        raise ValueError("warmup must be >= 0")
    if timeout <= 0:
        raise ValueError("timeout must be > 0")

    hdrs = extra_headers or {}
    warmup_prompts = generate_prompts(seed + 100000, prompt_tokens, warmup)
    measured_prompts = generate_prompts(seed, prompt_tokens, repetitions)
    digest = prompts_sha256(measured_prompts)

    warmup_completed = 0
    warmup_failed = 0
    for idx, prompt in enumerate(warmup_prompts):
        w_sample = execute_streaming_request(
            url=url,
            model=model,
            prompt=prompt,
            max_tokens=max_tokens,
            timeout=timeout,
            include_usage=include_usage,
            extra_headers=hdrs,
            insecure=insecure,
            request_index=idx,
            is_warmup=True,
        )
        if w_sample.ok:
            warmup_completed += 1
        else:
            warmup_failed += 1

    wall_start = time.perf_counter()
    samples: List[SampleResult] = []
    if concurrency == 1:
        for idx, prompt in enumerate(measured_prompts):
            samples.append(
                execute_streaming_request(
                    url=url,
                    model=model,
                    prompt=prompt,
                    max_tokens=max_tokens,
                    timeout=timeout,
                    include_usage=include_usage,
                    extra_headers=hdrs,
                    insecure=insecure,
                    request_index=idx,
                    is_warmup=False,
                )
            )
    else:
        with ThreadPoolExecutor(max_workers=concurrency) as pool:
            futures = [
                pool.submit(
                    execute_streaming_request,
                    url=url,
                    model=model,
                    prompt=prompt,
                    max_tokens=max_tokens,
                    timeout=timeout,
                    include_usage=include_usage,
                    extra_headers=hdrs,
                    insecure=insecure,
                    request_index=idx,
                    is_warmup=False,
                )
                for idx, prompt in enumerate(measured_prompts)
            ]
            for fut in as_completed(futures):
                samples.append(fut.result())
        samples.sort(key=lambda s: s.request_index)
    wall_time_sec = time.perf_counter() - wall_start

    metadata = collect_run_metadata(
        scenario=scenario,
        routing_mode=routing_mode,
        phase=phase,
        url=url,
        model=model,
        prompt_tokens=prompt_tokens,
        max_tokens=max_tokens,
        concurrency=concurrency,
        repetitions=repetitions,
        warmup=warmup,
        seed=seed,
        timeout=timeout,
        include_usage=include_usage,
        prompt_sha256=digest,
        warmup_summary={"completed": warmup_completed, "failed": warmup_failed},
        custom_header_keys=list(hdrs.keys()),
    )
    summary = summarize_samples(samples, wall_time_sec)
    return {
        "metadata": metadata,
        "summary": summary,
        "samples": [asdict(s) for s in samples],
    }


def export_json(report: Dict[str, Any], path: str) -> None:
    """Write the benchmark report as indented JSON, creating parent directories as needed."""
    parent = os.path.dirname(os.path.abspath(path))
    if parent:
        os.makedirs(parent, exist_ok=True)
    with open(path, "w", encoding="utf-8") as f:
        json.dump(report, f, indent=2)
        f.write("\n")


def export_csv(samples: Sequence[Dict[str, Any]], path: str) -> None:
    """Write per-request sample dicts to a flat CSV file using CSV_FIELDS ordering."""
    parent = os.path.dirname(os.path.abspath(path))
    if parent:
        os.makedirs(parent, exist_ok=True)
    with open(path, "w", encoding="utf-8", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=CSV_FIELDS)
        writer.writeheader()
        for row in samples:
            writer.writerow({k: row.get(k, "") for k in CSV_FIELDS})


def print_summary(report: Dict[str, Any]) -> None:
    """Print a concise single-line summary of benchmark outcomes to stdout."""
    meta = report["metadata"]
    summary = report["summary"]
    ttft = summary["ttft_ms"]
    e2e = summary["e2e_latency_ms"]
    ttft_str = (
        f"p50={ttft['p50']}ms p95={ttft['p95']}ms" if ttft.get("count") else "n/a"
    )
    e2e_str = f"p50={e2e['p50']}ms p95={e2e['p95']}ms" if e2e.get("count") else "n/a"
    print(
        f"[{meta['scenario']}] mode={meta['routing_mode']} phase={meta['phase']} "
        f"ok={summary['successful_requests']}/{summary['total_requests']} "
        f"errors={summary['error_counts']} "
        f"ttft=({ttft_str}) e2e=({e2e_str}) "
        f"tps={summary['output_token_throughput_tps']} "
        f"workers={summary['selected_workers']}"
    )


def build_arg_parser() -> argparse.ArgumentParser:
    """Construct the CLI argument parser for the streaming TTFT harness."""
    parser = argparse.ArgumentParser(
        description="Measure OpenAI-compatible SSE streaming TTFT, TPOT, latency, and errors."
    )
    parser.add_argument("--url", required=True, help="Target /v1/chat/completions URL")
    parser.add_argument("--model", required=True, help="Target model name")
    parser.add_argument("--scenario", default="custom", help="Scenario label")
    parser.add_argument("--routing-mode", default="unknown", help="Routing mode label")
    parser.add_argument(
        "--phase",
        choices=["warm", "cold_start"],
        default="warm",
        help="Measurement phase",
    )
    parser.add_argument(
        "--prompt-tokens", type=int, default=64, help="Approximate prompt token count"
    )
    parser.add_argument(
        "--max-tokens", type=int, default=64, help="max_tokens per request"
    )
    parser.add_argument("--concurrency", type=int, default=1, help="Concurrent workers")
    parser.add_argument(
        "--repetitions",
        type=int,
        default=3,
        help="Measured requests (excluding warmup)",
    )
    parser.add_argument(
        "--warmup", type=int, default=0, help="Warmup requests before measurement"
    )
    parser.add_argument(
        "--seed", type=int, default=42, help="Deterministic prompt generation seed"
    )
    parser.add_argument(
        "--timeout", type=float, default=30.0, help="Per-request timeout in seconds"
    )
    parser.add_argument(
        "--include-usage",
        action="store_true",
        help="Send stream_options.include_usage=true",
    )
    parser.add_argument(
        "--header",
        action="append",
        default=[],
        help="Extra header 'Key: Value' (repeatable)",
    )
    parser.add_argument(
        "--insecure", action="store_true", help="Disable TLS certificate verification"
    )
    parser.add_argument("--output", help="Write raw JSON report to this path")
    parser.add_argument(
        "--csv-output", help="Write flat per-request CSV samples to this path"
    )
    parser.add_argument(
        "--fail-on-error",
        action="store_true",
        help="Exit non-zero if any request failed",
    )
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    """CLI entrypoint; returns 0 on success, 1 with --fail-on-error on failures, or 2 on bad args."""
    parser = build_arg_parser()
    args = parser.parse_args(argv)
    try:
        extra_headers = parse_extra_headers(args.header)
        report = run_benchmark(
            url=args.url,
            model=args.model,
            scenario=args.scenario,
            routing_mode=args.routing_mode,
            phase=args.phase,
            prompt_tokens=args.prompt_tokens,
            max_tokens=args.max_tokens,
            concurrency=args.concurrency,
            repetitions=args.repetitions,
            warmup=args.warmup,
            seed=args.seed,
            timeout=args.timeout,
            include_usage=args.include_usage,
            extra_headers=extra_headers,
            insecure=args.insecure,
        )
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    if args.output:
        export_json(report, args.output)
    if args.csv_output:
        export_csv(report["samples"], args.csv_output)
    print_summary(report)

    if args.fail_on_error and report["summary"]["failed_requests"] > 0:
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
