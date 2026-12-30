// Package k8s provides deployment automation and resource orchestration for Envoy AI Gateway and EPP.
package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/k8s/manifests"
	"gopkg.in/yaml.v3"
)

const (
	// oscarAuthSecretName stores OSCAR control-plane credentials mounted into the EPP pod.
	oscarAuthSecretName = "oscar-inferencemesh-epp-oscar-auth"
	// federationSecretName stores remote cluster CA/token files and federated-clusters.yaml.
	federationSecretName = "oscar-inferencemesh-epp-federation"
	// federationMountPath is the in-container directory where federationSecretName is mounted.
	federationMountPath = "/etc/oscar-im/federation"
	// federationConfigFilename is the YAML config filename inside federationSecretName.
	federationConfigFilename = "federated-clusters.yaml"
	// eppLeaderLeaseName is the coordination.k8s.io/v1 Lease name used for EPP leader election.
	eppLeaderLeaseName = "oscar-inferencemesh-epp-leader"
	// eppPDBName is the PodDisruptionBudget name created when EPP runs with 2+ replicas.
	eppPDBName = "oscar-inferencemesh-epp"
)

var (
	// safeSecretKeySanitizer replaces characters invalid in Kubernetes Secret keys with "-".
	safeSecretKeySanitizer = regexp.MustCompile(`[^a-zA-Z0-9._-]`)
	// serviceConvergePollInterval controls the delay between Envoy Service convergence polls.
	serviceConvergePollInterval = time.Second
)

// EPPDeployOptions contains configuration settings for deploying the Endpoint Picker.
type EPPDeployOptions struct {
	Namespace            string
	ModelName            string
	EPPImage             string
	HTTPPort             int
	GRPCPort             int
	Replicas             int
	LeaderElection       string
	FederatedClusters    []config.FederatedClusterConfig
	OscarEndpoint        string
	OscarClusterID       string
	OscarVerifySSL       string
	OscarAuthUser        string
	OscarAuthPassword    string
	OscarAuthToken       string
	RoutingMode          string
	WeightKV             string
	WeightWaiting        string
	WeightRunning        string
	MetricsTimeoutSec    string
	MetricsMaxAgeSec     string
	AutoscalerMode       string
	KVCacheThreshold     string
	KVCacheDownThreshold string
	QueueThreshold       string
	QueueDownThreshold   string
	ScaleUpCooldownSec   string
	ScaleDownCooldownSec string
	ReconcileIntervalSec string
	WorkerWaitTimeout    string
	DiskManifestPath     string
	Force                bool
}

// ExtensionPolicyOptions contains configuration for configuring the EnvoyExtensionPolicy ext_proc filter.
type ExtensionPolicyOptions struct {
	Namespace           string
	GatewayName         string
	EPPServiceName      string
	EPPGRPCPort         int
	ExtensionPolicyName string
	DiskManifestPath    string
	Force               bool
}

// GatewayDataPlaneOptions configures the EnvoyProxy, GatewayClass, and Gateway data plane.
type GatewayDataPlaneOptions struct {
	GatewayName        string
	GatewayNamespace   string
	GatewayPort        int
	GatewayServiceType string
	GatewayNodePort    int
	DiskManifestPath   string
	Force              bool
}

// ModelRouteOptions configures connecting a model backend to the Envoy AI Gateway.
type ModelRouteOptions struct {
	Namespace         string
	ModelName         string
	GatewayName       string
	GatewayNamespace  string
	TargetBackendHost string
	TargetBackendPort int
	EPPServiceName    string
	EPPGRPCPort       int
	DiskManifestPath  string
	Force             bool
}

// Deployer defines the contract for deploying, updating, and removing mesh components.
type Deployer interface {
	DeployGateway(ctx context.Context, force bool) error
	DeployGatewayDataPlane(ctx context.Context, opts GatewayDataPlaneOptions) error
	DeployEPP(ctx context.Context, opts EPPDeployOptions) error
	DeployExtensionPolicy(ctx context.Context, opts ExtensionPolicyOptions) error
	ConnectModelRoute(ctx context.Context, opts ModelRouteOptions) error
	DisconnectModelRoute(ctx context.Context, opts ModelRouteOptions) error
	RemoveGatewayDataPlane(ctx context.Context, opts GatewayDataPlaneOptions) error
	RemoveGateway(ctx context.Context) error
	RemoveEPP(ctx context.Context, opts EPPDeployOptions) error
	RemoveExtensionPolicy(ctx context.Context, opts ExtensionPolicyOptions) error
}

// CommandWithStdinRunner executes an external CLI command with optional standard input.
type CommandWithStdinRunner func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)

// DefaultKubeDeployer implements Deployer using kubectl and helm with embedded manifests.
type DefaultKubeDeployer struct {
	CommandRunner       CommandWithStdinRunner
	DialTCP             func(ctx context.Context, address string) error
	LookPath            func(file string) (string, error)
	EnvoyGatewayVersion string
	AIGatewayVersion    string
}

// lookPath resolves an executable path using the injectable LookPath hook when set.
func (d *DefaultKubeDeployer) lookPath(file string) (string, error) {
	if d.LookPath != nil {
		return d.LookPath(file)
	}
	return exec.LookPath(file)
}

// rejectControlChars rejects ASCII control characters (including newlines) in template inputs.
func rejectControlChars(field, val string) error {
	for _, r := range val {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s must not contain control characters or newlines", field)
		}
	}
	return nil
}

// NewDefaultKubeDeployer initializes a DefaultKubeDeployer.
func NewDefaultKubeDeployer() *DefaultKubeDeployer {
	return &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			if len(stdin) > 0 {
				cmd.Stdin = strings.NewReader(string(stdin))
			}
			return cmd.CombinedOutput()
		},
		DialTCP: func(ctx context.Context, address string) error {
			conn, err := (&net.Dialer{Timeout: 1500 * time.Millisecond}).DialContext(ctx, "tcp", address)
			if err != nil {
				return err
			}
			_ = conn.Close()
			return nil
		},
		EnvoyGatewayVersion: "1.9.3",
		AIGatewayVersion:    "1.2.0",
	}
}

// requiredAIGatewayCRDs lists the Envoy AI Gateway CRDs that must be Established before
// deploying the controller or attaching AIGatewayRoute resources.
var requiredAIGatewayCRDs = []string{
	"aigatewayroutes.aigateway.envoyproxy.io",
	"aiservicebackends.aigateway.envoyproxy.io",
}

// envoyGatewayInferencePoolRBACName names the ClusterRole/ClusterRoleBinding granting
// Envoy Gateway read access to Gateway API Inference Extension InferencePool resources.
const envoyGatewayInferencePoolRBACName = "envoy-gateway-inferencepool-reader"

// envoyGatewayInferencePoolRBAC defines the ClusterRole and ClusterRoleBinding manifest
// applied ahead of the Envoy Gateway Helm release to avoid cache-sync 403 errors.
const envoyGatewayInferencePoolRBAC = `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: envoy-gateway-inferencepool-reader
rules:
  - apiGroups:
      - inference.networking.k8s.io
    resources:
      - inferencepools
      - inferencepools/status
    verbs:
      - get
      - list
      - watch
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: envoy-gateway-inferencepool-reader
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: envoy-gateway-inferencepool-reader
subjects:
  - kind: ServiceAccount
    name: envoy-gateway
    namespace: envoy-gateway-system
`

