---
title: Configuration & Status Schema
description: Field-level schema for config.yaml, federated cluster entries, and oscar-im status --json.
weight: 30
---

Field reference for `config.yaml`, federated cluster entries, and `oscar-im status --json`. For a ready-to-copy annotated example, see [Configuration Guide]({{< relref "/cli/configuration.md#annotated-configyaml" >}}).

## Top-Level `config.yaml`

| Field             | Type   | Description                                                       |
| :---------------- | :----- | :---------------------------------------------------------------- |
| `current_cluster` | string | Key inside `clusters` used as the active OSCAR cluster.           |
| `clusters`        | map    | Named OSCAR (and optional federated Kubernetes) cluster profiles. |
| `defaults`        | object | Default runtime parameters shared by `oscar-im` and `epp`.        |

## `clusters.<name>`

| Field              | Type   | Default                      | Description                                                           |
| :----------------- | :----- | :--------------------------- | :-------------------------------------------------------------------- |
| `endpoint`         | string | `"https://localhost.direct"` | OSCAR REST API base URL.                                              |
| `auth_user`        | string | `""`                         | Basic Auth username.                                                  |
| `auth_password`    | string | `""`                         | Basic Auth password.                                                  |
| `auth_token`       | string | `""`                         | Bearer token (preferred over Basic Auth).                             |
| `ssl_verify`       | bool   | `false`                      | Verify OSCAR TLS certificate when `true`.                             |
| `kube_api_server`  | string | `""`                         | Remote Kubernetes API URL (`https://...`).                            |
| `kube_context`     | string | `""`                         | Local-only kubeconfig context (not supported inside EPP pod).         |
| `kubeconfig_path`  | string | `""`                         | Local-only kubeconfig path (not supported inside EPP pod).            |
| `kube_token`       | string | `""`                         | Bearer token for remote Kubernetes API (redacted from JSON).          |
| `kube_token_file`  | string | `""`                         | Path to Bearer token file (bundled into federation Secret by `init`). |
| `kube_ca_file`     | string | `""`                         | Path to CA cert file (bundled into federation Secret by `init`).      |
| `namespace`        | string | `""`                         | Remote cluster target namespace override.                             |
| `routable_address` | string | `""`                         | Reachable IP/hostname, or `"pod_ip"` for flat cluster meshes.         |
| `routable_port`    | int    | `0`                          | Optional port override (`0..65535`; `0` uses worker port).            |

## `defaults`

| Field                               | Type     | Default                  | `config set`? |
| :---------------------------------- | :------- | :----------------------- | :------------ |
| `namespace`                         | string   | `"oscar-svc"`            | Yes           |
| `model`                             | string   | `"qwen2-5-05b-instruct"` | Yes           |
| `http_port`                         | int      | `9091`                   | Yes           |
| `grpc_port`                         | int      | `9002`                   | Yes           |
| `worker_wait_timeout_sec`           | int      | `30`                     | Yes           |
| `routing_mode`                      | string   | `"composite_score"`      | Yes           |
| `weight_kv`                         | float    | `1.0`                    | YAML/env      |
| `weight_waiting`                    | float    | `0.5`                    | YAML/env      |
| `weight_running`                    | float    | `0.1`                    | YAML/env      |
| `metrics_scrape_timeout_sec`        | float    | `1.5`                    | Yes           |
| `metrics_max_age_sec`               | float    | `10.0`                   | Yes           |
| `autoscaler_mode`                   | string   | `"active"`               | YAML/env      |
| `kv_cache_upscale_threshold`        | float    | `0.80`                   | Yes           |
| `kv_cache_downscale_threshold`      | float    | `0.30`                   | YAML/env      |
| `waiting_queue_upscale_threshold`   | int      | `5`                      | Yes           |
| `waiting_queue_downscale_threshold` | int      | `0`                      | YAML/env      |
| `scale_up_cooldown_sec`             | int      | `30`                     | YAML/env      |
| `scale_down_cooldown_sec`           | int      | `120`                    | YAML/env      |
| `reconcile_interval_sec`            | int      | `10`                     | YAML/env      |
| `federated_clusters`                | string[] | `[]`                     | YAML/env      |

