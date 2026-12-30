---
title: Configuration & Status Schema
description: Exact YAML/JSON schema for FileConfig, ClusterConfig, DefaultsConfig, FederatedClusterConfig, and oscar-im status --json (MeshStatusReport).
weight: 30
---

Complete field-level schema for the persistent configuration file (`src/internal/config/file_config.go`), federation entries (`src/internal/config/settings.go`), and `oscar-im status --json` (`src/internal/infrastructure/k8s/mesh_status.go`).

## `FileConfig` (`config.yaml`)

| Field (YAML / JSON) | Type                       | Description                                                       |
| :------------------ | :------------------------- | :---------------------------------------------------------------- |
| `current_cluster`   | string                     | Key inside `clusters` used as the active OSCAR cluster.           |
| `clusters`          | `map[string]ClusterConfig` | Named OSCAR (and optional federated Kubernetes) cluster profiles. |
| `defaults`          | `DefaultsConfig`           | Default runtime parameters shared by `oscar-im` and `epp`.        |

## `ClusterConfig`

| Field             | YAML Tag                     | JSON Tag                     | Default                      | Notes                                                                 |
| :---------------- | :--------------------------- | :--------------------------- | :--------------------------- | :-------------------------------------------------------------------- |
| `Endpoint`        | `endpoint`                   | `endpoint`                   | `"https://localhost.direct"` | OSCAR REST API base URL.                                              |
| `AuthUser`        | `auth_user,omitempty`        | `auth_user,omitempty`        | `""`                         | Basic Auth username.                                                  |
| `AuthPassword`    | `auth_password,omitempty`    | `auth_password,omitempty`    | `""`                         | Basic Auth password.                                                  |
| `AuthToken`       | `auth_token,omitempty`       | `auth_token,omitempty`       | `""`                         | Bearer token (preferred over Basic Auth).                             |
| `SSLVerify`       | `ssl_verify`                 | `ssl_verify`                 | `false`                      | Verify OSCAR TLS certificate when `true`.                             |
| `KubeAPIServer`   | `kube_api_server,omitempty`  | `kube_api_server,omitempty`  | `""`                         | Remote Kubernetes API URL (`https://...`).                            |
| `KubeContext`     | `kube_context,omitempty`     | `kube_context,omitempty`     | `""`                         | Local-only kubeconfig context (unsupported inside EPP pod).           |
| `KubeconfigPath`  | `kubeconfig_path,omitempty`  | `kubeconfig_path,omitempty`  | `""`                         | Local-only kubeconfig path (unsupported inside EPP pod).              |
| `KubeToken`       | `kube_token,omitempty`       | `-` _(redacted)_             | `""`                         | Bearer token for remote Kubernetes API server.                        |
| `KubeTokenFile`   | `kube_token_file,omitempty`  | `kube_token_file,omitempty`  | `""`                         | Path to Bearer token file (bundled into federation Secret by `init`). |
| `KubeCAFile`      | `kube_ca_file,omitempty`     | `kube_ca_file,omitempty`     | `""`                         | Path to CA cert file (bundled into federation Secret by `init`).      |
| `Namespace`       | `namespace,omitempty`        | `namespace,omitempty`        | `""`                         | Remote cluster target namespace override.                             |
| `RoutableAddress` | `routable_address,omitempty` | `routable_address,omitempty` | `""`                         | Reachable IP/hostname, or `"pod_ip"` for flat cluster-mesh networks.  |
| `RoutablePort`    | `routable_port,omitempty`    | `routable_port,omitempty`    | `0`                          | Optional port override (`0..65535`; `0` uses worker port).            |

## `DefaultsConfig`