// envoyGatewayHelmValues configures Envoy Gateway with Backend API, EnvoyPatchPolicy,
// and InferencePool extensionManager hooks pointing to ai-gateway-controller.
const envoyGatewayHelmValues = `config:
  envoyGateway:
    gateway:
      controllerName: gateway.envoyproxy.io/gatewayclass-controller
    logging:
      level:
        default: info
    provider:
      type: Kubernetes
    extensionApis:
      enableBackend: true
      enableEnvoyPatchPolicy: true
    extensionManager:
      backendResources:
        - group: inference.networking.k8s.io
          kind: InferencePool
          version: v1
      hooks:
        xdsTranslator:
          translation:
            listener:
              includeAll: true
            route:
              includeAll: true
            cluster:
              includeAll: true
            secret:
              includeAll: true
          post:
            - Translation
            - Cluster
            - Route
      service:
        fqdn:
          hostname: ai-gateway-controller.envoy-ai-gateway-system.svc.cluster.local
          port: 1063
`

// helmSupportsForceConflicts returns true when `helm version --short` reports Helm v4 or newer.
func helmSupportsForceConflicts(versionOutput string) bool {
	v := strings.TrimSpace(versionOutput)
	v = strings.TrimPrefix(v, "v")
	majorStr, _, found := strings.Cut(v, ".")
	if !found || majorStr == "" {
		return false
	}
	major, err := strconv.Atoi(majorStr)
	return err == nil && major >= 4
}

// helmExtraUpgradeArgs returns --force-conflicts when running under Helm v4 or newer.
func (d *DefaultKubeDeployer) helmExtraUpgradeArgs(ctx context.Context) []string {
	out, err := d.CommandRunner(ctx, nil, "helm", "version", "--short")
	if err == nil && helmSupportsForceConflicts(string(out)) {
		return []string{"--force-conflicts"}
	}
	return nil
}

// DeployGateway provisions Envoy Gateway and Envoy AI Gateway via Helm charts with idempotency.
func (d *DefaultKubeDeployer) DeployGateway(ctx context.Context, force bool) error {
	// Verify helm exists
	if _, err := d.lookPath("helm"); err != nil {
		return fmt.Errorf("helm not found in PATH: please install helm first")
	}

	// Idempotency check: are both deployments Available, Backend + InferencePool extensionManager enabled, RBAC configured, and AI Gateway CRDs established?
	if !force {
		egReady := d.isDeploymentAvailable(ctx, "envoy-gateway-system", "envoy-gateway")
		aiegReady := d.isDeploymentAvailable(ctx, "envoy-ai-gateway-system", "ai-gateway-controller")
		backendEnabled := d.isBackendAPIEnabled(ctx)
		inferencePoolEnabled := d.isInferencePoolExtensionEnabled(ctx)
		inferencePoolRBACReady := d.isInferencePoolRBACReady(ctx)
		crdsReady := d.areAIGatewayCRDsEstablished(ctx)

		if egReady && aiegReady && backendEnabled && inferencePoolEnabled && inferencePoolRBACReady && crdsReady {
			return nil
		}
	}

	extraArgs := d.helmExtraUpgradeArgs(ctx)

	// 1. Deploy Envoy Gateway (ensure InferencePool RBAC first so the controller never hits 403 during cache sync)
	if err := d.applyEnvoyGatewayInferencePoolRBAC(ctx); err != nil {
		return err
	}

	egArgs := []string{
		"upgrade", "-i", "eg", "oci://docker.io/envoyproxy/gateway-helm",
		"--version", d.EnvoyGatewayVersion,
		"--namespace", "envoy-gateway-system",
		"--create-namespace",
	}
	egArgs = append(egArgs, extraArgs...)
	egArgs = append(egArgs, "-f", "-")
	out, err := d.CommandRunner(ctx, []byte(envoyGatewayHelmValues), "helm", egArgs...)
	if err != nil {
		return fmt.Errorf("failed to deploy Envoy Gateway helm release: %w (%s)", err, string(out))
	}

	// Wait for Envoy Gateway rollout
	out, err = d.CommandRunner(ctx, nil, "kubectl", "-n", "envoy-gateway-system", "wait",
		"--for=condition=Available", "deployment/envoy-gateway", "--timeout=180s")
	if err != nil {
		return fmt.Errorf("timeout waiting for Envoy Gateway rollout: %w (%s)", err, string(out))
	}

	// 2. Deploy Envoy AI Gateway CRDs (wait for any terminating CRDs so Helm SSA never patches a deleting object)
	d.waitForTerminatingCRDs(ctx, requiredAIGatewayCRDs)

	crdArgs := []string{
		"upgrade", "-i", "aieg-crd", "oci://docker.io/envoyproxy/ai-gateway-crds-helm",
		"--version", d.AIGatewayVersion,
		"--namespace", "envoy-ai-gateway-system",
		"--create-namespace",
	}
	crdArgs = append(crdArgs, extraArgs...)
	out, err = d.CommandRunner(ctx, nil, "helm", crdArgs...)
	if err != nil {
		return fmt.Errorf("failed to deploy Envoy AI Gateway CRDs: %w (%s)", err, string(out))
	}

	if err := d.waitForAIGatewayCRDsEstablished(ctx, "60s"); err != nil {
		return err
	}

	// 3. Deploy Envoy AI Gateway Controller
	aiegArgs := []string{
		"upgrade", "-i", "aieg", "oci://docker.io/envoyproxy/ai-gateway-helm",
		"--version", d.AIGatewayVersion,
		"--namespace", "envoy-ai-gateway-system",
		"--create-namespace",
	}
	aiegArgs = append(aiegArgs, extraArgs...)
	out, err = d.CommandRunner(ctx, nil, "helm", aiegArgs...)
	if err != nil {
		return fmt.Errorf("failed to deploy Envoy AI Gateway Controller: %w (%s)", err, string(out))
	}

	// Wait for Envoy AI Gateway rollout
	out, err = d.CommandRunner(ctx, nil, "kubectl", "-n", "envoy-ai-gateway-system", "wait",
		"--for=condition=Available", "deployment/ai-gateway-controller", "--timeout=180s")
	if err != nil {
		return fmt.Errorf("timeout waiting for Envoy AI Gateway rollout: %w (%s)", err, string(out))
	}

	return nil
}

// DeployGatewayDataPlane deploys the GatewayClass, EnvoyProxy, and Gateway listener resources.
func (d *DefaultKubeDeployer) DeployGatewayDataPlane(ctx context.Context, opts GatewayDataPlaneOptions) error {
	if err := ValidateGatewayDataPlaneOptions(opts); err != nil {
		return err
	}

	gwName, gwNS, gwPort, svcType, gwNodePort := normalizeGatewayDataPlaneOpts(opts)

	rawYAML, err := manifests.GetEnvoyGatewayManifest(opts.DiskManifestPath)
	if err != nil {
		return fmt.Errorf("failed to load EnvoyGateway manifest: %w", err)
	}

	rendered := manifests.RenderManifest(rawYAML, map[string]string{
		"GATEWAY_NAME":          gwName,
		"GATEWAY_NAMESPACE":     gwNS,
		"GATEWAY_PORT":          strconv.Itoa(gwPort),
		"GATEWAY_SERVICE_TYPE":  svcType,
		"GATEWAY_SERVICE_PATCH": renderGatewayServicePatch(svcType, gwPort, gwNodePort),
	})

	if out, err := d.CommandRunner(ctx, []byte(rendered), "kubectl", "apply", "-f", "-"); err != nil {
		return fmt.Errorf("failed to apply Gateway data-plane manifest: %w (%s)", err, string(out))
	}

	if err := d.waitForEnvoyDataPlane(ctx, gwName, gwNS); err != nil {
		return err
	}
	return d.waitForEnvoyServiceConverged(ctx, gwName, gwNS, gwPort, svcType, gwNodePort)
}

