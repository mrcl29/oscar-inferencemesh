#!/usr/bin/env python3
"""Run a reproducible Chapter 4 comparison matrix using identical workloads.

Executes benchmarks/streaming_ttft.py across multiple target scenarios (e.g.,
direct_vllm, gateway_pass_through, gateway_composite_score, multi_cluster),
verifies shared prompt_sha256 reproducibility, and exports JSON + Markdown summaries
including overhead deltas against direct_vllm when present.
"""

from __future__ import annotations

import argparse
from datetime import datetime, timezone
import json
import os
import re
import sys
from typing import Any, Dict, List, Optional, Sequence

import streaming_ttft

WORKLOAD_DEFAULTS: Dict[str, Any] = {
    "prompt_tokens": 64,
    "max_tokens": 64,
    "concurrency": 1,
    "repetitions": 3,
    "warmup": 0,
    "seed": 42,
    "timeout": 30.0,
    "include_usage": False,
}

_SCENARIO_NAME_RE = re.compile(r"[A-Za-z0-9._-]+")


def validate_scenario_name(scenario: str) -> str:
    """Validate a scenario name so it is safe as a filename stem."""
    if (
        not scenario
        or scenario in (".", "..")
        or not _SCENARIO_NAME_RE.fullmatch(scenario)
    ):
        raise ValueError(
            f"invalid scenario name {scenario!r}: must match [A-Za-z0-9._-]+ and not be '.' or '..'"
        )
    return scenario


def parse_target_spec(raw: str) -> Dict[str, str]:
    """Parse '<scenario>=<url>' or '<scenario>:<routing_mode>=<url>'."""
    if "=" not in raw:
        raise ValueError(
            f"invalid --target {raw!r}: expected '<scenario>[:<mode>]=<url>'"
        )
    lhs, url = raw.split("=", 1)
    url = url.strip()
    if not url:
        raise ValueError(f"invalid --target {raw!r}: empty URL")
    if ":" in lhs:
        scenario, routing_mode = lhs.split(":", 1)
    else:
        scenario, routing_mode = lhs, lhs
    scenario = scenario.strip()
    routing_mode = routing_mode.strip() or scenario
    if not scenario:
        raise ValueError(f"invalid --target {raw!r}: empty scenario name")
    validate_scenario_name(scenario)
    return {
        "scenario": scenario,
        "routing_mode": routing_mode,
        "url": url,
    }


def _stat_or_na(stats: Dict[str, Any], key: str) -> str:
    """Format a numeric statistic to two decimal places, or return 'n/a' if absent."""
    val = stats.get(key)
    if val is None:
        return "n/a"
    return f"{val:.2f}"


def compute_overhead_deltas(results: Sequence[Dict[str, Any]]) -> Dict[str, Any]:
    """Compute TTFT and E2E p50/p95 millisecond deltas relative to the direct_vllm baseline."""
    baseline = next(
        (r for r in results if r["metadata"]["scenario"] == "direct_vllm"), None
    )
    if baseline is None:
        return {}
    b_ttft = baseline["summary"]["ttft_ms"]
    b_e2e = baseline["summary"]["e2e_latency_ms"]
    if not b_ttft.get("count") and not b_e2e.get("count"):
        return {}
    deltas: Dict[str, Any] = {}
    for r in results:
        scenario = r["metadata"]["scenario"]
        if scenario == "direct_vllm":
            continue
        r_ttft = r["summary"]["ttft_ms"]
        r_e2e = r["summary"]["e2e_latency_ms"]
        entry: Dict[str, Optional[float]] = {}
        if b_ttft.get("count") and r_ttft.get("count"):
            entry["ttft_p50_delta_ms"] = round(r_ttft["p50"] - b_ttft["p50"], 3)
            entry["ttft_p95_delta_ms"] = round(r_ttft["p95"] - b_ttft["p95"], 3)
        if b_e2e.get("count") and r_e2e.get("count"):
            entry["e2e_p50_delta_ms"] = round(r_e2e["p50"] - b_e2e["p50"], 3)
            entry["e2e_p95_delta_ms"] = round(r_e2e["p95"] - b_e2e["p95"], 3)
        if entry:
            deltas[scenario] = entry
    return deltas


