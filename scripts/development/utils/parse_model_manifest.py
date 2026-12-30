#!/usr/bin/env python3
"""
Utility script to parse OSCAR FDL model definitions (e.g., qwen.yml)
and output shell-compatible variable assignments for dynamic orchestration.
"""

import shlex
import sys
import yaml


def parse_max_model_len(args: object, default: str) -> str:
    """Extract --max-model-len value from a vLLM args list, matching exact flag name."""
    if not isinstance(args, list):
        return default
    i = 0
    while i < len(args):
        token = str(args[i]).strip()
        if token.startswith("--max-model-len="):
            value = token.split("=", 1)[1].strip()
            if value:
                return value
        elif token == "--max-model-len" and i + 1 < len(args):
            value = str(args[i + 1]).strip()
            if value:
                return value
            i += 1
        i += 1
    return default


def parse_manifest(filepath: str) -> dict[str, str]:
    """Parse an OSCAR FDL YAML file and return normalized PARSED_* values."""
    name = "qwen2-5-05b-instruct"
    uri = "oci://ghcr.io/grycap/kserve-qwen2-5-05b-instruct:latest"
    runtime = "ghcr.io/grycap/kserve-vllm-openai-cpu:v0.22.1"
    max_len = "2048"
    kv_space = "1"
    cpu = "2.0"
    memory = "5.5Gi"

    with open(filepath, "r", encoding="utf-8") as f:
        doc = yaml.safe_load(f)

    if isinstance(doc, dict):
        functions = doc.get("functions")
        oscar = functions.get("oscar") if isinstance(functions, dict) else None
        if isinstance(oscar, list) and oscar and isinstance(oscar[0], dict):
            entry = oscar[0]
            if isinstance(entry.get("local"), dict):
                cluster_cfg = entry["local"]
            else:
                cluster_cfg = next(
                    (v for v in entry.values() if isinstance(v, dict)), {}
                )
            if cluster_cfg.get("name") is not None:
                name = str(cluster_cfg["name"])
            ks = cluster_cfg.get("kserve")
            if isinstance(ks, dict):
                if ks.get("storage_uri") is not None:
                    uri = str(ks["storage_uri"])
                llm = ks.get("llm_inference")
                if isinstance(llm, dict) and llm.get("runtime_image") is not None:
                    runtime = str(llm["runtime_image"])
                if ks.get("cpu") is not None:
                    cpu = str(ks["cpu"])
                if ks.get("memory") is not None:
                    memory = str(ks["memory"])
                max_len = parse_max_model_len(ks.get("args"), max_len)
                env = ks.get("env")
                if (
                    isinstance(env, dict)
                    and env.get("VLLM_CPU_KVCACHE_SPACE") is not None
                ):
                    kv_space = str(env["VLLM_CPU_KVCACHE_SPACE"])

    return {
        "PARSED_MODEL_NAME": name,
        "PARSED_STORAGE_URI": uri,
        "PARSED_RUNTIME_IMAGE": runtime,
        "PARSED_MAX_MODEL_LEN": max_len,
        "PARSED_KVCACHE_SPACE": kv_space,
        "PARSED_CPU": cpu,
        "PARSED_MEMORY": memory,
    }


def main():
    """Parse an OSCAR FDL YAML file and print shell-safe PARSED_* variable assignments."""
    if len(sys.argv) < 2:
        print("Usage: parse_model_manifest.py <path_to_model_yaml>", file=sys.stderr)
        sys.exit(1)

    filepath = sys.argv[1]
    defaults = {
        "PARSED_MODEL_NAME": "qwen2-5-05b-instruct",
        "PARSED_STORAGE_URI": "oci://ghcr.io/grycap/kserve-qwen2-5-05b-instruct:latest",
        "PARSED_RUNTIME_IMAGE": "ghcr.io/grycap/kserve-vllm-openai-cpu:v0.22.1",
        "PARSED_MAX_MODEL_LEN": "2048",
        "PARSED_KVCACHE_SPACE": "1",
        "PARSED_CPU": "2.0",
        "PARSED_MEMORY": "5.5Gi",
    }

    try:
        values = parse_manifest(filepath)
    except Exception as e:
        print(
            f"# Warning: Failed to parse {filepath}: {e}. Falling back to default values.",
            file=sys.stderr,
        )
        values = defaults

    for key, val in values.items():
        print(f"{key}={shlex.quote(str(val))}")


if __name__ == "__main__":
    main()