// waitForEnvoyServiceConverged polls the Envoy proxy Service until its type (and explicit
// NodePort, when requested) matches the desired GatewayDataPlaneOptions.
func (d *DefaultKubeDeployer) waitForEnvoyServiceConverged(ctx context.Context, gwName, gwNS string, gwPort int, svcType string, gwNodePort int) error {
	label := fmt.Sprintf("gateway.envoyproxy.io/owning-gateway-name=%s", gwName)
	var lastObserved string

	for attempt := 0; attempt < 30; attempt++ {
		out, err := d.CommandRunner(ctx, nil, "kubectl", "get", "svc", "-n", "envoy-gateway-system",
			"-l", label, "-o", "json")
		if err == nil {
			var svcList struct {
				Items []gatewayServiceItem `json:"items"`
			}
			if json.Unmarshal(out, &svcList) == nil {
				if svc, ok := selectGatewayService(svcList.Items, gwNS); ok {
					port := selectGatewayServicePort(svc.Spec.Ports, gwPort)
					actualType := svc.Spec.Type
					if actualType == "" {
						actualType = "ClusterIP"
					}
					lastObserved = fmt.Sprintf("type=%s, nodePort=%d", actualType, port.NodePort)

					typeMatches := actualType == svcType
					portMatches := true
					if svcType == "NodePort" {
						if gwNodePort > 0 {
							portMatches = int(port.NodePort) == gwNodePort
						} else {
							portMatches = port.NodePort > 0
						}
					}
					if typeMatches && portMatches {
						return nil
					}
				} else {
					lastObserved = "service not found"
				}
			} else {
				lastObserved = "invalid service JSON"
			}
		} else {
			lastObserved = err.Error()
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(serviceConvergePollInterval):
		}
	}

	expected := fmt.Sprintf("type=%s", svcType)
	if svcType == "NodePort" {
		if gwNodePort > 0 {
			expected += fmt.Sprintf(", nodePort=%d", gwNodePort)
		} else {
			expected += ", nodePort>0"
		}
	}
	return fmt.Errorf("timed out waiting for Envoy proxy Service for gateway '%s/%s' to converge (expected %s; last observed %s)", gwNS, gwName, expected, lastObserved)
}