| Field                         | YAML / JSON Tag                               | Type       | Built-in Default         | `config set`? |
| :---------------------------- | :-------------------------------------------- | :--------- | :----------------------- | :------------ |
| `Namespace`                   | `namespace`                                   | string     | `"oscar-svc"`            | Yes           |
| `Model`                       | `model`                                       | string     | `"qwen2-5-05b-instruct"` | Yes           |
| `HTTPPort`                    | `http_port`                                   | int        | `9091`                   | Yes           |
| `GRPCPort`                    | `grpc_port`                                   | int        | `9002`                   | Yes           |
| `WorkerWaitTimeout`           | `worker_wait_timeout_sec`                     | int        | `30`                     | Yes           |
| `RoutingMode`                 | `routing_mode,omitempty`                      | string     | `"composite_score"`      | Yes           |
| `CompositeWeightKV`           | `weight_kv,omitempty`                         | `*float64` | `1.0`                    | No (YAML/env) |
| `CompositeWeightWaiting`      | `weight_waiting,omitempty`                    | `*float64` | `0.5`                    | No (YAML/env) |
| `CompositeWeightRunning`      | `weight_running,omitempty`                    | `*float64` | `0.1`                    | No (YAML/env) |
| `MetricsScrapeTimeoutSec`     | `metrics_scrape_timeout_sec,omitempty`        | float64    | `1.5`                    | Yes           |
| `MetricsMaxAgeSec`            | `metrics_max_age_sec,omitempty`               | float64    | `10.0`                   | Yes           |
| `AutoscalerMode`              | `autoscaler_mode,omitempty`                   | string     | `"active"`               | No (YAML/env) |
| `KVCacheUpscaleThreshold`     | `kv_cache_upscale_threshold,omitempty`        | float64    | `0.80`                   | Yes           |
| `KVCacheDownscaleThreshold`   | `kv_cache_downscale_threshold,omitempty`      | `*float64` | `0.30`                   | No (YAML/env) |
| `WaitingQueueUpscaleThresh`   | `waiting_queue_upscale_threshold,omitempty`   | `*int`     | `5`                      | Yes           |
| `WaitingQueueDownscaleThresh` | `waiting_queue_downscale_threshold,omitempty` | `*int`     | `0`                      | No (YAML/env) |
| `ScaleUpCooldownSec`          | `scale_up_cooldown_sec,omitempty`             | `*int`     | `30`                     | No (YAML/env) |
| `ScaleDownCooldownSec`        | `scale_down_cooldown_sec,omitempty`           | `*int`     | `120`                    | No (YAML/env) |
| `ReconcileIntervalSec`        | `reconcile_interval_sec,omitempty`            | `*int`     | `10`                     | No (YAML/env) |
| `FederatedClusters`           | `federated_clusters,omitempty`                | `[]string` | `nil`                    | No (YAML/env) |

Pointer fields (`*int`, `*float64`) distinguish explicitly configured `0` values from omitted fields during `FromEnv()` merging.

## `FederatedClusterConfig`

Used in `EPP_FEDERATED_CLUSTERS_FILE` (YAML array) or `EPP_FEDERATED_CLUSTERS_JSON` (JSON array), and generated inside the `oscar-inferencemesh-epp-federation` Secret as `federated-clusters.yaml`.

| Field              | YAML / JSON Tag                        | Type   | Validation (`validateFederatedClusters`)                                                                     |
| :----------------- | :------------------------------------- | :----- | :----------------------------------------------------------------------------------------------------------- |
| `cluster_id`       | `cluster_id`                           | string | Required, unique across list.                                                                                |
| `namespace`        | `namespace,omitempty`                  | string | Optional namespace override.                                                                                 |
| `kube_api_server`  | `kube_api_server,omitempty`            | string | Valid `https://` URL; required for remote clusters in-cluster.                                               |
| `kube_context`     | `kube_context,omitempty`               | string | Local-only alternative (rejected by `BuildFederationSecretData` for in-cluster pods).                        |
| `kubeconfig_path`  | `kubeconfig_path,omitempty`            | string | Local-only alternative (rejected by `BuildFederationSecretData` for in-cluster pods).                        |
| `kube_token`       | `yaml:"kube_token,omitempty" json:"-"` | string | Redacted from JSON. Required (or `kube_token_file`) when using `kube_api_server` without kubeconfig.         |
| `kube_token_file`  | `kube_token_file,omitempty`            | string | Path to token file; rewritten to `/etc/oscar-im/federation/token-<safeID>` inside Secret.                    |
| `kube_ca_file`     | `kube_ca_file,omitempty`               | string | Required with `kube_api_server` without kubeconfig; rewritten to `/etc/oscar-im/federation/ca-<safeID>.crt`. |
| `routable_address` | `routable_address,omitempty`           | string | Required for non-local clusters (`"pod_ip"` or IP/hostname).                                                 |
| `routable_port`    | `routable_port,omitempty`              | int    | `0..65535`.                                                                                                  |
| `local`            | `local,omitempty`                      | bool   | Skips remote API/address checks when `true`.                                                                 |

## `oscar-im status --json` (`MeshStatusReport`)

Top-level JSON structure returned by `oscar-im status --json` (`src/internal/infrastructure/k8s/mesh_status.go`):

