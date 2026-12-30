package k8s

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"gopkg.in/yaml.v3"
)

func TestDeployGateway_IdempotentSkip(t *testing.T) {
	executedCommands := []string{}
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			executedCommands = append(executedCommands, cmdStr)

			if strings.Contains(cmdStr, "wait --for=condition=Available") {
				return []byte("deployment.apps/envoy-gateway condition met"), nil
			}
			if strings.Contains(cmdStr, "get configmap envoy-gateway-config") {
				return []byte("enableBackend: true\nInferencePool\nai-gateway-controller"), nil
			}
			if strings.Contains(cmdStr, "auth can-i list inferencepools.inference.networking.k8s.io") {
				return []byte("yes\n"), nil
			}
			return []byte("ok"), nil
		},
		EnvoyGatewayVersion: "1.9.3",
		AIGatewayVersion:    "1.2.0",
	}

	err := deployer.DeployGateway(context.Background(), false)
	if err != nil {
		t.Fatalf("expected nil error on idempotent skip, got: %v", err)
	}

	for _, cmd := range executedCommands {
		if strings.HasPrefix(cmd, "helm") || strings.Contains(cmd, "kubectl apply") {
			t.Fatalf("expected helm and kubectl apply not to be called on idempotent skip, but was called: %s", cmd)
		}
	}
}

func TestDeployEPP_AlwaysAppliesAndReconcilesDrift(t *testing.T) {
	var appliedStdin []byte
	var restarted bool
	var rolledOut bool
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			if strings.Contains(cmdStr, "apply -f -") {
				appliedStdin = stdin
			}
			if strings.Contains(cmdStr, "rollout restart") {
				restarted = true
			}
			if strings.Contains(cmdStr, "rollout status") {
				rolledOut = true
			}
			return []byte("ok"), nil
		},
	}

	err := deployer.DeployEPP(context.Background(), EPPDeployOptions{
		Namespace: "oscar-svc",
		ModelName: "qwen2-5-05b-instruct",
		EPPImage:  "epp:v1",
		Force:     false,
	})
	if err != nil {
		t.Fatalf("expected nil error on convergent apply, got: %v", err)
	}
	if len(appliedStdin) == 0 {
		t.Fatal("expected manifest to always be applied so drift is reconciled without --force")
	}
	if restarted {
		t.Fatal("expected rollout restart not to run when Force=false")
	}
	if !rolledOut {
		t.Fatal("expected rollout status check to run")
	}
}

func TestDeployEPP_ForceTriggersRolloutRestart(t *testing.T) {
	var applied bool
	var restarted bool
	var rolledOut bool
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(cmd, "apply -f -"):
				applied = true
			case strings.Contains(cmd, "rollout restart deployment/oscar-inferencemesh-epp"):
				restarted = true
			case strings.Contains(cmd, "rollout status"):
				rolledOut = true
			}
			return []byte("ok"), nil
		},
	}

	err := deployer.DeployEPP(context.Background(), EPPDeployOptions{
		Namespace: "oscar-svc", EPPImage: "epp:v1", WorkerWaitTimeout: "45", Force: true,
	})
	if err != nil {
		t.Fatalf("expected successful rollout, got: %v", err)
	}
	if !applied || !restarted || !rolledOut {
		t.Fatalf("expected apply, rollout restart, and rollout status; applied=%v restarted=%v rolledOut=%v", applied, restarted, rolledOut)
	}
}

func TestDeployEPP_ApplyEmbeddedManifest(t *testing.T) {
	var appliedStdin []byte
	rolloutChecked := false

	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			if strings.Contains(cmdStr, "wait --for=condition=Available") {
				return nil, context.DeadlineExceeded // simulate not ready
			}
			if strings.Contains(cmdStr, "apply -f -") {
				appliedStdin = stdin
				return []byte("deployment.apps/oscar-inferencemesh-epp created"), nil
			}
			if strings.Contains(cmdStr, "rollout status") {
				rolloutChecked = true
				return []byte("deployment successfully rolled out"), nil
			}
			return []byte("ok"), nil
		},
	}

	opts := EPPDeployOptions{
		Namespace:        "test-namespace",
		ModelName:        "test-model",
		EPPImage:         "custom-epp:v1",
		HTTPPort:         9191,
		GRPCPort:         9102,
		OscarEndpoint:    "https://test.direct",
		OscarClusterID:   "test-cluster",
		OscarVerifySSL:   "false",
		Force:            false,
		DiskManifestPath: "",
	}

	err := deployer.DeployEPP(context.Background(), opts)
	if err != nil {
		t.Fatalf("expected successful deploy, got error: %v", err)
	}

	if len(appliedStdin) == 0 {
		t.Fatal("expected manifest content to be piped to stdin, got empty")
	}

	manifestStr := string(appliedStdin)
	if !strings.Contains(manifestStr, "namespace: test-namespace") {
		t.Fatalf("expected rendered namespace 'test-namespace', got:\n%s", manifestStr[:200])
	}
	if !strings.Contains(manifestStr, "image: custom-epp:v1") {
		t.Fatalf("expected rendered image 'custom-epp:v1', got:\n%s", manifestStr[:200])
	}
	for _, want := range []string{
		`name: EPP_ROUTING_MODE`,
		`value: "composite_score"`,
		`value: "0.8"`,
		`value: "5"`,
		`value: "1"`,
		`replicas: 1`,
		`port: 9102`,
		`port: 9191`,
		`value: "9191"`,
		`value: "9102"`,
		`runAsNonRoot: true`,
		`readOnlyRootFilesystem: true`,
		`path: /livez`,
		`path: /readyz`,
		`oscar-inferencemesh.io/auth-secret-sha256: "none"`,
		`oscar-inferencemesh.io/federation-secret-sha256: "none"`,
		`resources: ["leases"]`,
		`apiGroups: ["aigateway.envoyproxy.io"]`,
		`resources: ["aigatewayroutes"]`,
		`apiGroups: ["inference.networking.k8s.io"]`,
		`resources: ["inferencepools"]`,
		`apiGroups: ["serving.kserve.io"]`,
		`resources: ["llminferenceservices"]`,
		`verbs: ["get", "patch"]`,
		`name: POD_NAME`,
		`defaultMode: 0440`,
	} {
		if !strings.Contains(manifestStr, want) {
			t.Fatalf("expected snippet %q in rendered EPP manifest:\n%s", want, manifestStr)
		}
	}
	if strings.Contains(manifestStr, "EPP_MODEL_NAME") {
		t.Fatalf("did not expect static EPP_MODEL_NAME in rendered EPP manifest:\n%s", manifestStr)
	}
	if idx := strings.Index(manifestStr, `resources: ["llminferenceservices"]`); idx >= 0 {
		snippet := manifestStr[idx:]
		if end := strings.Index(snippet, "\n  - "); end >= 0 {
			snippet = snippet[:end]
		}
		if strings.Contains(snippet, "delete") || strings.Contains(snippet, "create") {
			t.Fatalf("llminferenceservices RBAC rule must not grant create/delete:\n%s", snippet)
		}
	}
	if !rolloutChecked {
		t.Fatal("expected rollout status check to be performed")
	}
}