// waitForEnvoyDataPlane waits for the Gateway-owned Envoy proxy Deployment to appear
// in envoy-gateway-system and report condition=Available, matching owning-gateway-namespace
// when present (falling back to the first unlabeled match).
func (d *DefaultKubeDeployer) waitForEnvoyDataPlane(ctx context.Context, gwName, gwNS string) error {
	label := fmt.Sprintf("gateway.envoyproxy.io/owning-gateway-name=%s", gwName)
	var deployName string
	for attempt := 0; attempt < 30; attempt++ {
		out, err := d.CommandRunner(ctx, nil, "kubectl", "get", "deployment", "-n", "envoy-gateway-system",
			"-l", label, "-o", "json")
		if err == nil {
			var list struct {
				Items []struct {
					Metadata struct {
						Name   string            `json:"name"`
						Labels map[string]string `json:"labels"`
					} `json:"metadata"`
				} `json:"items"`
			}
			if json.Unmarshal(out, &list) == nil {
				var fallback string
				for _, item := range list.Items {
					if item.Metadata.Name == "" {
						continue
					}
					ownerNS := item.Metadata.Labels["gateway.envoyproxy.io/owning-gateway-namespace"]
					if ownerNS == gwNS && gwNS != "" {
						deployName = item.Metadata.Name
						break
					}
					if ownerNS == "" && fallback == "" {
						fallback = item.Metadata.Name
					}
				}
				if deployName == "" && fallback != "" {
					deployName = fallback
				}
				if deployName != "" {
					break
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(serviceConvergePollInterval):
		}
	}
	if deployName == "" {
		return fmt.Errorf("timed out waiting for Envoy proxy Deployment for gateway '%s/%s'", gwNS, gwName)
	}

	out, err := d.CommandRunner(ctx, nil, "kubectl", "-n", "envoy-gateway-system", "wait",
		"--for=condition=Available", "deployment/"+deployName, "--timeout=120s")
	if err != nil {
		return fmt.Errorf("timeout waiting for Envoy proxy deployment '%s': %w (%s)", deployName, err, string(out))
	}
	return nil
}

// RemoveGatewayDataPlane deletes the Gateway and EnvoyProxy resources for the configured Gateway.
func (d *DefaultKubeDeployer) RemoveGatewayDataPlane(ctx context.Context, opts GatewayDataPlaneOptions) error {
	gwName, gwNS, _, _, _ := normalizeGatewayDataPlaneOpts(opts)
	if out, err := d.CommandRunner(ctx, nil, "kubectl", "delete", "gateway", gwName, "-n", gwNS, "--ignore-not-found=true"); err != nil {
		return fmt.Errorf("failed to delete Gateway %s/%s: %w (%s)", gwNS, gwName, err, string(out))
	}
	if out, err := d.CommandRunner(ctx, nil, "kubectl", "delete", "envoyproxy", gwName+"-proxy-config", "-n", gwNS, "--ignore-not-found=true"); err != nil {
		return fmt.Errorf("failed to delete EnvoyProxy %s-proxy-config: %w (%s)", gwName, err, string(out))
	}
	return nil
}

// ConnectModelRoute creates or updates InferencePool and AIGatewayRoute for a model.
func (d *DefaultKubeDeployer) ConnectModelRoute(ctx context.Context, opts ModelRouteOptions) error {
	norm := normalizeModelRouteOpts(opts)
	if norm.ModelName == "" {
		return fmt.Errorf("model name is required")
	}
	for _, field := range []struct {
		name string
		val  string
	}{
		{"namespace", norm.Namespace},
		{"model name", norm.ModelName},
		{"gateway name", norm.GatewayName},
		{"gateway namespace", norm.GatewayNamespace},
	} {
		if err := rejectControlChars(field.name, field.val); err != nil {
			return err
		}
	}

	rawYAML, err := manifests.GetAIGatewayRouteManifest(norm.DiskManifestPath)
	if err != nil {
		return fmt.Errorf("failed to load AIGatewayRoute manifest: %w", err)
	}

	rendered := manifests.RenderManifest(rawYAML, map[string]string{
		"NAMESPACE":               norm.Namespace,
		"MODEL_NAME":              norm.ModelName,
		"GATEWAY_NAME":            norm.GatewayName,
		"GATEWAY_NAMESPACE":       norm.GatewayNamespace,
		"INFERENCE_POOL_NAME":     norm.ModelName + "-pool",
		"EPP_SERVICE_NAME":        norm.EPPServiceName,
		"EPP_GRPC_PORT":           strconv.Itoa(norm.EPPGRPCPort),
		"BACKEND_NAME":            norm.ModelName + "-eg-backend",
		"AI_SERVICE_BACKEND_NAME": norm.ModelName + "-backend",
		"ROUTE_NAME":              norm.ModelName + "-ai-route",
		"ROUTE_RULE_NAME":         norm.ModelName + "-inference-rule",
		"TARGET_BACKEND_HOST":     norm.TargetBackendHost,
		"TARGET_BACKEND_PORT":     strconv.Itoa(norm.TargetBackendPort),
	})

	if out, err := d.CommandRunner(ctx, []byte(rendered), "kubectl", "apply", "-f", "-"); err != nil {
		outStr := string(out)
		if isMissingAIGatewayCRDError(outStr) {
			return fmt.Errorf("failed to apply AIGatewayRoute manifest for '%s': %w (%s) — Envoy AI Gateway CRDs are missing; run 'oscar-im init --force' (or './scripts/production/deploy-gateway.sh') to restore them", norm.ModelName, err, outStr)
		}
		return fmt.Errorf("failed to apply AIGatewayRoute manifest for '%s': %w (%s)", norm.ModelName, err, outStr)
	}
	return nil
}

// DisconnectModelRoute removes AIGatewayRoute, InferencePool, and any legacy Backend/AIServiceBackend for a model.
func (d *DefaultKubeDeployer) DisconnectModelRoute(ctx context.Context, opts ModelRouteOptions) error {
	norm := normalizeModelRouteOpts(opts)
	if norm.ModelName == "" {
		return fmt.Errorf("model name is required")
	}

	resources := []struct {
		kind string
		name string
	}{
		{"aigatewayroute", norm.ModelName + "-ai-route"},
		{"inferencepool", norm.ModelName + "-pool"},
		{"aiservicebackend", norm.ModelName + "-backend"},
		{"backend", norm.ModelName + "-eg-backend"},
	}
	for _, res := range resources {
		out, err := d.CommandRunner(ctx, nil, "kubectl", "delete", res.kind, res.name, "-n", norm.Namespace, "--ignore-not-found=true")
		if err != nil {
			return fmt.Errorf("failed to delete %s %s: %w (%s)", res.kind, res.name, err, string(out))
		}
	}
	return nil
}

// normalizeGatewayDataPlaneOpts applies defaults for Gateway name, namespace, port, and Service type.
func normalizeGatewayDataPlaneOpts(opts GatewayDataPlaneOptions) (name, ns string, port int, svcType string, nodePort int) {
	name = opts.GatewayName
	if name == "" {
		name = "envoy-ai-gateway"
	}
	ns = opts.GatewayNamespace
	if ns == "" {
		ns = "oscar-svc"
	}
	port = opts.GatewayPort
	if port <= 0 {
		port = 8080
	}
	svcType = opts.GatewayServiceType
	if svcType == "" {
		svcType = "NodePort"
	}
	return name, ns, port, svcType, opts.GatewayNodePort
}

// ValidateGatewayDataPlaneOptions checks that the requested Envoy proxy Service type and optional NodePort are valid.
func ValidateGatewayDataPlaneOptions(opts GatewayDataPlaneOptions) error {
	name, ns, _, svcType, nodePort := normalizeGatewayDataPlaneOpts(opts)
	if err := rejectControlChars("gateway name", name); err != nil {
		return err
	}
	if err := rejectControlChars("gateway namespace", ns); err != nil {
		return err
	}
	switch svcType {
	case "NodePort", "LoadBalancer", "ClusterIP":
	default:
		return fmt.Errorf("unsupported gateway service type %q (must be NodePort, LoadBalancer, or ClusterIP)", svcType)
	}
	if nodePort < 0 || (nodePort > 0 && (nodePort < 30000 || nodePort > 32767)) {
		return fmt.Errorf("gateway nodePort must be 0 (auto-assign) or in range 30000-32767, got %d", nodePort)
	}
	if nodePort > 0 && svcType != "NodePort" {
		return fmt.Errorf("gateway nodePort %d is only valid when gateway service type is NodePort (got %q)", nodePort, svcType)
	}
	return nil
}

// renderGatewayServicePatch returns the optional StrategicMerge YAML fragment pinning
// a specific NodePort on the Envoy proxy Service, or "" when not applicable.
func renderGatewayServicePatch(svcType string, gwPort, gwNodePort int) string {
	if svcType != "NodePort" || gwNodePort <= 0 {
		return ""
	}
	return fmt.Sprintf(`
        patch:
          type: StrategicMerge
          value:
            spec:
              ports:
                - name: http-%d
                  port: %d
                  targetPort: %d
                  nodePort: %d
                  protocol: TCP`, gwPort, gwPort, gwPort, gwNodePort)
}

// normalizeModelRouteOpts fills default namespace, gateway, backend host/port, and EPP
// service fields on ModelRouteOptions.
func normalizeModelRouteOpts(opts ModelRouteOptions) ModelRouteOptions {
	if opts.Namespace == "" {
		opts.Namespace = "oscar-svc"
	}
	if opts.GatewayName == "" {
		opts.GatewayName = "envoy-ai-gateway"
	}
	if opts.GatewayNamespace == "" {
		opts.GatewayNamespace = opts.Namespace
	}
	if opts.TargetBackendHost == "" && opts.ModelName != "" {
		opts.TargetBackendHost = fmt.Sprintf("%s-kserve-workload-svc.%s.svc.cluster.local", opts.ModelName, opts.Namespace)
	}
	if opts.TargetBackendPort <= 0 {
		opts.TargetBackendPort = 8000
	}
	if opts.EPPServiceName == "" {
		opts.EPPServiceName = "oscar-inferencemesh-epp"
	}
	if opts.EPPGRPCPort <= 0 {
		opts.EPPGRPCPort = 9002
	}
	return opts
}

// DeployEPP deploys the Endpoint Picker Deployment, Service, RBAC, optional Federation Secret,
// and conditional PodDisruptionBudget using embedded or overridden manifests.
// It always applies rendered manifests so Kubernetes reconciles any config, port, image, or
// Secret checksum drift without requiring --force; Force triggers an explicit rollout restart.
func (d *DefaultKubeDeployer) DeployEPP(ctx context.Context, opts EPPDeployOptions) error {
	if strings.TrimSpace(opts.EPPImage) == "" {
		return fmt.Errorf("epp image is required")
	}

	ns := opts.Namespace
	if ns == "" {
		ns = "oscar-svc"
	}

	for _, field := range []struct {
		name string
		val  string
	}{
		{"namespace", ns},
		{"model name", opts.ModelName},
		{"epp image", opts.EPPImage},
		{"oscar endpoint", opts.OscarEndpoint},
		{"oscar cluster id", opts.OscarClusterID},
	} {
		if err := rejectControlChars(field.name, field.val); err != nil {
			return err
		}
	}

	httpPort := opts.HTTPPort
	if httpPort <= 0 {
		httpPort = 9091
	}
	grpcPort := opts.GRPCPort
	if grpcPort <= 0 {
		grpcPort = 9002
	}
	replicas := opts.Replicas
	if replicas == 0 {
		replicas = 1
	}
	if replicas < 1 {
		return fmt.Errorf("epp replicas must be >= 1, got %d", replicas)
	}
	leaderElection := strings.TrimSpace(opts.LeaderElection)
	if leaderElection == "" {
		leaderElection = "true"
	}

	// Load manifest (disk override prioritizing, falling back to embedded FS)
	rawYAML, err := manifests.GetEPPDeploymentManifest(opts.DiskManifestPath)
	if err != nil {
		return fmt.Errorf("failed to load EPP deployment manifest: %w", err)
	}

	routingMode := opts.RoutingMode
	if routingMode == "" {
		routingMode = "composite_score"
	}
	weightKV := opts.WeightKV
	if weightKV == "" {
		weightKV = "1"
	}
	weightWaiting := opts.WeightWaiting
	if weightWaiting == "" {
		weightWaiting = "0.5"
	}
	weightRunning := opts.WeightRunning
	if weightRunning == "" {
		weightRunning = "0.1"
	}
	metricsTimeoutSec := opts.MetricsTimeoutSec
	if metricsTimeoutSec == "" {
		metricsTimeoutSec = "1.5"
	}
	metricsMaxAgeSec := opts.MetricsMaxAgeSec
	if metricsMaxAgeSec == "" {
		metricsMaxAgeSec = "10"
	}
	autoscalerMode := opts.AutoscalerMode
	if autoscalerMode == "" {
		autoscalerMode = "active"
	}
	kvCacheThreshold := opts.KVCacheThreshold
	if kvCacheThreshold == "" {
		kvCacheThreshold = "0.8"
	}
	kvCacheDownThreshold := opts.KVCacheDownThreshold
	if kvCacheDownThreshold == "" {
		kvCacheDownThreshold = "0.3"
	}
	queueThreshold := opts.QueueThreshold
	if queueThreshold == "" {
		queueThreshold = "5"
	}
	queueDownThreshold := opts.QueueDownThreshold
	if queueDownThreshold == "" {
		queueDownThreshold = "0"
	}
	scaleUpCooldownSec := opts.ScaleUpCooldownSec
	if scaleUpCooldownSec == "" {
		scaleUpCooldownSec = "30"
	}
	scaleDownCooldownSec := opts.ScaleDownCooldownSec
	if scaleDownCooldownSec == "" {
		scaleDownCooldownSec = "120"
	}
	reconcileIntervalSec := opts.ReconcileIntervalSec
	if reconcileIntervalSec == "" {
		reconcileIntervalSec = "10"
	}

	oscarEndpoint := config.NormalizeInClusterOscarEndpoint(opts.OscarEndpoint)

	authSecretData := make(map[string][]byte)
	if opts.OscarAuthUser != "" {
		authSecretData["auth_user"] = []byte(opts.OscarAuthUser)
	}
	if opts.OscarAuthPassword != "" {
		authSecretData["auth_password"] = []byte(opts.OscarAuthPassword)
	}
	if opts.OscarAuthToken != "" {
		authSecretData["auth_token"] = []byte(opts.OscarAuthToken)
	}
	authChecksum := computeSecretDataSHA256(authSecretData)
	if len(authSecretData) > 0 {
		if err := d.applyOscarAuthSecret(ctx, ns, opts.OscarAuthUser, opts.OscarAuthPassword, opts.OscarAuthToken); err != nil {
			return err
		}
	} else {
		if out, err := d.CommandRunner(ctx, nil, "kubectl", "delete", "secret", oscarAuthSecretName,
			"-n", ns, "--ignore-not-found=true"); err != nil {
			return fmt.Errorf("failed to delete stale OSCAR auth secret %s: %w (%s)", oscarAuthSecretName, err, string(out))
		}
	}

	federationChecksum := "none"
	federatedClustersFile := ""
	if len(opts.FederatedClusters) > 0 {
		fedData, err := BuildFederationSecretData(opts.FederatedClusters)
		if err != nil {
			return err
		}
		federationChecksum = computeSecretDataSHA256(fedData)
		federatedClustersFile = federationMountPath + "/" + federationConfigFilename
		if err := d.applyFederationSecret(ctx, ns, fedData); err != nil {
			return err
		}
	} else {
		if out, err := d.CommandRunner(ctx, nil, "kubectl", "delete", "secret", federationSecretName,
			"-n", ns, "--ignore-not-found=true"); err != nil {
			return fmt.Errorf("failed to delete stale federation secret %s: %w (%s)", federationSecretName, err, string(out))
		}
	}

	vars := map[string]string{
		"NAMESPACE":                        ns,
		"MODEL_NAME":                       opts.ModelName,
		"EPP_IMAGE":                        opts.EPPImage,
		"EPP_HTTP_PORT":                    strconv.Itoa(httpPort),
		"EPP_GRPC_PORT":                    strconv.Itoa(grpcPort),
		"EPP_REPLICAS":                     strconv.Itoa(replicas),
		"EPP_LEADER_ELECTION":              leaderElection,
		"EPP_FEDERATED_CLUSTERS_FILE":      federatedClustersFile,
		"EPP_AUTH_SECRET_SHA256":           authChecksum,
		"EPP_FEDERATION_SECRET_SHA256":     federationChecksum,
		"OSCAR_ENDPOINT":                   oscarEndpoint,
		"OSCAR_CLUSTER_ID":                 opts.OscarClusterID,
		"OSCAR_VERIFY_SSL":                 opts.OscarVerifySSL,
		"EPP_ROUTING_MODE":                 routingMode,
		"EPP_WEIGHT_KV":                    weightKV,
		"EPP_WEIGHT_WAITING":               weightWaiting,
		"EPP_WEIGHT_RUNNING":               weightRunning,
		"EPP_METRICS_TIMEOUT_SEC":          metricsTimeoutSec,
		"EPP_METRICS_MAX_AGE_SEC":          metricsMaxAgeSec,
		"EPP_AUTOSCALER_MODE":              autoscalerMode,
		"EPP_KV_CACHE_THRESHOLD":           kvCacheThreshold,
		"EPP_KV_CACHE_DOWNSCALE_THRESHOLD": kvCacheDownThreshold,
		"EPP_QUEUE_THRESHOLD":              queueThreshold,
		"EPP_QUEUE_DOWNSCALE_THRESHOLD":    queueDownThreshold,
		"EPP_SCALE_UP_COOLDOWN_SEC":        scaleUpCooldownSec,
		"EPP_SCALE_DOWN_COOLDOWN_SEC":      scaleDownCooldownSec,
		"EPP_RECONCILE_INTERVAL_SEC":       reconcileIntervalSec,
		"EPP_WORKER_WAIT_TIMEOUT_SEC":      opts.WorkerWaitTimeout,
	}
	rendered := manifests.RenderManifest(rawYAML, vars)

	// Apply rendered YAML via kubectl apply -f -
	out, err := d.CommandRunner(ctx, []byte(rendered), "kubectl", "apply", "-f", "-")
	if err != nil {
		return fmt.Errorf("failed to apply EPP deployment manifest: %w (%s)", err, string(out))
	}

	if err := d.reconcileEPPPDB(ctx, ns, replicas); err != nil {
		return err
	}

	if opts.Force {
		out, err = d.CommandRunner(ctx, nil, "kubectl", "-n", ns, "rollout", "restart", "deployment/oscar-inferencemesh-epp")
		if err != nil {
			return fmt.Errorf("failed to restart EPP deployment: %w (%s)", err, string(out))
		}
	}

	// Wait for EPP deployment rollout
	out, err = d.CommandRunner(ctx, nil, "kubectl", "-n", ns, "rollout", "status",
		"deployment/oscar-inferencemesh-epp", "--timeout=120s")
	if err != nil {
		return fmt.Errorf("timeout waiting for EPP rollout: %w (%s)", err, string(out))
	}

	return nil
}

// BuildAndLoadEPPImage builds the EPP Docker image and loads it into Kind only when the
// active kubectl current-context targets a Kind cluster (kind-<name>). Returns the loaded
// Kind cluster name, or "" when targeting a non-Kind cluster.
func (d *DefaultKubeDeployer) BuildAndLoadEPPImage(ctx context.Context, image, repoRoot string) (string, error) {
	if _, err := d.lookPath("docker"); err != nil {
		return "", fmt.Errorf("docker binary not found in PATH; install Docker or pass --no-build --epp-image <image>")
	}
	dockerfile := filepath.Join(repoRoot, "deploy", "Dockerfile.epp")
	out, err := d.CommandRunner(ctx, nil, "docker", "build", "-t", image, "-f", dockerfile, repoRoot)
	if err != nil {
		return "", fmt.Errorf("failed to build EPP image %s: %w (%s)", image, err, string(out))
	}

	kindCluster := d.detectCurrentKindCluster(ctx)
	if kindCluster == "" {
		return "", nil
	}
	if out, err := d.CommandRunner(ctx, nil, "kind", "load", "docker-image", image, "--name", kindCluster); err != nil {
		return "", fmt.Errorf("failed to load EPP image %s into Kind cluster %q: %w (%s)", image, kindCluster, err, string(out))
	}
	return kindCluster, nil
}

// detectCurrentKindCluster returns the Kind cluster name if the active kubectl context
// starts with "kind-" and exists in `kind get clusters`, or "" otherwise.
func (d *DefaultKubeDeployer) detectCurrentKindCluster(ctx context.Context) string {
	ctxOut, err := d.CommandRunner(ctx, nil, "kubectl", "config", "current-context")
	if err != nil {
		return ""
	}
	currentCtx := strings.TrimSpace(string(ctxOut))
	if !strings.HasPrefix(currentCtx, "kind-") {
		return ""
	}
	clusterName := strings.TrimPrefix(currentCtx, "kind-")
	if clusterName == "" {
		return ""
	}
	if _, err := d.lookPath("kind"); err != nil {
		return ""
	}
	clustersOut, err := d.CommandRunner(ctx, nil, "kind", "get", "clusters")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(clustersOut), "\n") {
		if strings.TrimSpace(line) == clusterName {
			return clusterName
		}
	}
	return ""
}

// BuildFederationSecretData bundles remote cluster CA/token files into Kubernetes Secret
// entries and rewrites paths in federated-clusters.yaml to the in-container mount path.
func BuildFederationSecretData(clusters []config.FederatedClusterConfig) (map[string][]byte, error) {
	data := make(map[string][]byte)
	rewritten := make([]config.FederatedClusterConfig, 0, len(clusters))

	for _, c := range clusters {
		entry := c
		if !c.Local {
			if strings.TrimSpace(c.KubeAPIServer) == "" {
				return nil, fmt.Errorf(
					"federated cluster %q uses kubeconfig/context only, which is unsupported inside the EPP pod (no kubectl bundled); configure kube_api_server, kube_ca_file, and kube_token or kube_token_file",
					c.ClusterID,
				)
			}
			safeID := sanitizeSecretKeyPart(c.ClusterID)
			if safeID == "" {
				return nil, fmt.Errorf("federated cluster %q has invalid cluster_id for Secret key naming", c.ClusterID)
			}

			caFile := strings.TrimSpace(c.KubeCAFile)
			if caFile == "" {
				return nil, fmt.Errorf("federated cluster %q: kube_ca_file is required for in-cluster federation", c.ClusterID)
			}
			caKey := fmt.Sprintf("ca-%s.crt", safeID)
			if _, exists := data[caKey]; exists {
				return nil, fmt.Errorf("federated cluster %q collides with another cluster on Secret key %q after sanitization", c.ClusterID, caKey)
			}
			caBytes, err := os.ReadFile(caFile)
			if err != nil {
				return nil, fmt.Errorf("federated cluster %q: failed to read kube_ca_file %q: %w", c.ClusterID, caFile, err)
			}
			data[caKey] = caBytes
			entry.KubeCAFile = federationMountPath + "/" + caKey

			var tokenBytes []byte
			if tokFile := strings.TrimSpace(c.KubeTokenFile); tokFile != "" {
				tokenBytes, err = os.ReadFile(tokFile)
				if err != nil {
					return nil, fmt.Errorf("federated cluster %q: failed to read kube_token_file %q: %w", c.ClusterID, tokFile, err)
				}
			} else if tok := strings.TrimSpace(c.KubeToken); tok != "" {
				tokenBytes = []byte(tok)
			} else {
				return nil, fmt.Errorf("federated cluster %q: missing kube_token or kube_token_file", c.ClusterID)
			}
			tokenKey := fmt.Sprintf("token-%s", safeID)
			if _, exists := data[tokenKey]; exists {
				return nil, fmt.Errorf("federated cluster %q collides with another cluster on Secret key %q after sanitization", c.ClusterID, tokenKey)
			}
			data[tokenKey] = tokenBytes
			entry.KubeTokenFile = federationMountPath + "/" + tokenKey
			entry.KubeToken = ""
			entry.KubeconfigPath = ""
			entry.KubeContext = ""
		}
		rewritten = append(rewritten, entry)
	}

	encoded, err := yaml.Marshal(rewritten)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal federated cluster config: %w", err)
	}
	data[federationConfigFilename] = encoded
	return data, nil
}

