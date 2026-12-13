# Kubernetes Infrastructure & Discovery Adapter (`src/internal/infrastructure/k8s`)

This package implements cluster health pre-flight verification, endpoint discovery (`domain.EndpointDiscoveryPort`), and declarative mesh deployment automation.

## Files

| File                                                                                                                                      | Type       | Description                                                                                                                                                                   |
| :---------------------------------------------------------------------------------------------------------------------------------------- | :--------- | :---------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`endpoint_discovery.go`](endpoint_discovery.go)           | Go Source  | Queries Kubernetes for ready, non-terminating vLLM worker pods matching explicit model/workload labels (excluding router-scheduler/EPP pods) and propagates discovery errors. |
| [`endpoint_discovery_test.go`](endpoint_discovery_test.go) | Go Test    | Unit tests for label-based worker matching, readiness/termination filtering, and discovery error propagation across in-cluster and kubectl paths.                             |
| [`cluster_check.go`](cluster_check.go)                     | Go Source  | Pre-flight connectivity checker for Kubernetes API server with configurable retries, backoff, and diagnostics.                                                                |
| [`cluster_check_test.go`](cluster_check_test.go)           | Go Test    | Unit tests verifying immediate readiness, retry loops, failure after exhausted retries, and context cancellation.                                                             |
| [`deployer.go`](deployer.go)                               | Go Source  | Implements `Deployer` for Envoy Gateway, Envoy AI Gateway, EPP, and EnvoyExtensionPolicy using embedded manifests and idempotency checks.                                     |
| [`deployer_test.go`](deployer_test.go)                     | Go Test    | Unit tests for `DefaultKubeDeployer` checking idempotent skipping, manifest rendering, and rollout monitoring.                                                                |
| [`manifests/`](manifests/)                                  | Subpackage | Embeds baseline Kubernetes YAML templates (`epp-deployment.yaml`, `envoy-extension-policy.yaml`) via `//go:embed`.                                                            |