func TestDeployEPP_PropagatesExplicitRuntimeEnvVars(t *testing.T) {
	var appliedStdin []byte
	var appliedManifests []string
	var cmdLines []string
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			cmdLines = append(cmdLines, cmdStr)
			if strings.Contains(cmdStr, "wait --for=condition=Available") {
				return nil, context.DeadlineExceeded
			}
			if strings.Contains(cmdStr, "apply -f -") {
				appliedManifests = append(appliedManifests, string(stdin))
				appliedStdin = stdin
			}
			return []byte("ok"), nil
		},
	}

	err := deployer.DeployEPP(context.Background(), EPPDeployOptions{
		Namespace:         "oscar-svc",
		ModelName:         "qwen2-5-05b-instruct",
		EPPImage:          "epp:v2",
		OscarEndpoint:     "http://localhost.direct",
		OscarAuthUser:     "oscar",
		OscarAuthPassword: "secret-pass-value",
		RoutingMode:       "least_kv_cache",
		WeightKV:          "2",
		WeightWaiting:     "1.25",
		WeightRunning:     "0",
		MetricsTimeoutSec: "2.5",
		MetricsMaxAgeSec:  "15",
		KVCacheThreshold:  "0.7",
		QueueThreshold:    "3",
		WorkerWaitTimeout: "45",
	})
	if err != nil {
		t.Fatalf("DeployEPP failed: %v", err)
	}
	if len(appliedManifests) != 2 {
		t.Fatalf("expected 2 applied manifests (Secret + EPP), got %d", len(appliedManifests))
	}
	secretStr := appliedManifests[0]
	var parsedSecret struct {
		Metadata struct {
			Name string `yaml:"name"`
		} `yaml:"metadata"`
		Data       map[string]string `yaml:"data"`
		StringData map[string]string `yaml:"stringData"`
	}
	if err := yaml.Unmarshal([]byte(secretStr), &parsedSecret); err != nil {
		t.Fatalf("failed to parse OSCAR auth Secret YAML: %v\n%s", err, secretStr)
	}
	if parsedSecret.Metadata.Name != oscarAuthSecretName {
		t.Fatalf("unexpected OSCAR auth Secret name %q", parsedSecret.Metadata.Name)
	}
	if len(parsedSecret.StringData) != 0 {
		t.Fatalf("expected Secret to use base64 data instead of stringData:\n%s", secretStr)
	}
	if got := parsedSecret.Data["auth_user"]; got != base64.StdEncoding.EncodeToString([]byte("oscar")) {
		t.Fatalf("unexpected data.auth_user: %q", got)
	}
	if got := parsedSecret.Data["auth_password"]; got != base64.StdEncoding.EncodeToString([]byte("secret-pass-value")) {
		t.Fatalf("unexpected data.auth_password: %q", got)
	}
	if got, ok := parsedSecret.Data["auth_token"]; !ok || got != "" {
		t.Fatalf("expected data.auth_token to be explicitly cleared, got ok=%v val=%q", ok, got)
	}
	for _, cmdLine := range cmdLines {
		if strings.Contains(cmdLine, "secret-pass-value") {
			t.Fatalf("credentials leaked into command arguments: %s", cmdLine)
		}
	}
	manifestStr := string(appliedStdin)
	for _, want := range []string{
		`value: "http://oscar.oscar.svc.cluster.local:8080"`,
		`name: oscar-inferencemesh-epp-oscar-auth`,
		`key: auth_password`,
		`value: "least_kv_cache"`,
		`name: EPP_WEIGHT_KV`,
		`value: "2"`,
		`name: EPP_WEIGHT_WAITING`,
		`value: "1.25"`,
		`name: EPP_WEIGHT_RUNNING`,
		`value: "2.5"`,
		`value: "15"`,
		`value: "0.7"`,
		`value: "3"`,
		`value: "45"`,
		`replicas: 1`,
	} {
		if !strings.Contains(manifestStr, want) {
			t.Fatalf("expected explicit env var value %q in rendered EPP manifest:\n%s", want, manifestStr)
		}
	}
	for _, forbidden := range []string{"EPP_MIN_REPLICAS", "EPP_MAX_REPLICAS"} {
		if strings.Contains(manifestStr, forbidden) {
			t.Fatalf("did not expect %q in rendered EPP manifest:\n%s", forbidden, manifestStr)
		}
	}

	if err := deployer.RemoveEPP(context.Background(), EPPDeployOptions{Namespace: "oscar-svc"}); err != nil {
		t.Fatalf("RemoveEPP failed: %v", err)
	}
	sawSecretDelete := false
	for _, cmdLine := range cmdLines {
		if strings.Contains(cmdLine, "delete secret oscar-inferencemesh-epp-oscar-auth") {
			sawSecretDelete = true
		}
	}
	if !sawSecretDelete {
		t.Fatalf("expected RemoveEPP to delete secret oscar-inferencemesh-epp-oscar-auth, got commands: %v", cmdLines)
	}
}

func TestDeployExtensionPolicy_IdempotentSkip(t *testing.T) {
	applied := false
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			if strings.Contains(cmdStr, "jsonpath={.status.conditions") {
				return []byte("True"), nil
			}
			if strings.Contains(cmdStr, "apply -f -") {
				applied = true
			}
			return []byte("ok"), nil
		},
	}

	opts := ExtensionPolicyOptions{
		Namespace:           "oscar-svc",
		ExtensionPolicyName: "test-policy",
		Force:               false,
	}

	err := deployer.DeployExtensionPolicy(context.Background(), opts)
	if err != nil {
		t.Fatalf("expected nil error on idempotent skip, got: %v", err)
	}
	if applied {
		t.Fatal("expected policy not to be reapplied when status is Accepted=True and Force=false")
	}
}

func TestDeployExtensionPolicy_ApplyEmbeddedManifest(t *testing.T) {
	var appliedStdin []byte
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			if strings.Contains(cmdStr, "jsonpath={.status.conditions") {
				return []byte("False"), nil
			}
			if strings.Contains(cmdStr, "apply -f -") {
				appliedStdin = stdin
				return []byte("envoyextensionpolicy created"), nil
			}
			return []byte("ok"), nil
		},
	}

	opts := ExtensionPolicyOptions{
		Namespace:           "custom-ns",
		GatewayName:         "custom-gateway",
		EPPServiceName:      "custom-epp-svc",
		EPPGRPCPort:         9005,
		ExtensionPolicyName: "custom-policy",
		Force:               false,
	}

	err := deployer.DeployExtensionPolicy(context.Background(), opts)
	if err != nil {
		t.Fatalf("expected successful deploy, got error: %v", err)
	}

	manifestStr := string(appliedStdin)
	if !strings.Contains(manifestStr, "name: custom-policy") {
		t.Fatalf("expected rendered policy name, got:\n%s", manifestStr)
	}
	if !strings.Contains(manifestStr, "port: 9005") {
		t.Fatalf("expected rendered port 9005, got:\n%s", manifestStr)
	}
}

func TestRemoveExtensionPolicy(t *testing.T) {
	executed := []string{}
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			executed = append(executed, name+" "+strings.Join(args, " "))
			return []byte("deleted"), nil
		},
	}

	opts := ExtensionPolicyOptions{
		Namespace:           "test-ns",
		ExtensionPolicyName: "test-policy",
	}

	err := deployer.RemoveExtensionPolicy(context.Background(), opts)
	if err != nil {
		t.Fatalf("expected nil error on remove policy, got: %v", err)
	}

	expected := "kubectl delete envoyextensionpolicy test-policy -n test-ns --ignore-not-found=true"
	if len(executed) != 1 || executed[0] != expected {
		t.Fatalf("expected command %q, got: %v", expected, executed)
	}
}

func TestRemoveEPP(t *testing.T) {
	executed := []string{}
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			executed = append(executed, name+" "+strings.Join(args, " "))
			return []byte("deleted"), nil
		},
	}

	opts := EPPDeployOptions{
		Namespace: "test-ns",
	}

	err := deployer.RemoveEPP(context.Background(), opts)
	if err != nil {
		t.Fatalf("expected nil error on remove EPP, got: %v", err)
	}

	if len(executed) != 9 {
		t.Fatalf("expected 9 resource deletions, got: %d (%v)", len(executed), executed)
	}
	if !strings.Contains(executed[0], "delete deployment oscar-inferencemesh-epp -n test-ns") {
		t.Fatalf("expected deployment deletion first, got: %s", executed[0])
	}
	joined := strings.Join(executed, "\n")
	for _, want := range []string{
		"delete poddisruptionbudget oscar-inferencemesh-epp -n test-ns",
		"delete secret oscar-inferencemesh-epp-oscar-auth -n test-ns",
		"delete secret oscar-inferencemesh-epp-federation -n test-ns",
		"delete lease oscar-inferencemesh-epp-leader -n test-ns",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected RemoveEPP to execute %q, got:\n%s", want, joined)
		}
	}
}