// sanitizeSecretKeyPart normalizes a cluster ID into a Kubernetes Secret-key-safe token.
func sanitizeSecretKeyPart(id string) string {
	return strings.Trim(safeSecretKeySanitizer.ReplaceAllString(strings.TrimSpace(id), "-"), ".-")
}

// computeSecretDataSHA256 computes a deterministic SHA-256 hex digest over Secret keys
// and values (using NUL delimiters), returning "none" for empty maps.
func computeSecretDataSHA256(data map[string][]byte) string {
	if len(data) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		_, _ = h.Write([]byte(k))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(data[k])
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// applyFederationSecret encodes data as base64 and applies the federation Opaque Secret via kubectl.
func (d *DefaultKubeDeployer) applyFederationSecret(ctx context.Context, ns string, data map[string][]byte) error {
	b64Data := make(map[string]string, len(data))
	for k, v := range data {
		b64Data[k] = base64.StdEncoding.EncodeToString(v)
	}
	secretObj := map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"type":       "Opaque",
		"metadata": map[string]any{
			"name":      federationSecretName,
			"namespace": ns,
			"labels": map[string]string{
				"app.kubernetes.io/name":    "oscar-inferencemesh-epp",
				"app.kubernetes.io/part-of": "oscar-inferencemesh",
			},
		},
		"data": b64Data,
	}
	secretYAML, err := yaml.Marshal(secretObj)
	if err != nil {
		return fmt.Errorf("failed to serialize federation secret: %w", err)
	}
	if out, err := d.CommandRunner(ctx, secretYAML, "kubectl", "apply", "-f", "-"); err != nil {
		return fmt.Errorf("failed to apply federation secret: %w (%s)", err, string(out))
	}
	return nil
}