def render_markdown_table(matrix: Dict[str, Any]) -> str:
    """Render the matrix summary and optional direct_vllm overhead deltas as Markdown."""
    lines = [
        "# Benchmark Comparison Matrix Summary",
        "",
        f"- **Generated (UTC):** {matrix['timestamp_utc']}",
        f"- **Model:** `{matrix['model']}`",
        f"- **Prompt SHA-256:** `{matrix['prompt_sha256']}`",
        f"- **Workload:** prompt_tokens={matrix['workload']['prompt_tokens']}, "
        f"max_tokens={matrix['workload']['max_tokens']}, "
        f"concurrency={matrix['workload']['concurrency']}, "
        f"repetitions={matrix['workload']['repetitions']}, "
        f"warmup={matrix['workload']['warmup']}, "
        f"seed={matrix['workload']['seed']}",
        "",
        "| Scenario | Routing Mode | Phase | Success/Total | Error Rate | TTFT p50/p95 (ms) | TPOT p50 (ms) | E2E p50/p95 (ms) | Throughput (tok/s) | Selected Workers |",
        "| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |",
    ]
    for item in matrix["scenarios"]:
        s = item["summary"]
        ttft = (
            f"{_stat_or_na(s['ttft_ms'], 'p50')} / {_stat_or_na(s['ttft_ms'], 'p95')}"
        )
        tpot = _stat_or_na(s["tpot_ms"], "p50")
        e2e = f"{_stat_or_na(s['e2e_latency_ms'], 'p50')} / {_stat_or_na(s['e2e_latency_ms'], 'p95')}"
        workers = ", ".join(f"{k}:{v}" for k, v in s["selected_workers"].items()) or "—"
        lines.append(
            f"| `{item['scenario']}` | `{item['routing_mode']}` | `{item['phase']}` | "
            f"{s['successful_requests']}/{s['total_requests']} | {s['error_rate']:.2%} | "
            f"{ttft} | {tpot} | {e2e} | {s['output_token_throughput_tps']:.2f} | {workers} |"
        )

    deltas = matrix.get("overhead_vs_direct_vllm") or {}
    if deltas:
        lines.extend(
            [
                "",
                "## Overhead vs `direct_vllm`",
                "",
                "| Scenario | TTFT p50 delta (ms) | TTFT p95 delta (ms) | E2E p50 delta (ms) | E2E p95 delta (ms) |",
                "| :--- | :--- | :--- | :--- | :--- |",
            ]
        )
        for scenario, d in deltas.items():
            lines.append(
                f"| `{scenario}` | {_stat_or_na(d, 'ttft_p50_delta_ms')} | "
                f"{_stat_or_na(d, 'ttft_p95_delta_ms')} | "
                f"{_stat_or_na(d, 'e2e_p50_delta_ms')} | "
                f"{_stat_or_na(d, 'e2e_p95_delta_ms')} |"
            )

    lines.append("")
    return "\n".join(lines)


def build_arg_parser() -> argparse.ArgumentParser:
    """Construct the CLI argument parser for the matrix runner."""
    parser = argparse.ArgumentParser(
        description="Execute a reproducible comparison matrix across inference endpoints."
    )
    parser.add_argument(
        "--config", help="Optional JSON config file with model, workload, and targets"
    )
    parser.add_argument("--model", help="Target model name (overrides config)")
    parser.add_argument(
        "--target",
        action="append",
        default=[],
        help="Target endpoint '<scenario>[:<routing_mode>]=<url>' (repeatable)",
    )
    parser.add_argument(
        "--output-dir",
        required=True,
        help="Directory for JSON, CSV, and Markdown artifacts",
    )
    parser.add_argument("--phase", choices=["warm", "cold_start"], default="warm")
    parser.add_argument("--prompt-tokens", type=int, default=None)
    parser.add_argument("--max-tokens", type=int, default=None)
    parser.add_argument("--concurrency", type=int, default=None)
    parser.add_argument("--repetitions", type=int, default=None)
    parser.add_argument("--warmup", type=int, default=None)
    parser.add_argument("--seed", type=int, default=None)
    parser.add_argument("--timeout", type=float, default=None)
    parser.add_argument("--include-usage", action="store_true", default=None)
    parser.add_argument("--header", action="append", default=[])
    parser.add_argument("--insecure", action="store_true")
    parser.add_argument(
        "--fail-on-error",
        action="store_true",
        help="Exit non-zero if any scenario records failed requests",
    )
    return parser


def _resolve_workload_value(
    workload_cfg: Dict[str, Any], key: str, cli_val: Any, caster: Any
) -> Any:
    """Resolve workload setting with CLI > config > default precedence."""
    if cli_val is not None:
        raw = cli_val
    else:
        raw = workload_cfg.get(key, WORKLOAD_DEFAULTS[key])
        if raw is None:
            raw = WORKLOAD_DEFAULTS[key]
    return caster(raw)