func TestRemoveGateway(t *testing.T) {
	executed := []string{}
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			executed = append(executed, cmdStr)
			if strings.HasPrefix(cmdStr, "helm status") {
				return []byte("STATUS: deployed"), nil
			}
			return []byte("uninstalled"), nil
		},
	}

	err := deployer.RemoveGateway(context.Background())
	if err != nil {
		t.Fatalf("expected nil error on remove gateway, got: %v", err)
	}

	hasNamespaceDelete := false
	hasWaitUninstall := false
	hasCRDDeleteWait := false
	for _, cmd := range executed {
		if strings.Contains(cmd, "delete namespace envoy-gateway-system") {
			hasNamespaceDelete = true
		}
		if strings.Contains(cmd, "helm uninstall aieg-crd") && strings.Contains(cmd, "--wait") {
			hasWaitUninstall = true
		}
		if strings.Contains(cmd, "wait --for=delete crd/aigatewayroutes.aigateway.envoyproxy.io") {
			hasCRDDeleteWait = true
		}
	}
	if !hasNamespaceDelete || !hasWaitUninstall || !hasCRDDeleteWait {
		t.Fatalf("expected namespace deletion, --wait uninstall, and CRD delete wait; got=%v", executed)
	}
}

func TestDeployGatewayDataPlane_AppliesAndWaits(t *testing.T) {
	var appliedYAML string
	var waitedDeployment bool
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(cmd, "get gateway "):
				return nil, context.DeadlineExceeded
			case strings.Contains(cmd, "apply -f -"):
				appliedYAML = string(stdin)
			case strings.Contains(cmd, "get deployment -n envoy-gateway-system"):
				return []byte(`{"items":[{"metadata":{"name":"envoy-oscar-svc-envoy-ai-gateway-123","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}}}]}`), nil
			case strings.Contains(cmd, "get svc -n envoy-gateway-system"):
				return []byte(`{"items":[{"metadata":{"name":"envoy-oscar-svc-envoy-ai-gateway-123","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"NodePort","ports":[{"port":8080,"nodePort":31251}]}}]}`), nil
			case strings.Contains(cmd, "wait --for=condition=Available deployment/envoy-oscar-svc-envoy-ai-gateway-123"):
				waitedDeployment = true
			}
			return []byte("ok"), nil
		},
	}

	err := deployer.DeployGatewayDataPlane(context.Background(), GatewayDataPlaneOptions{
		GatewayNamespace: "oscar-svc",
		GatewayPort:      8080,
	})
	if err != nil {
		t.Fatalf("expected nil error, got: %v", err)
	}
	if !strings.Contains(appliedYAML, "name: envoy-ai-gateway") ||
		!strings.Contains(appliedYAML, "port: 8080") ||
		!strings.Contains(appliedYAML, "type: NodePort") {
		t.Fatalf("unexpected rendered Gateway YAML:\n%s", appliedYAML)
	}
	if strings.Contains(appliedYAML, "nodePort:") || strings.Contains(appliedYAML, "patch:") {
		t.Fatalf("expected default NodePort deployment to omit fixed nodePort/patch, got:\n%s", appliedYAML)
	}
	if !waitedDeployment {
		t.Fatal("expected wait for Envoy proxy deployment Available condition")
	}
}

func TestDeployGatewayDataPlane_ServiceTypeAndNodePort(t *testing.T) {
	tests := []struct {
		name         string
		opts         GatewayDataPlaneOptions
		wantType     string
		wantPatch    bool
		wantNodePort int
	}{
		{
			name: "NodePort with auto-assigned port omits patch",
			opts: GatewayDataPlaneOptions{
				GatewayNamespace:   "oscar-svc",
				GatewayPort:        8080,
				GatewayServiceType: "NodePort",
				GatewayNodePort:    0,
			},
			wantType:  "NodePort",
			wantPatch: false,
		},
		{
			name: "NodePort with explicit port renders valid StrategicMerge patch",
			opts: GatewayDataPlaneOptions{
				GatewayNamespace:   "oscar-svc",
				GatewayPort:        8080,
				GatewayServiceType: "NodePort",
				GatewayNodePort:    30880,
			},
			wantType:     "NodePort",
			wantPatch:    true,
			wantNodePort: 30880,
		},
		{
			name: "LoadBalancer omits patch and nodePort",
			opts: GatewayDataPlaneOptions{
				GatewayNamespace:   "oscar-svc",
				GatewayPort:        8080,
				GatewayServiceType: "LoadBalancer",
				GatewayNodePort:    0,
			},
			wantType:  "LoadBalancer",
			wantPatch: false,
		},
		{
			name: "ClusterIP omits patch and nodePort",
			opts: GatewayDataPlaneOptions{
				GatewayNamespace:   "oscar-svc",
				GatewayPort:        8080,
				GatewayServiceType: "ClusterIP",
				GatewayNodePort:    0,
			},
			wantType:  "ClusterIP",
			wantPatch: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var appliedYAML string
			deployer := &DefaultKubeDeployer{
				CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
					cmd := name + " " + strings.Join(args, " ")
					switch {
					case strings.Contains(cmd, "get gateway "):
						return nil, context.DeadlineExceeded
					case strings.Contains(cmd, "apply -f -"):
						appliedYAML = string(stdin)
					case strings.Contains(cmd, "get deployment -n envoy-gateway-system"):
						return []byte(`{"items":[{"metadata":{"name":"envoy-oscar-svc-envoy-ai-gateway-123","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}}}]}`), nil
					case strings.Contains(cmd, "get svc -n envoy-gateway-system"):
						np := tt.wantNodePort
						if tt.wantType == "NodePort" && np == 0 {
							np = 31251
						}
						return []byte(fmt.Sprintf(`{"items":[{"metadata":{"name":"envoy-oscar-svc-envoy-ai-gateway-123","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"%s","ports":[{"port":8080,"nodePort":%d}]}}]}`, tt.wantType, np)), nil
					}
					return []byte("ok"), nil
				},
			}

			if err := deployer.DeployGatewayDataPlane(context.Background(), tt.opts); err != nil {
				t.Fatalf("DeployGatewayDataPlane failed: %v", err)
			}

			// Parse the first YAML document (EnvoyProxy) to validate structural YAML indentation.
			docs := strings.Split(appliedYAML, "---")
			var envoyProxy struct {
				Kind string `yaml:"kind"`
				Spec struct {
					Provider struct {
						Kubernetes struct {
							EnvoyService struct {
								Type  string `yaml:"type"`
								Patch *struct {
									Type  string `yaml:"type"`
									Value struct {
										Spec struct {
											Ports []struct {
												Name       string `yaml:"name"`
												Port       int    `yaml:"port"`
												TargetPort int    `yaml:"targetPort"`
												NodePort   int    `yaml:"nodePort"`
												Protocol   string `yaml:"protocol"`
											} `yaml:"ports"`
										} `yaml:"spec"`
									} `yaml:"value"`
								} `yaml:"patch"`
							} `yaml:"envoyService"`
						} `yaml:"kubernetes"`
					} `yaml:"provider"`
				} `yaml:"spec"`
			}
			if err := yaml.Unmarshal([]byte(docs[0]), &envoyProxy); err != nil {
				t.Fatalf("rendered EnvoyProxy YAML is invalid: %v\nYAML:\n%s", err, docs[0])
			}
			if envoyProxy.Kind != "EnvoyProxy" {
				t.Fatalf("expected EnvoyProxy document, got %q", envoyProxy.Kind)
			}
			svc := envoyProxy.Spec.Provider.Kubernetes.EnvoyService
			if svc.Type != tt.wantType {
				t.Fatalf("envoyService.type = %q, want %q", svc.Type, tt.wantType)
			}
			if !tt.wantPatch {
				if svc.Patch != nil {
					t.Fatalf("expected no patch, got %+v\nYAML:\n%s", svc.Patch, docs[0])
				}
				if strings.Contains(appliedYAML, "nodePort:") {
					t.Fatalf("expected no nodePort field in rendered YAML:\n%s", appliedYAML)
				}
				return
			}
			if svc.Patch == nil || svc.Patch.Type != "StrategicMerge" || len(svc.Patch.Value.Spec.Ports) != 1 {
				t.Fatalf("expected StrategicMerge patch with 1 port, got %+v\nYAML:\n%s", svc.Patch, docs[0])
			}
			p := svc.Patch.Value.Spec.Ports[0]
			if p.Port != tt.opts.GatewayPort || p.TargetPort != tt.opts.GatewayPort || p.NodePort != tt.wantNodePort {
				t.Fatalf("unexpected patch port: %+v (want port=%d nodePort=%d)", p, tt.opts.GatewayPort, tt.wantNodePort)
			}
		})
	}
}