// reconcileEPPPDB creates/updates a minAvailable=1 PodDisruptionBudget when replicas >= 2
// and removes it for single-replica deployments so drains are never blocked.
func (d *DefaultKubeDeployer) reconcileEPPPDB(ctx context.Context, ns string, replicas int) error {
	if replicas < 2 {
		out, err := d.CommandRunner(ctx, nil, "kubectl", "delete", "poddisruptionbudget", eppPDBName,
			"-n", ns, "--ignore-not-found=true")
		if err != nil {
			return fmt.Errorf("failed to delete single-replica PDB: %w (%s)", err, string(out))
		}
		return nil
	}
	pdbYAML := fmt.Sprintf(`apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: %s
  namespace: %s
  labels:
    app.kubernetes.io/name: oscar-inferencemesh-epp
    app.kubernetes.io/part-of: oscar-inferencemesh
spec:
  minAvailable: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: oscar-inferencemesh-epp
`, eppPDBName, ns)
	if out, err := d.CommandRunner(ctx, []byte(pdbYAML), "kubectl", "apply", "-f", "-"); err != nil {
		return fmt.Errorf("failed to apply EPP PodDisruptionBudget: %w (%s)", err, string(out))
	}
	return nil
}

// DeployExtensionPolicy configures the EnvoyExtensionPolicy ext_proc filter using embedded or overridden manifests.
func (d *DefaultKubeDeployer) DeployExtensionPolicy(ctx context.Context, opts ExtensionPolicyOptions) error {
	ns := opts.Namespace
	if ns == "" {
		ns = "oscar-svc"
	}
	policyName := opts.ExtensionPolicyName
	if policyName == "" {
		policyName = "envoy-ai-gateway-epp-ext-proc"
	}
	gatewayName := opts.GatewayName
	if gatewayName == "" {
		gatewayName = "envoy-ai-gateway"
	}
	serviceName := opts.EPPServiceName
	if serviceName == "" {
		serviceName = "oscar-inferencemesh-epp"
	}
	grpcPort := opts.EPPGRPCPort
	if grpcPort <= 0 {
		grpcPort = 9002
	}

	// Idempotency check: is EnvoyExtensionPolicy already Accepted?
	if !opts.Force {
		out, err := d.CommandRunner(ctx, nil, "kubectl", "get", "envoyextensionpolicy", policyName,
			"-n", ns, "-o", "jsonpath={.status.conditions[?(@.type==\"Accepted\")].status}")
		if err == nil && strings.TrimSpace(string(out)) == "True" {
			return nil
		}
	}

	// Load manifest
	rawYAML, err := manifests.GetEnvoyExtensionPolicyManifest(opts.DiskManifestPath)
	if err != nil {
		return fmt.Errorf("failed to load EnvoyExtensionPolicy manifest: %w", err)
	}

	vars := map[string]string{
		"NAMESPACE":             ns,
		"GATEWAY_NAME":          gatewayName,
		"EPP_SERVICE_NAME":      serviceName,
		"EPP_GRPC_PORT":         strconv.Itoa(grpcPort),
		"EXTENSION_POLICY_NAME": policyName,
	}
	rendered := manifests.RenderManifest(rawYAML, vars)

	out, err := d.CommandRunner(ctx, []byte(rendered), "kubectl", "apply", "-f", "-")
	if err != nil {
		return fmt.Errorf("failed to apply EnvoyExtensionPolicy manifest: %w (%s)", err, string(out))
	}

	return nil
}