def main(argv: Optional[Sequence[str]] = None) -> int:
    """Execute the matrix benchmark across all targets and write JSON, CSV, and Markdown outputs."""
    parser = build_arg_parser()
    args = parser.parse_args(argv)

    try:
        cfg: Dict[str, Any] = {}
        if args.config:
            with open(args.config, "r", encoding="utf-8") as f:
                loaded = json.load(f)
            if not isinstance(loaded, dict):
                raise ValueError("config file must contain a JSON object")
            cfg = loaded

        model = args.model or cfg.get("model")
        if not model:
            raise ValueError("--model (or config.model) is required")

        workload_cfg = cfg.get("workload", {})
        if not isinstance(workload_cfg, dict):
            raise ValueError("config.workload must be a JSON object")
        workload = {
            "prompt_tokens": _resolve_workload_value(
                workload_cfg, "prompt_tokens", args.prompt_tokens, int
            ),
            "max_tokens": _resolve_workload_value(
                workload_cfg, "max_tokens", args.max_tokens, int
            ),
            "concurrency": _resolve_workload_value(
                workload_cfg, "concurrency", args.concurrency, int
            ),
            "repetitions": _resolve_workload_value(
                workload_cfg, "repetitions", args.repetitions, int
            ),
            "warmup": _resolve_workload_value(workload_cfg, "warmup", args.warmup, int),
            "seed": _resolve_workload_value(workload_cfg, "seed", args.seed, int),
            "timeout": _resolve_workload_value(
                workload_cfg, "timeout", args.timeout, float
            ),
            "include_usage": _resolve_workload_value(
                workload_cfg, "include_usage", args.include_usage, bool
            ),
        }

        cfg_targets = cfg.get("targets", [])
        if not isinstance(cfg_targets, list):
            raise ValueError("config.targets must be a list")
        targets: List[Dict[str, str]] = list(cfg_targets)
        for raw_target in args.target:
            targets.append(parse_target_spec(raw_target))
        extra_headers = streaming_ttft.parse_extra_headers(args.header)

        if not targets:
            raise ValueError(
                "at least one --target or config.targets entry is required"
            )

        seen_scenarios = set()
        for target in targets:
            if not isinstance(target, dict):
                raise TypeError("each target must be a JSON object")
            scenario = validate_scenario_name(str(target["scenario"]).strip())
            target["scenario"] = scenario
            if scenario in seen_scenarios:
                raise ValueError(f"duplicate scenario name {scenario!r}")
            seen_scenarios.add(scenario)
            _ = target["url"]
    except (OSError, json.JSONDecodeError, KeyError, TypeError, ValueError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    os.makedirs(args.output_dir, exist_ok=True)
    reports: List[Dict[str, Any]] = []
    digests = set()

    for target in targets:
        scenario = target["scenario"]
        routing_mode = target.get("routing_mode", scenario)
        phase = target.get("phase", args.phase)
        url = target["url"]

        try:
            report = streaming_ttft.run_benchmark(
                url=url,
                model=model,
                scenario=scenario,
                routing_mode=routing_mode,
                phase=phase,
                prompt_tokens=workload["prompt_tokens"],
                max_tokens=workload["max_tokens"],
                concurrency=workload["concurrency"],
                repetitions=workload["repetitions"],
                warmup=workload["warmup"],
                seed=workload["seed"],
                timeout=workload["timeout"],
                include_usage=workload["include_usage"],
                extra_headers=extra_headers,
                insecure=args.insecure,
            )
        except (OSError, KeyError, TypeError, ValueError) as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 2
        digests.add(report["metadata"]["workload"]["prompt_sha256"])
        streaming_ttft.export_json(
            report, os.path.join(args.output_dir, f"{scenario}.json")
        )
        streaming_ttft.export_csv(
            report["samples"], os.path.join(args.output_dir, f"{scenario}.csv")
        )
        streaming_ttft.print_summary(report)
        reports.append(report)

    if len(digests) != 1:
        print(
            f"error: workload prompt_sha256 mismatch across scenarios: {sorted(digests)}",
            file=sys.stderr,
        )
        return 1

    matrix_summary: Dict[str, Any] = {
        "timestamp_utc": datetime.now(timezone.utc).isoformat(),
        "model": model,
        "workload": workload,
        "prompt_sha256": next(iter(digests)),
        "scenarios": [
            {
                "scenario": r["metadata"]["scenario"],
                "routing_mode": r["metadata"]["routing_mode"],
                "phase": r["metadata"]["phase"],
                "endpoint_url": r["metadata"]["endpoint_url"],
                "summary": r["summary"],
            }
            for r in reports
        ],
        "overhead_vs_direct_vllm": compute_overhead_deltas(reports),
    }

    summary_json_path = os.path.join(args.output_dir, "matrix_summary.json")
    streaming_ttft.export_json(matrix_summary, summary_json_path)

    md_path = os.path.join(args.output_dir, "matrix_summary.md")
    with open(md_path, "w", encoding="utf-8") as f:
        f.write(render_markdown_table(matrix_summary))

    if args.fail_on_error and any(r["summary"]["failed_requests"] > 0 for r in reports):
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