func TestDeployGatewayDataPlane_ReconcilesNodePortDriftWithoutForce(t *testing.T) {
	origInterval := serviceConvergePollInterval
	serviceConvergePollInterval = time.Millisecond
	t.Cleanup(func() { serviceConvergePollInterval = origInterval })

	var appliedYAML string
	svcPoll := 0
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(cmd, "apply -f -"):
				appliedYAML = string(stdin)
			case strings.Contains(cmd, "get deployment -n envoy-gateway-system"):
				return []byte(`{"items":[{"metadata":{"name":"envoy-oscar-svc-envoy-ai-gateway-123","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}}}]}`), nil
			case strings.Contains(cmd, "get svc -n envoy-gateway-system"):
				svcPoll++
				np := 31251
				if svcPoll >= 2 {
					np = 30880
				}
				return []byte(fmt.Sprintf(`{"items":[{"metadata":{"name":"envoy-oscar-svc-envoy-ai-gateway-123","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"NodePort","ports":[{"port":8080,"nodePort":%d}]}}]}`, np)), nil
			}
			return []byte("ok"), nil
		},
	}

	err := deployer.DeployGatewayDataPlane(context.Background(), GatewayDataPlaneOptions{
		GatewayNamespace:   "oscar-svc",
		GatewayPort:        8080,
		GatewayServiceType: "NodePort",
		GatewayNodePort:    30880,
		Force:              false,
	})
	if err != nil {
		t.Fatalf("expected nil error, got: %v", err)
	}
	if !strings.Contains(appliedYAML, "nodePort: 30880") {
		t.Fatalf("expected manifest apply without --force containing nodePort 30880, got:\n%s", appliedYAML)
	}
	if svcPoll < 2 {
		t.Fatalf("expected polling until nodePort converged to 30880, got %d poll(s)", svcPoll)
	}
}

func TestValidateGatewayDataPlaneOptions(t *testing.T) {
	tests := []struct {
		name    string
		opts    GatewayDataPlaneOptions
		wantErr string
	}{
		{
			name:    "invalid service type",
			opts:    GatewayDataPlaneOptions{GatewayServiceType: "ExternalName"},
			wantErr: "unsupported gateway service type",
		},
		{
			name:    "nodePort below range",
			opts:    GatewayDataPlaneOptions{GatewayServiceType: "NodePort", GatewayNodePort: 80},
			wantErr: "30000-32767",
		},
		{
			name:    "nodePort 29999",
			opts:    GatewayDataPlaneOptions{GatewayServiceType: "NodePort", GatewayNodePort: 29999},
			wantErr: "30000-32767",
		},
		{
			name:    "nodePort 32768",
			opts:    GatewayDataPlaneOptions{GatewayServiceType: "NodePort", GatewayNodePort: 32768},
			wantErr: "30000-32767",
		},
		{
			name:    "negative nodePort",
			opts:    GatewayDataPlaneOptions{GatewayServiceType: "NodePort", GatewayNodePort: -1},
			wantErr: "30000-32767",
		},
		{
			name:    "LoadBalancer with nodePort",
			opts:    GatewayDataPlaneOptions{GatewayServiceType: "LoadBalancer", GatewayNodePort: 30880},
			wantErr: "only valid when gateway service type is NodePort",
		},
		{
			name:    "ClusterIP with nodePort",
			opts:    GatewayDataPlaneOptions{GatewayServiceType: "ClusterIP", GatewayNodePort: 30880},
			wantErr: "only valid when gateway service type is NodePort",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			deployer := &DefaultKubeDeployer{
				CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
					called = true
					return nil, nil
				},
			}
			err := deployer.DeployGatewayDataPlane(context.Background(), tt.opts)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tt.wantErr)
			}
			if called {
				t.Fatal("expected validation failure before running kubectl")
			}
		})
	}
}

func TestConnectAndDisconnectModelRoute(t *testing.T) {
	var appliedYAML string
	var deleted []string
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			if strings.Contains(cmd, "apply -f -") {
				appliedYAML = string(stdin)
			}
			if strings.Contains(cmd, "delete ") {
				deleted = append(deleted, cmd)
			}
			return []byte("ok"), nil
		},
	}

	err := deployer.ConnectModelRoute(context.Background(), ModelRouteOptions{
		Namespace: "oscar-svc",
		ModelName: "qwen2-5-05b-instruct",
	})
	if err != nil {
		t.Fatalf("ConnectModelRoute failed: %v", err)
	}
	if !strings.Contains(appliedYAML, "kind: InferencePool") ||
		!strings.Contains(appliedYAML, "name: qwen2-5-05b-instruct-pool") ||
		!strings.Contains(appliedYAML, "name: oscar-inferencemesh-epp") ||
		!strings.Contains(appliedYAML, `value: "qwen2-5-05b-instruct"`) {
		t.Fatalf("unexpected rendered route YAML:\n%s", appliedYAML)
	}

	if err := deployer.DisconnectModelRoute(context.Background(), ModelRouteOptions{
		Namespace: "oscar-svc",
		ModelName: "qwen2-5-05b-instruct",
	}); err != nil {
		t.Fatalf("DisconnectModelRoute failed: %v", err)
	}
	if len(deleted) != 4 {
		t.Fatalf("expected 4 deleted resources, got %d (%v)", len(deleted), deleted)
	}
}

func TestDeployGateway_UpgradesWhenInferencePoolExtensionMissing(t *testing.T) {
	var egUpgradeStdin string
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(cmdStr, "wait --for=condition=Available"):
				return []byte("condition met"), nil
			case strings.Contains(cmdStr, "get configmap envoy-gateway-config"):
				return []byte("enableBackend: true"), nil
			case strings.Contains(cmdStr, "helm upgrade -i eg "):
				egUpgradeStdin = string(stdin)
				return []byte("upgraded"), nil
			default:
				return []byte("ok"), nil
			}
		},
		EnvoyGatewayVersion: "1.9.3",
		AIGatewayVersion:    "1.2.0",
	}

	if err := deployer.DeployGateway(context.Background(), false); err != nil {
		t.Fatalf("DeployGateway failed: %v", err)
	}
	if !strings.Contains(egUpgradeStdin, "extensionManager:") || !strings.Contains(egUpgradeStdin, "InferencePool") {
		t.Fatalf("expected eg helm upgrade stdin with extensionManager + InferencePool, got:\n%s", egUpgradeStdin)
	}
}

func TestDeployGateway_RepairsMissingAIGatewayCRDs(t *testing.T) {
	var commands []string
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			commands = append(commands, cmdStr)
			switch {
			case strings.Contains(cmdStr, "wait --for=condition=Available"):
				return []byte("condition met"), nil
			case strings.Contains(cmdStr, "get configmap envoy-gateway-config"):
				return []byte("enableBackend: true\nInferencePool\nai-gateway-controller"), nil
			case strings.Contains(cmdStr, "auth can-i list inferencepools.inference.networking.k8s.io"):
				return []byte("yes\n"), nil
			case strings.Contains(cmdStr, "wait --for=condition=Established") && strings.Contains(cmdStr, "--timeout=1s"):
				return []byte("not found"), context.DeadlineExceeded
			case strings.Contains(cmdStr, "get crd ") && strings.Contains(cmdStr, "deletionTimestamp"):
				return []byte("2026-11-14T20:27:00Z"), nil
			default:
				return []byte("ok"), nil
			}
		},
		EnvoyGatewayVersion: "1.9.3",
		AIGatewayVersion:    "1.2.0",
	}

	if err := deployer.DeployGateway(context.Background(), false); err != nil {
		t.Fatalf("expected DeployGateway to repair missing CRDs cleanly, got: %v", err)
	}

	var waitedDelete, ranCRDHelm, waitedEstablished bool
	for _, cmd := range commands {
		if strings.Contains(cmd, "wait --for=delete crd/aigatewayroutes.aigateway.envoyproxy.io") {
			waitedDelete = true
		}
		if strings.Contains(cmd, "helm upgrade -i aieg-crd") {
			ranCRDHelm = true
		}
		if strings.Contains(cmd, "wait --for=condition=Established") && strings.Contains(cmd, "--timeout=60s") {
			waitedEstablished = true
		}
	}
	if !waitedDelete || !ranCRDHelm || !waitedEstablished {
		t.Fatalf("expected terminating CRD wait, aieg-crd helm install, and 60s Established wait; cmds=%v", commands)
	}
}