// RemoveExtensionPolicy deletes the EnvoyExtensionPolicy resource from Kubernetes.
func (d *DefaultKubeDeployer) RemoveExtensionPolicy(ctx context.Context, opts ExtensionPolicyOptions) error {
	ns := opts.Namespace
	if ns == "" {
		ns = "oscar-svc"
	}
	policyName := opts.ExtensionPolicyName
	if policyName == "" {
		policyName = "envoy-ai-gateway-epp-ext-proc"
	}

	out, err := d.CommandRunner(ctx, nil, "kubectl", "delete", "envoyextensionpolicy", policyName,
		"-n", ns, "--ignore-not-found=true")
	if err != nil {
		return fmt.Errorf("failed to delete EnvoyExtensionPolicy: %w (%s)", err, string(out))
	}
	return nil
}

// RemoveEPP deletes the EPP Deployment, Service, and RBAC resources from Kubernetes.
func (d *DefaultKubeDeployer) RemoveEPP(ctx context.Context, opts EPPDeployOptions) error {
	ns := opts.Namespace
	if ns == "" {
		ns = "oscar-svc"
	}

	resources := []struct {
		kind string
		name string
	}{
		{"deployment", "oscar-inferencemesh-epp"},
		{"service", "oscar-inferencemesh-epp"},
		{"poddisruptionbudget", eppPDBName},
		{"secret", oscarAuthSecretName},
		{"secret", federationSecretName},
		{"lease", eppLeaderLeaseName},
		{"rolebinding", "oscar-inferencemesh-epp-rolebinding"},
		{"role", "oscar-inferencemesh-epp-role"},
		{"serviceaccount", "oscar-inferencemesh-epp"},
	}

	for _, res := range resources {
		out, err := d.CommandRunner(ctx, nil, "kubectl", "delete", res.kind, res.name,
			"-n", ns, "--ignore-not-found=true")
		if err != nil {
			return fmt.Errorf("failed to delete %s %s: %w (%s)", res.kind, res.name, err, string(out))
		}
	}
	return nil
}

// RemoveGateway uninstalls Envoy Gateway and Envoy AI Gateway Helm releases and removes their namespaces.
func (d *DefaultKubeDeployer) RemoveGateway(ctx context.Context) error {
	var errs []error
	if _, err := d.lookPath("helm"); err == nil {
		releases := []struct {
			name      string
			namespace string
		}{
			{"aieg", "envoy-ai-gateway-system"},
			{"aieg-crd", "envoy-ai-gateway-system"},
			{"eg", "envoy-gateway-system"},
		}
		for _, rel := range releases {
			statusOut, statusErr := d.CommandRunner(ctx, nil, "helm", "status", rel.name, "-n", rel.namespace)
			if statusErr == nil && !strings.Contains(strings.ToLower(string(statusOut)), "not found") {
				if out, err := d.CommandRunner(ctx, nil, "helm", "uninstall", rel.name, "-n", rel.namespace, "--wait"); err != nil {
					errs = append(errs, fmt.Errorf("failed to uninstall helm release %s/%s: %w (%s)", rel.namespace, rel.name, err, string(out)))
				}
			}
		}
	}

	for _, crd := range requiredAIGatewayCRDs {
		if _, err := d.CommandRunner(ctx, nil, "kubectl", "get", "crd", crd); err == nil {
			if out, err := d.CommandRunner(ctx, nil, "kubectl", "wait", "--for=delete", "crd/"+crd, "--timeout=60s"); err != nil {
				errs = append(errs, fmt.Errorf("failed waiting for CRD %s deletion: %w (%s)", crd, err, string(out)))
			}
		}
	}

	if out, err := d.CommandRunner(ctx, nil, "kubectl", "delete", "clusterrolebinding", envoyGatewayInferencePoolRBACName, "--ignore-not-found=true"); err != nil {
		errs = append(errs, fmt.Errorf("failed to delete ClusterRoleBinding %s: %w (%s)", envoyGatewayInferencePoolRBACName, err, string(out)))
	}
	if out, err := d.CommandRunner(ctx, nil, "kubectl", "delete", "clusterrole", envoyGatewayInferencePoolRBACName, "--ignore-not-found=true"); err != nil {
		errs = append(errs, fmt.Errorf("failed to delete ClusterRole %s: %w (%s)", envoyGatewayInferencePoolRBACName, err, string(out)))
	}

	if out, err := d.CommandRunner(ctx, nil, "kubectl", "delete", "namespace", "envoy-ai-gateway-system", "--ignore-not-found=true"); err != nil {
		errs = append(errs, fmt.Errorf("failed to delete namespace envoy-ai-gateway-system: %w (%s)", err, string(out)))
	}
	if out, err := d.CommandRunner(ctx, nil, "kubectl", "delete", "namespace", "envoy-gateway-system", "--ignore-not-found=true"); err != nil {
		errs = append(errs, fmt.Errorf("failed to delete namespace envoy-gateway-system: %w (%s)", err, string(out)))
	}

	return errors.Join(errs...)
}