## Federated Cluster Entries

Used in `EPP_FEDERATED_CLUSTERS_FILE` (YAML list) or `EPP_FEDERATED_CLUSTERS_JSON` (JSON list). Shares the `kube_*`, `namespace`, and `routable_*` fields from `clusters.<name>` above, plus:

| Field        | Type   | Description                                                        |
| :----------- | :----- | :----------------------------------------------------------------- |
| `cluster_id` | string | Required, unique identifier across the list.                       |
| `local`      | bool   | When `true`, skips remote API and `routable_address` requirements. |

Remote entries used in-cluster must provide `kube_api_server` (`https://`), `kube_ca_file`, `kube_token` or `kube_token_file`, and `routable_address`. Kubeconfig/context-only entries are rejected inside the EPP pod.

## `oscar-im status --json`

Top-level keys returned by `oscar-im status --json`:

| Key                                                             | Description                                                                                             |
| :-------------------------------------------------------------- | :------------------------------------------------------------------------------------------------------ |
| `timestamp`, `namespace`, `model_name`, `gateway_name`          | Report metadata and target scope.                                                                       |
| `kube_connected`, `kube_context`, `kube_endpoint`, `kube_error` | Kubernetes API connectivity status.                                                                     |
| `oscar`                                                         | OSCAR connectivity, registered services, and target `[min_replicas, max_replicas]` bounds.              |
| `workload`                                                      | `LLMInferenceService` replicas, worker pods, `EndpointSlice` IPs, and discovered endpoints.             |
| `connected_models`, `unconnected_models`                        | Models wired via `AIGatewayRoute` vs. deployed models not yet attached.                                 |
| `gateway`                                                       | Controller status, CRDs, data plane, proxy Service, routes, and legacy `EnvoyExtensionPolicy`.          |
| `epp`                                                           | EPP Deployment/pod status and embedded `/verify` snapshot (routing stats, autoscaler, leader election). |
| `findings`                                                      | Array of `{severity, component, message, hint}` diagnostics (`OK`, `WARN`, `FAIL`).                     |

Representative output (truncated):

```json
{
  "timestamp": "2026-12-30T19:00:00Z",
  "kube_connected": true,
  "kube_context": "prod-cluster",
  "namespace": "oscar-svc",
  "model_name": "qwen2-5-05b-instruct",
  "gateway_name": "envoy-ai-gateway",
  "oscar": {
    "connected": true,
    "cluster_id": "local",
    "target_registered": true,
    "target_summary": { "name": "qwen2-5-05b-instruct", "min_replicas": 0, "max_replicas": 2 }
  },
  "workload": {
    "llm_service_exists": true,
    "desired_replicas": 1,
    "ready_worker_count": 1,
    "total_worker_count": 1,
    "discovered_endpoints": [
      { "name": "qwen2-5-05b-instruct-...", "address": "10.244.0.12", "port": 8000, "ready": true }
    ]
  },
  "connected_models": [
    { "model_name": "qwen2-5-05b-instruct", "route_accepted": "True", "ready_workers": 1 }
  ],
  "unconnected_models": [],
  "gateway": {
    "data_plane_status": "Available (1/1)",
    "target_gateway_exists": true,
    "local_gateway_port_open": true
  },
  "epp": {
    "deployment_status": "1/1 Ready",
    "verify_reachable": true,
    "verify": {
      "status": "ok",
      "mode": "composite_score",
      "autoscaler": {
        "dynamic_model_discovery": true,
        "oscar_scale_bounds": { "min_replicas": 0, "max_replicas": 2 }
      }
    }
  },
  "findings": [
    { "severity": "OK", "component": "Kubernetes", "message": "Cluster reachable.", "hint": "" }
  ]
}
```