func TestConnectModelRoute_MissingCRDHint(t *testing.T) {
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			return []byte(`Error from server (NotFound): error when creating "STDIN": the server could not find the requested resource (post aigatewayroutes.aigateway.envoyproxy.io)`), context.DeadlineExceeded
		},
	}

	err := deployer.ConnectModelRoute(context.Background(), ModelRouteOptions{
		Namespace: "oscar-svc",
		ModelName: "qwen2-5-05b-instruct",
	})
	if err == nil {
		t.Fatal("expected error when CRDs are missing")
	}
	if !strings.Contains(err.Error(), "oscar-im init --force") {
		t.Fatalf("expected actionable recovery hint in error, got: %v", err)
	}
}

func TestHelmSupportsForceConflicts(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{name: "helm v3.22.1", input: "v3.22.1+gd6c1a0e", want: false},
		{name: "helm v3.8.0", input: "v3.8.0", want: false},
		{name: "helm v4.0.0 with newline", input: "v4.0.0+g123456\n", want: true},
		{name: "helm v4.1.0-rc.1", input: "v4.1.0-rc.1", want: true},
		{name: "helm v5.0.0", input: "v5.0.0", want: true},
		{name: "empty output", input: "", want: false},
		{name: "non-version output", input: "unknown", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := helmSupportsForceConflicts(tt.input); got != tt.want {
				t.Fatalf("helmSupportsForceConflicts(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestDeployGateway_ForceConflictsByHelmVersion(t *testing.T) {
	tests := []struct {
		name               string
		helmVersionOut     string
		helmVersionErr     error
		wantForceConflicts bool
	}{
		{
			name:               "helm v3 omits --force-conflicts",
			helmVersionOut:     "v3.22.1+gd6c1a0e\n",
			wantForceConflicts: false,
		},
		{
			name:               "helm v4 includes --force-conflicts",
			helmVersionOut:     "v4.0.0+gabcdef\n",
			wantForceConflicts: true,
		},
		{
			name:               "helm version error falls back without --force-conflicts",
			helmVersionErr:     context.DeadlineExceeded,
			wantForceConflicts: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var helmUpgradeCmds []string
			deployer := &DefaultKubeDeployer{
				CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
					cmdStr := name + " " + strings.Join(args, " ")
					if cmdStr == "helm version --short" {
						return []byte(tt.helmVersionOut), tt.helmVersionErr
					}
					if strings.HasPrefix(cmdStr, "helm upgrade -i ") {
						helmUpgradeCmds = append(helmUpgradeCmds, cmdStr)
					}
					return []byte("ok"), nil
				},
				EnvoyGatewayVersion: "1.9.3",
				AIGatewayVersion:    "1.2.0",
			}

			if err := deployer.DeployGateway(context.Background(), true); err != nil {
				t.Fatalf("DeployGateway failed: %v", err)
			}

			if len(helmUpgradeCmds) != 3 {
				t.Fatalf("expected 3 helm upgrade calls, got %d: %v", len(helmUpgradeCmds), helmUpgradeCmds)
			}

			for _, cmd := range helmUpgradeCmds {
				hasFlag := strings.Contains(cmd, "--force-conflicts")
				if hasFlag != tt.wantForceConflicts {
					t.Fatalf("cmd %q has --force-conflicts=%v, want %v", cmd, hasFlag, tt.wantForceConflicts)
				}
			}
			if !strings.HasSuffix(helmUpgradeCmds[0], " -f -") {
				t.Fatalf("expected eg helm upgrade to end with ' -f -', got %q", helmUpgradeCmds[0])
			}
		})
	}
}

func TestDeployGateway_AppliesInferencePoolRBACBeforeHelm(t *testing.T) {
	var commands []string
	var appliedStdin string
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			commands = append(commands, cmdStr)
			if cmdStr == "kubectl apply -f -" {
				appliedStdin = string(stdin)
			}
			return []byte("ok"), nil
		},
		EnvoyGatewayVersion: "1.9.3",
		AIGatewayVersion:    "1.2.0",
	}

	if err := deployer.DeployGateway(context.Background(), true); err != nil {
		t.Fatalf("DeployGateway failed: %v", err)
	}

	applyIdx, helmEGIdx, waitEGIdx := -1, -1, -1
	for i, cmd := range commands {
		if applyIdx == -1 && cmd == "kubectl apply -f -" {
			applyIdx = i
		}
		if helmEGIdx == -1 && strings.Contains(cmd, "helm upgrade -i eg ") {
			helmEGIdx = i
		}
		if waitEGIdx == -1 && strings.Contains(cmd, "wait --for=condition=Available deployment/envoy-gateway") {
			waitEGIdx = i
		}
	}

	if applyIdx == -1 || helmEGIdx == -1 || waitEGIdx == -1 {
		t.Fatalf("expected apply, helm upgrade eg, and wait commands; got %v", commands)
	}
	if !(applyIdx < helmEGIdx && helmEGIdx < waitEGIdx) {
		t.Fatalf("expected RBAC apply (%d) before helm upgrade eg (%d) before wait (%d); cmds=%v", applyIdx, helmEGIdx, waitEGIdx, commands)
	}

	for _, want := range []string{
		"kind: ClusterRole",
		"kind: ClusterRoleBinding",
		"name: envoy-gateway-inferencepool-reader",
		"inference.networking.k8s.io",
		"inferencepools",
		"inferencepools/status",
		"name: envoy-gateway",
		"namespace: envoy-gateway-system",
		"- get",
		"- list",
		"- watch",
	} {
		if !strings.Contains(appliedStdin, want) {
			t.Fatalf("expected RBAC manifest to contain %q, got:\n%s", want, appliedStdin)
		}
	}
	for _, forbidden := range []string{"- create", "- delete", "- update", "- patch"} {
		if strings.Contains(appliedStdin, forbidden) {
			t.Fatalf("expected least-privilege RBAC manifest without %q, got:\n%s", forbidden, appliedStdin)
		}
	}
}

func TestDeployGateway_RepairsMissingInferencePoolRBAC(t *testing.T) {
	var appliedRBAC, upgradedEG bool
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(cmdStr, "wait --for=condition=Available"):
				return []byte("condition met"), nil
			case strings.Contains(cmdStr, "get configmap envoy-gateway-config"):
				return []byte("enableBackend: true\nInferencePool\nai-gateway-controller"), nil
			case strings.Contains(cmdStr, "auth can-i list inferencepools.inference.networking.k8s.io"):
				return []byte("no\n"), context.DeadlineExceeded
			case cmdStr == "kubectl apply -f -":
				appliedRBAC = strings.Contains(string(stdin), "envoy-gateway-inferencepool-reader")
				return []byte("configured"), nil
			case strings.Contains(cmdStr, "helm upgrade -i eg "):
				upgradedEG = true
				return []byte("upgraded"), nil
			default:
				return []byte("ok"), nil
			}
		},
		EnvoyGatewayVersion: "1.9.3",
		AIGatewayVersion:    "1.2.0",
	}

	if err := deployer.DeployGateway(context.Background(), false); err != nil {
		t.Fatalf("DeployGateway failed: %v", err)
	}
	if !appliedRBAC || !upgradedEG {
		t.Fatalf("expected missing RBAC to trigger apply and helm upgrade; appliedRBAC=%v upgradedEG=%v", appliedRBAC, upgradedEG)
	}
}

func TestDeployGateway_ReturnsErrorWhenInferencePoolRBACApplyFails(t *testing.T) {
	var helmCalled bool
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			if cmdStr == "kubectl apply -f -" {
				return []byte("forbidden"), context.DeadlineExceeded
			}
			if strings.HasPrefix(cmdStr, "helm upgrade -i eg ") {
				helmCalled = true
			}
			return []byte("ok"), nil
		},
		EnvoyGatewayVersion: "1.9.3",
		AIGatewayVersion:    "1.2.0",
	}

	err := deployer.DeployGateway(context.Background(), true)
	if err == nil {
		t.Fatal("expected error when InferencePool RBAC apply fails")
	}
	if !strings.Contains(err.Error(), "InferencePool RBAC") {
		t.Fatalf("expected error to mention InferencePool RBAC, got: %v", err)
	}
	if helmCalled {
		t.Fatal("expected helm upgrade not to run when RBAC apply fails")
	}
}