// applyOscarAuthSecret base64-encodes OSCAR credentials and applies oscarAuthSecretName via kubectl.
func (d *DefaultKubeDeployer) applyOscarAuthSecret(ctx context.Context, ns, user, password, token string) error {
	data := map[string]string{
		"auth_user":     base64.StdEncoding.EncodeToString([]byte(user)),
		"auth_password": base64.StdEncoding.EncodeToString([]byte(password)),
		"auth_token":    base64.StdEncoding.EncodeToString([]byte(token)),
	}
	secretObj := map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"type":       "Opaque",
		"metadata": map[string]any{
			"name":      oscarAuthSecretName,
			"namespace": ns,
			"labels": map[string]string{
				"app.kubernetes.io/name":    "oscar-inferencemesh-epp",
				"app.kubernetes.io/part-of": "oscar-inferencemesh",
			},
		},
		"data": data,
	}
	secretYAML, err := yaml.Marshal(secretObj)
	if err != nil {
		return fmt.Errorf("failed to serialize OSCAR auth secret: %w", err)
	}
	if out, err := d.CommandRunner(ctx, secretYAML, "kubectl", "apply", "-f", "-"); err != nil {
		return fmt.Errorf("failed to apply OSCAR auth secret: %w (%s)", err, string(out))
	}
	return nil
}

// isDeploymentAvailable reports whether deployment in ns currently satisfies condition=Available.
func (d *DefaultKubeDeployer) isDeploymentAvailable(ctx context.Context, ns, deployment string) bool {
	out, err := d.CommandRunner(ctx, nil, "kubectl", "-n", ns, "wait",
		"--for=condition=Available", fmt.Sprintf("deployment/%s", deployment), "--timeout=2s")
	return err == nil && !strings.Contains(strings.ToLower(string(out)), "error")
}

// isBackendAPIEnabled checks whether Envoy Gateway's ConfigMap enables extensionApis.enableBackend.
func (d *DefaultKubeDeployer) isBackendAPIEnabled(ctx context.Context) bool {
	out, err := d.CommandRunner(ctx, nil, "kubectl", "-n", "envoy-gateway-system", "get", "configmap",
		"envoy-gateway-config", "-o", "jsonpath={.data.envoy-gateway\\.yaml}")
	return err == nil && strings.Contains(string(out), "enableBackend: true")
}

// isInferencePoolExtensionEnabled checks whether Envoy Gateway's ConfigMap registers
// InferencePool with ai-gateway-controller.
func (d *DefaultKubeDeployer) isInferencePoolExtensionEnabled(ctx context.Context) bool {
	out, err := d.CommandRunner(ctx, nil, "kubectl", "-n", "envoy-gateway-system", "get", "configmap",
		"envoy-gateway-config", "-o", "jsonpath={.data.envoy-gateway\\.yaml}")
	cfg := string(out)
	return err == nil && strings.Contains(cfg, "InferencePool") && strings.Contains(cfg, "ai-gateway-controller")
}

// isInferencePoolRBACReady reports whether the envoy-gateway ServiceAccount can list InferencePools.
func (d *DefaultKubeDeployer) isInferencePoolRBACReady(ctx context.Context) bool {
	out, err := d.CommandRunner(ctx, nil, "kubectl", "auth", "can-i",
		"list", "inferencepools.inference.networking.k8s.io",
		"--as=system:serviceaccount:envoy-gateway-system:envoy-gateway")
	return err == nil && strings.EqualFold(strings.TrimSpace(string(out)), "yes")
}

// applyEnvoyGatewayInferencePoolRBAC applies the ClusterRole and ClusterRoleBinding
// allowing Envoy Gateway to watch InferencePool resources.
func (d *DefaultKubeDeployer) applyEnvoyGatewayInferencePoolRBAC(ctx context.Context) error {
	out, err := d.CommandRunner(ctx, []byte(envoyGatewayInferencePoolRBAC), "kubectl", "apply", "-f", "-")
	if err != nil {
		return fmt.Errorf("failed to apply Envoy Gateway InferencePool RBAC: %w (%s)", err, string(out))
	}
	return nil
}

// areAIGatewayCRDsEstablished checks whether all required Envoy AI Gateway CRDs are Established.
func (d *DefaultKubeDeployer) areAIGatewayCRDsEstablished(ctx context.Context) bool {
	return d.waitForAIGatewayCRDsEstablished(ctx, "1s") == nil
}

// waitForAIGatewayCRDsEstablished waits up to timeout for all required AI Gateway CRDs
// to reach condition=Established.
func (d *DefaultKubeDeployer) waitForAIGatewayCRDsEstablished(ctx context.Context, timeout string) error {
	args := []string{"wait", "--for=condition=Established"}
	for _, crd := range requiredAIGatewayCRDs {
		args = append(args, "crd/"+crd)
	}
	args = append(args, "--timeout="+timeout)
	out, err := d.CommandRunner(ctx, nil, "kubectl", args...)
	if err != nil {
		return fmt.Errorf("Envoy AI Gateway CRDs are not Established: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// waitForTerminatingCRDs waits for any CRD with a deletionTimestamp to finish deleting
// before Helm attempts server-side apply.
func (d *DefaultKubeDeployer) waitForTerminatingCRDs(ctx context.Context, crds []string) {
	for _, crd := range crds {
		out, err := d.CommandRunner(ctx, nil, "kubectl", "get", "crd", crd, "-o", "jsonpath={.metadata.deletionTimestamp}")
		if err == nil && strings.TrimSpace(string(out)) != "" {
			_, _ = d.CommandRunner(ctx, nil, "kubectl", "wait", "--for=delete", "crd/"+crd, "--timeout=60s")
		}
	}
}

// isMissingAIGatewayCRDError reports whether kubectl output indicates missing
// aigatewayroutes or aiservicebackends CRDs.
func isMissingAIGatewayCRDError(out string) bool {
	lower := strings.ToLower(out)
	return strings.Contains(lower, "could not find the requested resource") &&
		(strings.Contains(lower, "aigatewayroutes") || strings.Contains(lower, "aiservicebackends"))
}