```json
{
  "timestamp": "2026-12-30T19:00:00Z",
  "kube_connected": true,
  "kube_context": "kind-oscar-test-...",
  "kube_endpoint": "Kubernetes control plane is running at https://127.0.0.1:...",
  "kube_error": "",
  "namespace": "oscar-svc",
  "model_name": "qwen2-5-05b-instruct",
  "gateway_name": "envoy-ai-gateway",
  "oscar": {
    "connected": true,
    "cluster_id": "local",
    "endpoint": "https://localhost.direct",
    "adapter_mode": "oscar-rest",
    "error": "",
    "registered_services": ["qwen2-5-05b-instruct"],
    "target_registered": true,
    "target_summary": {
      "name": "qwen2-5-05b-instruct",
      "image": "ghcr.io/grycap/kserve-vllm-openai-cpu:v0.22.1",
      "cpu": "2.0",
      "memory": "5.5Gi",
      "cluster_id": "local",
      "min_replicas": 0,
      "max_replicas": 2,
      "current_min_scale": 0,
      "scale_bounds_configured": true,
      "scale_source": "kserve"
    }
  },
  "workload": {
    "llm_service_exists": true,
    "desired_replicas": 1,
    "worker_pods": [
      {
        "name": "qwen2-5-05b-instruct-...",
        "role": "worker",
        "phase": "Running",
        "ready": "1/1",
        "all_ready": true,
        "restarts": 0,
        "pod_ip": "10.244.0.12",
        "node": "oscar-test-control-plane",
        "issue": "",
        "is_terminating": false
      }
    ],
    "ready_worker_count": 1,
    "total_worker_count": 1,
    "router_scheduler": null,
    "endpoint_slice_ips": ["10.244.0.12"],
    "discovered_endpoints": [
      {
        "name": "qwen2-5-05b-instruct-...",
        "address": "10.244.0.12",
        "port": 8000,
        "namespace": "oscar-svc",
        "model_name": "qwen2-5-05b-instruct",
        "ready": true
      }
    ],
    "discovery_error": ""
  },
  "connected_models": [
    {
      "model_name": "qwen2-5-05b-instruct",
      "route_name": "qwen2-5-05b-instruct-ai-route",
      "route_accepted": "True",
      "gateway_refs": ["envoy-ai-gateway"],
      "backend_target": "InferencePool/qwen2-5-05b-instruct-pool (port=8000, epp=oscar-inferencemesh-epp:9002)",
      "registered_in_oscar": true,
      "desired_replicas": 1,
      "ready_workers": 1,
      "total_workers": 1,
      "worker_pods": [],
      "discovered_endpoints": [],
      "is_epp_default_target": true
    }
  ],
  "unconnected_models": [],
  "gateway": {
    "envoy_controller_status": "Available (1/1)",
    "ai_gateway_controller_status": "Available (1/1)",
    "ai_gateway_crds_missing": false,
    "ai_gateway_crd_error": "",
    "data_plane_status": "Available (1/1)",
    "target_gateway_exists": true,
    "gateways": [
      {
        "namespace": "oscar-svc",
        "name": "envoy-ai-gateway",
        "class_name": "eg",
        "programmed": "True",
        "addresses": []
      }
    ],
    "gateway_service": "envoy-gateway-system/envoy-oscar-svc-envoy-ai-gateway-... (NodePort, port 8080 -> nodePort 31234)",
    "local_gateway_port_open": true,
    "ai_gateway_routes": [
      {
        "namespace": "oscar-svc",
        "name": "qwen2-5-05b-instruct-ai-route",
        "models": ["qwen2-5-05b-instruct"],
        "gateway_refs": ["envoy-ai-gateway"],
        "backend_refs": ["qwen2-5-05b-instruct-pool"],
        "accepted": "True"
      }
    ],
    "extension_policy": {
      "exists": false,
      "name": "envoy-ai-gateway-epp-ext-proc",
      "target_kind": "",
      "target_name": "",
      "target_exists": true,
      "backend_ref": "",
      "fail_open": false,
      "accepted": ""
    }
  },
  "epp": {
    "deployment_status": "1/1 Ready",
    "ready_replicas": 1,
    "desired_replicas": 1,
    "pod_name": "oscar-inferencemesh-epp-...",
    "pod_phase": "Running",
    "pod_ip": "10.244.0.15",
    "verify_reachable": true,
    "verify_source": "cluster svc/oscar-inferencemesh-epp (ephemeral port-forward)",
    "verify_error": "",
    "verify": {
      "status": "ok",
      "mode": "composite_score",
      "config": {
        "model_name": "qwen2-5-05b-instruct",
        "namespace": "oscar-svc",
        "default_backend_fqdn": "qwen2-5-05b-instruct-kserve-workload-svc.oscar-svc.svc.cluster.local",
        "routing_mode": "composite_score"
      },
      "picker": {
        "total_requests_processed": 0,
        "recent_decisions_buffered": 0
      },
      "autoscaler": {
        "service_name": "qwen2-5-05b-instruct",
        "total_evaluations": 1,
        "dynamic_model_discovery": true,
        "connected_models": ["qwen2-5-05b-instruct"],
        "models": [],
        "oscar_cluster": {
          "connected": true,
          "adapter_mode": "oscar-rest",
          "error": ""
        },
        "oscar_scale_bounds": { "min_replicas": 0, "max_replicas": 2, "configured": true },
        "last_scaling_decision": {
          "action": "no_op",
          "current_replicas": 1,
          "desired_replicas": 1,
          "reason": "..."
        }
      }
    }
  },
  "findings": [
    {
      "severity": "OK",
      "component": "Kubernetes",
      "message": "Cluster reachable (context: kind-oscar-test-...).",
      "hint": ""
    }
  ]
}
```