func TestRemoveGateway_DeletesInferencePoolRBAC(t *testing.T) {
	var commands []string
	deployer := &DefaultKubeDeployer{
		CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			commands = append(commands, name+" "+strings.Join(args, " "))
			return []byte("ok"), nil
		},
	}

	if err := deployer.RemoveGateway(context.Background()); err != nil {
		t.Fatalf("RemoveGateway failed: %v", err)
	}

	var deletedBinding, deletedRole bool
	for _, cmd := range commands {
		if cmd == "kubectl delete clusterrolebinding envoy-gateway-inferencepool-reader --ignore-not-found=true" {
			deletedBinding = true
		}
		if cmd == "kubectl delete clusterrole envoy-gateway-inferencepool-reader --ignore-not-found=true" {
			deletedRole = true
		}
	}
	if !deletedBinding || !deletedRole {
		t.Fatalf("expected ClusterRoleBinding and ClusterRole deletion; deletedBinding=%v deletedRole=%v cmds=%v", deletedBinding, deletedRole, commands)
	}
}

func TestDeployEPP_SecretChecksumChangesOnCredentialRotation(t *testing.T) {
	extractChecksum := func(password string) string {
		var deploymentYAML string
		deployer := &DefaultKubeDeployer{
			CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				if strings.Contains(strings.Join(args, " "), "apply -f -") && strings.Contains(string(stdin), "kind: Deployment") {
					deploymentYAML = string(stdin)
				}
				return []byte("ok"), nil
			},
		}
		err := deployer.DeployEPP(context.Background(), EPPDeployOptions{
			Namespace:         "oscar-svc",
			ModelName:         "qwen2-5-05b-instruct",
			EPPImage:          "epp:v1",
			OscarAuthUser:     "oscar",
			OscarAuthPassword: password,
		})
		if err != nil {
			t.Fatalf("DeployEPP failed: %v", err)
		}
		for _, line := range strings.Split(deploymentYAML, "\n") {
			if strings.Contains(line, "oscar-inferencemesh.io/auth-secret-sha256:") {
				return strings.TrimSpace(line)
			}
		}
		t.Fatalf("missing auth-secret-sha256 annotation in:\n%s", deploymentYAML)
		return ""
	}

	sum1 := extractChecksum("password-one")
	sum2 := extractChecksum("password-two")
	sum1Again := extractChecksum("password-one")
	if sum1 == sum2 {
		t.Fatalf("expected auth-secret-sha256 to change on credential rotation, both were %s", sum1)
	}
	if sum1 != sum1Again {
		t.Fatalf("expected deterministic auth-secret-sha256, got %s vs %s", sum1, sum1Again)
	}
}

func TestDeployEPP_OscarAuthSecretRotationAndCleanup(t *testing.T) {
	runDeploy := func(t *testing.T, opts EPPDeployOptions) (secretYAML, deployYAML string, cmds []string) {
		t.Helper()
		deployer := &DefaultKubeDeployer{
			CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				cmd := name + " " + strings.Join(args, " ")
				cmds = append(cmds, cmd)
				if strings.Contains(cmd, "apply -f -") {
					manifest := string(stdin)
					if strings.Contains(manifest, "kind: Secret") && strings.Contains(manifest, "name: "+oscarAuthSecretName) {
						secretYAML = manifest
					} else if strings.Contains(manifest, "kind: Deployment") {
						deployYAML = manifest
					}
				}
				return []byte("ok"), nil
			},
		}
		if err := deployer.DeployEPP(context.Background(), opts); err != nil {
			t.Fatalf("DeployEPP failed: %v", err)
		}
		return secretYAML, deployYAML, cmds
	}

	parseSecret := func(t *testing.T, raw string) (map[string]string, map[string]string) {
		t.Helper()
		var parsed struct {
			Data       map[string]string `yaml:"data"`
			StringData map[string]string `yaml:"stringData"`
		}
		if err := yaml.Unmarshal([]byte(raw), &parsed); err != nil {
			t.Fatalf("failed to parse Secret YAML: %v\n%s", err, raw)
		}
		return parsed.Data, parsed.StringData
	}

	extractAuthChecksum := func(t *testing.T, deployYAML string) string {
		t.Helper()
		for _, line := range strings.Split(deployYAML, "\n") {
			if strings.Contains(line, "oscar-inferencemesh.io/auth-secret-sha256:") {
				return strings.TrimSpace(line)
			}
		}
		t.Fatalf("missing auth-secret-sha256 annotation in:\n%s", deployYAML)
		return ""
	}

	tests := []struct {
		name     string
		opts     EPPDeployOptions
		wantData map[string]string
		wantDel  bool
	}{
		{
			name: "basic_auth_clears_auth_token_key",
			opts: EPPDeployOptions{
				Namespace:         "oscar-svc",
				ModelName:         "m",
				EPPImage:          "epp:v1",
				OscarAuthUser:     "oscar",
				OscarAuthPassword: "pass",
				OscarAuthToken:    "",
			},
			wantData: map[string]string{
				"auth_user":     base64.StdEncoding.EncodeToString([]byte("oscar")),
				"auth_password": base64.StdEncoding.EncodeToString([]byte("pass")),
				"auth_token":    "",
			},
		},
		{
			name: "bearer_auth_clears_basic_keys",
			opts: EPPDeployOptions{
				Namespace:      "oscar-svc",
				ModelName:      "m",
				EPPImage:       "epp:v1",
				OscarAuthToken: "tok-123",
			},
			wantData: map[string]string{
				"auth_user":     "",
				"auth_password": "",
				"auth_token":    base64.StdEncoding.EncodeToString([]byte("tok-123")),
			},
		},
		{
			name: "empty_auth_deletes_stale_secret",
			opts: EPPDeployOptions{
				Namespace: "oscar-svc",
				ModelName: "m",
				EPPImage:  "epp:v1",
			},
			wantDel: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secretYAML, deployYAML, cmds := runDeploy(t, tt.opts)
			if tt.wantDel {
				if secretYAML != "" {
					t.Fatalf("did not expect auth Secret to be applied when auth is empty:\n%s", secretYAML)
				}
				if !strings.Contains(strings.Join(cmds, "\n"), "delete secret "+oscarAuthSecretName+" -n oscar-svc --ignore-not-found=true") {
					t.Fatalf("expected stale auth Secret deletion, got cmds: %v", cmds)
				}
				if !strings.Contains(deployYAML, `oscar-inferencemesh.io/auth-secret-sha256: "none"`) {
					t.Fatalf("expected auth-secret-sha256 \"none\" when auth is empty:\n%s", deployYAML)
				}
				return
			}
			data, stringData := parseSecret(t, secretYAML)
			if len(stringData) != 0 {
				t.Fatalf("expected Secret to omit stringData so kubectl apply clears stale keys:\n%s", secretYAML)
			}
			if len(data) != len(tt.wantData) {
				t.Fatalf("expected %d Secret data keys, got %v", len(tt.wantData), data)
			}
			for k, want := range tt.wantData {
				got, ok := data[k]
				if !ok {
					t.Fatalf("missing key %q in Secret data: %v", k, data)
				}
				if got != want {
					t.Fatalf("key %q: got %q, want %q", k, got, want)
				}
			}
		})
	}

	t.Run("rotation_bearer_to_basic_changes_checksum_and_clears_token", func(t *testing.T) {
		_, bearerDeploy, _ := runDeploy(t, EPPDeployOptions{
			Namespace:         "oscar-svc",
			ModelName:         "m",
			EPPImage:          "epp:v1",
			OscarAuthUser:     "oscar",
			OscarAuthPassword: "pass",
			OscarAuthToken:    "tok-old",
		})
		basicSecret, basicDeploy, _ := runDeploy(t, EPPDeployOptions{
			Namespace:         "oscar-svc",
			ModelName:         "m",
			EPPImage:          "epp:v1",
			OscarAuthUser:     "oscar",
			OscarAuthPassword: "pass",
			OscarAuthToken:    "",
		})
		bearerSum := extractAuthChecksum(t, bearerDeploy)
		basicSum := extractAuthChecksum(t, basicDeploy)
		if bearerSum == basicSum {
			t.Fatalf("expected auth-secret-sha256 to change when rotating Bearer -> Basic, both were %s", basicSum)
		}
		data, stringData := parseSecret(t, basicSecret)
		if len(stringData) != 0 {
			t.Fatalf("expected basic Secret to use data instead of stringData:\n%s", basicSecret)
		}
		if got, ok := data["auth_token"]; !ok || got != "" {
			t.Fatalf("expected rotation to Basic to clear auth_token, got ok=%v val=%q", ok, got)
		}
	})
}

func TestDeployEPP_FederationSecretBundlingAndStaleCleanup(t *testing.T) {
	tmp := t.TempDir()
	caPath := filepath.Join(tmp, "remote-ca.crt")
	tokPath := filepath.Join(tmp, "remote-token")
	if err := os.WriteFile(caPath, []byte("FAKE-CA-PEM"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokPath, []byte("remote-secret-token"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Run("bundles_remote_ca_and_token_files_and_sets_checksum", func(t *testing.T) {
		var applied []string
		deployer := &DefaultKubeDeployer{
			CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				if strings.Contains(strings.Join(args, " "), "apply -f -") {
					applied = append(applied, string(stdin))
				}
				return []byte("ok"), nil
			},
		}
		err := deployer.DeployEPP(context.Background(), EPPDeployOptions{
			Namespace: "oscar-svc",
			ModelName: "qwen2-5-05b-instruct",
			EPPImage:  "epp:v1",
			FederatedClusters: []config.FederatedClusterConfig{
				{ClusterID: "local", Local: true},
				{
					ClusterID:       "edge-1",
					KubeAPIServer:   "https://edge.example.com:6443",
					KubeCAFile:      caPath,
					KubeTokenFile:   tokPath,
					RoutableAddress: "203.0.113.10",
				},
			},
		})
		if err != nil {
			t.Fatalf("DeployEPP failed: %v", err)
		}
		if len(applied) != 2 {
			t.Fatalf("expected 2 applied manifests (federation Secret + EPP), got %d", len(applied))
		}
		fedSecret := applied[0]
		for _, want := range []string{"name: oscar-inferencemesh-epp-federation", "ca-edge-1.crt:", "token-edge-1:", "federated-clusters.yaml:"} {
			if !strings.Contains(fedSecret, want) {
				t.Fatalf("federation Secret missing %q:\n%s", want, fedSecret)
			}
		}
		if strings.Contains(fedSecret, "remote-secret-token") {
			t.Fatalf("federation Secret leaked raw token instead of base64 data:\n%s", fedSecret)
		}
		eppYAML := applied[1]
		if !strings.Contains(eppYAML, `value: "/etc/oscar-im/federation/federated-clusters.yaml"`) {
			t.Fatalf("expected EPP_FEDERATED_CLUSTERS_FILE mount path in Deployment:\n%s", eppYAML)
		}
		if strings.Contains(eppYAML, `oscar-inferencemesh.io/federation-secret-sha256: "none"`) {
			t.Fatalf("expected non-empty federation secret checksum in Deployment:\n%s", eppYAML)
		}
	})

	t.Run("rejects_kubeconfig_only_remote_cluster", func(t *testing.T) {
		_, err := BuildFederationSecretData([]config.FederatedClusterConfig{
			{ClusterID: "remote-kc", KubeContext: "ctx-remote", RoutableAddress: "203.0.113.10"},
		})
		if err == nil || !strings.Contains(err.Error(), "kube_api_server") {
			t.Fatalf("expected clear error rejecting kubeconfig-only remote cluster, got: %v", err)
		}
	})

	t.Run("rejects_empty_ca_file_and_sanitized_key_collision", func(t *testing.T) {
		_, err := BuildFederationSecretData([]config.FederatedClusterConfig{
			{ClusterID: "no-ca", KubeAPIServer: "https://a.example.com:6443", KubeToken: "tok"},
		})
		if err == nil || !strings.Contains(err.Error(), "kube_ca_file is required") {
			t.Fatalf("expected explicit empty kube_ca_file error, got: %v", err)
		}
		_, err = BuildFederationSecretData([]config.FederatedClusterConfig{
			{ClusterID: "eu/west", KubeAPIServer: "https://a.example.com:6443", KubeCAFile: caPath, KubeToken: "tok1"},
			{ClusterID: "eu-west", KubeAPIServer: "https://b.example.com:6443", KubeCAFile: caPath, KubeToken: "tok2"},
		})
		if err == nil || !strings.Contains(err.Error(), "collides") {
			t.Fatalf("expected collision error for sanitized cluster IDs, got: %v", err)
		}
	})

	t.Run("clears_env_and_deletes_stale_secret_when_empty", func(t *testing.T) {
		var cmds []string
		var eppYAML string
		deployer := &DefaultKubeDeployer{
			CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				cmd := name + " " + strings.Join(args, " ")
				cmds = append(cmds, cmd)
				if strings.Contains(cmd, "apply -f -") {
					eppYAML = string(stdin)
				}
				return []byte("ok"), nil
			},
		}
		if err := deployer.DeployEPP(context.Background(), EPPDeployOptions{
			Namespace: "oscar-svc", ModelName: "m", EPPImage: "epp:v1",
		}); err != nil {
			t.Fatalf("DeployEPP failed: %v", err)
		}
		if !strings.Contains(strings.Join(cmds, "\n"), "delete secret oscar-inferencemesh-epp-federation") {
			t.Fatalf("expected stale federation secret deletion, got cmds: %v", cmds)
		}
		if !strings.Contains(eppYAML, "name: EPP_FEDERATED_CLUSTERS_FILE\n              value: \"\"") {
			t.Fatalf("expected empty EPP_FEDERATED_CLUSTERS_FILE when unconfigured:\n%s", eppYAML)
		}
	})
}

func TestDeployEPP_ConditionalPDBByReplicas(t *testing.T) {
	t.Run("replicas_2_applies_pdb", func(t *testing.T) {
		var pdbYAML string
		deployer := &DefaultKubeDeployer{
			CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				if strings.Contains(strings.Join(args, " "), "apply -f -") && strings.Contains(string(stdin), "kind: PodDisruptionBudget") {
					pdbYAML = string(stdin)
				}
				return []byte("ok"), nil
			},
		}
		if err := deployer.DeployEPP(context.Background(), EPPDeployOptions{
			Namespace: "oscar-svc", ModelName: "m", EPPImage: "epp:v1", Replicas: 2,
		}); err != nil {
			t.Fatalf("DeployEPP failed: %v", err)
		}
		if !strings.Contains(pdbYAML, "minAvailable: 1") {
			t.Fatalf("expected PodDisruptionBudget with minAvailable: 1 when Replicas=2, got:\n%s", pdbYAML)
		}
	})

	t.Run("replicas_1_deletes_pdb", func(t *testing.T) {
		var deletedPDB bool
		deployer := &DefaultKubeDeployer{
			CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				if strings.Contains(strings.Join(args, " "), "delete poddisruptionbudget oscar-inferencemesh-epp") {
					deletedPDB = true
				}
				return []byte("ok"), nil
			},
		}
		if err := deployer.DeployEPP(context.Background(), EPPDeployOptions{
			Namespace: "oscar-svc", ModelName: "m", EPPImage: "epp:v1", Replicas: 1,
		}); err != nil {
			t.Fatalf("DeployEPP failed: %v", err)
		}
		if !deletedPDB {
			t.Fatal("expected single-replica deploy to delete PDB so node drains are not blocked")
		}
	})
}

func TestDetectCurrentKindCluster(t *testing.T) {
	tests := []struct {
		name        string
		currentCtx  string
		kindList    string
		wantCluster string
	}{
		{
			name:        "matches_current_kind_context",
			currentCtx:  "kind-custom-dev\n",
			kindList:    "oscar-test-old\ncustom-dev\n",
			wantCluster: "custom-dev",
		},
		{
			name:        "ignores_oscar_test_when_context_is_remote",
			currentCtx:  "prod-eks-cluster\n",
			kindList:    "oscar-test-local\n",
			wantCluster: "",
		},
		{
			name:        "returns_empty_when_kind_context_missing_from_list",
			currentCtx:  "kind-deleted\n",
			kindList:    "oscar-test-local\n",
			wantCluster: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := &DefaultKubeDeployer{
				CommandRunner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
					cmd := name + " " + strings.Join(args, " ")
					switch cmd {
					case "kubectl config current-context":
						return []byte(tt.currentCtx), nil
					case "kind get clusters":
						return []byte(tt.kindList), nil
					}
					return nil, nil
				},
			}
			got := d.detectCurrentKindCluster(context.Background())
			if got != tt.wantCluster {
				t.Fatalf("detectCurrentKindCluster() = %q, want %q", got, tt.wantCluster)
			}
		})
	}
}

func TestDeployEPP_ValidationAndSecretDeleteErrors(t *testing.T) {
	okRunner := func(context.Context, []byte, string, ...string) ([]byte, error) {
		return []byte("ok"), nil
	}

	t.Run("rejects_empty_epp_image", func(t *testing.T) {
		d := &DefaultKubeDeployer{CommandRunner: okRunner}
		if err := d.DeployEPP(context.Background(), EPPDeployOptions{Namespace: "oscar-svc"}); err == nil || !strings.Contains(err.Error(), "epp image is required") {
			t.Fatalf("expected missing epp image error, got %v", err)
		}
	})

	controlCases := []struct {
		name string
		opts EPPDeployOptions
	}{
		{"namespace_newline", EPPDeployOptions{Namespace: "oscar-svc\nkind: Evil", EPPImage: "epp:v1"}},
		{"model_newline", EPPDeployOptions{Namespace: "oscar-svc", ModelName: "m\nfoo", EPPImage: "epp:v1"}},
		{"image_control_char", EPPDeployOptions{Namespace: "oscar-svc", EPPImage: "epp:v1\r\n"}},
		{"oscar_endpoint_newline", EPPDeployOptions{Namespace: "oscar-svc", EPPImage: "epp:v1", OscarEndpoint: "http://oscar\nfoo"}},
		{"oscar_cluster_id_newline", EPPDeployOptions{Namespace: "oscar-svc", EPPImage: "epp:v1", OscarClusterID: "local\tbad"}},
	}
	for _, tt := range controlCases {
		t.Run("rejects_"+tt.name, func(t *testing.T) {
			d := &DefaultKubeDeployer{CommandRunner: okRunner}
			if err := d.DeployEPP(context.Background(), tt.opts); err == nil || !strings.Contains(err.Error(), "control characters") {
				t.Fatalf("expected control char rejection for %s, got %v", tt.name, err)
			}
		})
	}

	t.Run("rejects_gateway_name_newline", func(t *testing.T) {
		if err := ValidateGatewayDataPlaneOptions(GatewayDataPlaneOptions{GatewayName: "gw\nInjected"}); err == nil {
			t.Fatal("expected newline in GatewayName to be rejected")
		}
	})

	t.Run("propagates_secret_delete_error", func(t *testing.T) {
		d := &DefaultKubeDeployer{
			CommandRunner: func(_ context.Context, _ []byte, _ string, args ...string) ([]byte, error) {
				if strings.Contains(strings.Join(args, " "), "delete secret "+oscarAuthSecretName) {
					return []byte("forbidden"), errors.New("exit status 1")
				}
				return []byte("ok"), nil
			},
		}
		err := d.DeployEPP(context.Background(), EPPDeployOptions{Namespace: "oscar-svc", EPPImage: "epp:v1"})
		if err == nil || !strings.Contains(err.Error(), oscarAuthSecretName) {
			t.Fatalf("expected OSCAR auth secret delete error to propagate, got %v", err)
		}
	})
}

func TestRemoveGateway_AggregatesErrors(t *testing.T) {
	d := &DefaultKubeDeployer{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		CommandRunner: func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			switch {
			case strings.HasPrefix(cmd, "helm status"):
				return []byte("STATUS: deployed"), nil
			case strings.HasPrefix(cmd, "helm uninstall aieg "):
				return []byte("uninstall boom"), errors.New("helm failed")
			case strings.Contains(cmd, "delete namespace envoy-gateway-system"):
				return []byte("ns boom"), errors.New("ns delete failed")
			default:
				return []byte("ok"), nil
			}
		},
	}

	err := d.RemoveGateway(context.Background())
	if err == nil {
		t.Fatal("expected aggregated cleanup error from RemoveGateway")
	}
	if !strings.Contains(err.Error(), "helm failed") || !strings.Contains(err.Error(), "ns delete failed") {
		t.Fatalf("expected both errors joined, got: %v", err)
	}
}

func TestDeployGateway_UsesLookPathHook(t *testing.T) {
	d := &DefaultKubeDeployer{
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
	}
	if err := d.DeployGateway(context.Background(), false); err == nil || !strings.Contains(err.Error(), "helm not found") {
		t.Fatalf("expected helm not found error via LookPath hook, got %v", err)
	}
}

func TestWaitForEnvoyServiceConverged_EmptyTypeDefaultsToClusterIP(t *testing.T) {
	origInterval := serviceConvergePollInterval
	serviceConvergePollInterval = time.Millisecond
	t.Cleanup(func() { serviceConvergePollInterval = origInterval })

	d := &DefaultKubeDeployer{
		CommandRunner: func(_ context.Context, _ []byte, _ string, _ ...string) ([]byte, error) {
			// Empty spec.type in Kubernetes defaults to ClusterIP, never NodePort.
			return []byte(`{"items":[{"metadata":{"name":"envoy-svc","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"ports":[{"port":8080}]}}]}`), nil
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := d.waitForEnvoyServiceConverged(ctx, "envoy-ai-gateway", "oscar-svc", 8080, "NodePort", 0); err == nil {
		t.Fatal("expected empty spec.type not to match desired NodePort")
	}
	if err := d.waitForEnvoyServiceConverged(context.Background(), "envoy-ai-gateway", "oscar-svc", 8080, "ClusterIP", 0); err != nil {
		t.Fatalf("expected empty spec.type to match ClusterIP, got %v", err)
	}
}

func TestWaitForEnvoyDataPlane_FiltersByOwningNamespaceWithFallback(t *testing.T) {
	origInterval := serviceConvergePollInterval
	serviceConvergePollInterval = time.Millisecond
	t.Cleanup(func() { serviceConvergePollInterval = origInterval })

	t.Run("prefers_matching_namespace", func(t *testing.T) {
		var waitedDeploy string
		d := &DefaultKubeDeployer{
			CommandRunner: func(_ context.Context, _ []byte, _ string, args ...string) ([]byte, error) {
				cmd := strings.Join(args, " ")
				if strings.Contains(cmd, "get deployment") {
					return []byte(`{"items":[
						{"metadata":{"name":"envoy-other-ns","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"other-ns"}}},
						{"metadata":{"name":"envoy-target-ns","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}}}
					]}`), nil
				}
				if strings.Contains(cmd, "wait --for=condition=Available") {
					waitedDeploy = cmd
				}
				return []byte("ok"), nil
			},
		}
		if err := d.waitForEnvoyDataPlane(context.Background(), "envoy-ai-gateway", "oscar-svc"); err != nil {
			t.Fatalf("waitForEnvoyDataPlane failed: %v", err)
		}
		if !strings.Contains(waitedDeploy, "deployment/envoy-target-ns") {
			t.Fatalf("expected wait on envoy-target-ns, got %q", waitedDeploy)
		}
	})

	t.Run("falls_back_to_unlabeled", func(t *testing.T) {
		var waitedDeploy string
		d := &DefaultKubeDeployer{
			CommandRunner: func(_ context.Context, _ []byte, _ string, args ...string) ([]byte, error) {
				cmd := strings.Join(args, " ")
				if strings.Contains(cmd, "get deployment") {
					return []byte(`{"items":[
						{"metadata":{"name":"envoy-other-ns","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"other-ns"}}},
						{"metadata":{"name":"envoy-unlabeled"}}
					]}`), nil
				}
				if strings.Contains(cmd, "wait --for=condition=Available") {
					waitedDeploy = cmd
				}
				return []byte("ok"), nil
			},
		}
		if err := d.waitForEnvoyDataPlane(context.Background(), "envoy-ai-gateway", "oscar-svc"); err != nil {
			t.Fatalf("waitForEnvoyDataPlane failed: %v", err)
		}
		if !strings.Contains(waitedDeploy, "deployment/envoy-unlabeled") {
			t.Fatalf("expected fallback wait on envoy-unlabeled, got %q", waitedDeploy)
		}
	})
}
