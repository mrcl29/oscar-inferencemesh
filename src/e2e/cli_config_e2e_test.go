//go:build e2e

package e2e_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/k8s"
)

func TestE2E_01_CLIConfigAndValidation(t *testing.T) {
	cli, epp := buildBinariesOnce(t)

	t.Run("subcommands_persistence_permissions_and_import", func(t *testing.T) {
		tmp := t.TempDir()
		cfgPath := filepath.Join(tmp, "config.yaml")
		oscarCLICfg := filepath.Join(tmp, ".oscar-cli", "config.yaml")
		if err := os.MkdirAll(filepath.Dir(oscarCLICfg), 0o700); err != nil {
			t.Fatal(err)
		}
		seed := "oscar:\n  staging:\n    endpoint: https://staging.example.org\n    auth_user: u\n    auth_password: p\n    ssl_verify: true\ndefault: staging\n"
		if err := os.WriteFile(oscarCLICfg, []byte(seed), 0o600); err != nil {
			t.Fatal(err)
		}
		env := []string{
			"OSCAR_IM_CONFIG=" + cfgPath,
			"HOME=" + tmp,
			"KUBECONFIG=" + filepath.Join(tmp, "nonexistent-kubeconfig"),
		}

		if out, err := runBinary(t, cli, env, "version"); err != nil || strings.TrimSpace(out) == "" {
			t.Fatalf("version failed: err=%v out=%s", err, out)
		}
		if out, err := runBinary(t, cli, env, "help"); err != nil || !strings.Contains(out, "init") || !strings.Contains(out, "model") {
			t.Fatalf("help failed: err=%v out=%s", err, out)
		}
		if out, err := runBinary(t, cli, env, "config", "path"); err != nil || !strings.Contains(out, cfgPath) {
			t.Fatalf("config path mismatch: err=%v out=%s", err, out)
		}
		if out, err := runBinary(t, cli, env, "config", "set", "model", "llama3-8b"); err != nil {
			t.Fatalf("config set model failed: err=%v out=%s", err, out)
		}
		if out, err := runBinary(t, cli, env, "config", "set", "routing_mode", "least_kv_cache"); err != nil {
			t.Fatalf("config set routing_mode failed: err=%v out=%s", err, out)
		}
		if out, err := runBinary(t, cli, env, "config", "set", "min_replicas", "0"); err == nil || !strings.Contains(out, "OSCAR") {
			t.Fatalf("expected config set min_replicas to fail referencing OSCAR, got err=%v out=%s", err, out)
		}
		if out, err := runBinary(t, cli, env, "config", "set", "max_replicas", "5"); err == nil || !strings.Contains(out, "OSCAR") {
			t.Fatalf("expected config set max_replicas to fail referencing OSCAR, got err=%v out=%s", err, out)
		}
		if out, err := runBinary(t, cli, env, "config", "import"); err != nil {
			t.Fatalf("config import failed: err=%v out=%s", err, out)
		}
		if out, err := runBinary(t, cli, env, "config", "use", "staging"); err != nil {
			t.Fatalf("config use staging failed: err=%v out=%s", err, out)
		}
		viewOut, err := runBinary(t, cli, env, "config", "view")
		if err != nil {
			t.Fatalf("config view failed: err=%v out=%s", err, viewOut)
		}
		for _, want := range []string{"llama3-8b", "least_kv_cache", "current_cluster: staging"} {
			if !strings.Contains(viewOut, want) {
				t.Fatalf("expected %q in config view:\n%s", want, viewOut)
			}
		}
		for _, forbidden := range []string{"min_replicas", "max_replicas"} {
			if strings.Contains(viewOut, forbidden) {
				t.Fatalf("did not expect %q in config view:\n%s", forbidden, viewOut)
			}
		}
		fi, err := os.Stat(cfgPath)
		if err != nil {
			t.Fatalf("stat config file: %v", err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("config file mode = %o, want 0600", fi.Mode().Perm())
		}
	})

	t.Run("epp_startup_validation_fails_fast", func(t *testing.T) {
		tmpDir := t.TempDir()
		tmpCfg := filepath.Join(tmpDir, "config.yaml")
		isolatedKubeconfig := filepath.Join(tmpDir, "nonexistent-kubeconfig")
		cases := []struct {
			name string
			env  []string
		}{
			{"equal_ports", []string{"EPP_HTTP_PORT=9002", "EPP_GRPC_PORT=9002"}},
			{"invalid_routing_mode", []string{"EPP_ROUTING_MODE=bogus"}},
			{"negative_weight", []string{"EPP_WEIGHT_KV=-1"}},
			{"all_zero_composite_weights", []string{"EPP_ROUTING_MODE=composite_score", "EPP_WEIGHT_KV=0", "EPP_WEIGHT_WAITING=0", "EPP_WEIGHT_RUNNING=0"}},
			{"nan_timeout", []string{"EPP_METRICS_TIMEOUT_SEC=NaN"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env := append([]string{
					"OSCAR_IM_CONFIG=" + tmpCfg,
					"KUBECONFIG=" + isolatedKubeconfig,
				}, tc.env...)
				out, err := runBinary(t, epp, env, "--self-check")
				if err == nil {
					t.Fatalf("expected non-zero exit for %s, got output:\n%s", tc.name, out)
				}
			})
		}
	})

	t.Run("epp_self_check_redacts_oscar_credentials", func(t *testing.T) {
		tmpDir := t.TempDir()
		tmpCfg := filepath.Join(tmpDir, "config.yaml")
		env := []string{
			"OSCAR_IM_CONFIG=" + tmpCfg,
			"KUBECONFIG=" + filepath.Join(tmpDir, "nonexistent-kubeconfig"),
			"OSCAR_ENDPOINT=http://127.0.0.1:1",
			"OSCAR_AUTH_USER=e2e-secret-user",
			"OSCAR_AUTH_PASSWORD=e2e-secret-password",
			"OSCAR_AUTH_TOKEN=e2e-secret-token",
		}
		out, err := runBinary(t, epp, env, "--self-check")
		if err != nil {
			t.Fatalf("--self-check failed: err=%v out=%s", err, out)
		}
		for _, forbidden := range []string{"e2e-secret-user", "e2e-secret-password", "e2e-secret-token"} {
			if strings.Contains(out, forbidden) {
				t.Fatalf("--self-check leaked %q:\n%s", forbidden, out)
			}
		}
	})
}

func TestE2E_02_MeshLifecycleDeployerContract(t *testing.T) {
	var cmds []string
	var applied []string
	deployer := &k8s.DefaultKubeDeployer{
		CommandRunner: func(_ context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmdLine := name + " " + strings.Join(args, " ")
			cmds = append(cmds, cmdLine)
			if strings.Contains(cmdLine, "wait --for=condition=Available") {
				return nil, context.DeadlineExceeded
			}
			if strings.Contains(cmdLine, "apply -f -") {
				applied = append(applied, string(stdin))
			}
			return []byte("ok"), nil
		},
	}

	// 1. DeployEPP creates Secret via stdin, normalizes OSCAR endpoint, and propagates weights.
	err := deployer.DeployEPP(context.Background(), k8s.EPPDeployOptions{
		Namespace:         "oscar-svc",
		ModelName:         "qwen2-5-05b-instruct",
		EPPImage:          "oscar-inferencemesh-epp:e2e",
		OscarEndpoint:     "http://localhost.direct",
		OscarClusterID:    "local",
		OscarVerifySSL:    "true",
		OscarAuthUser:     "oscar",
		OscarAuthPassword: "e2e-secret-password",
		RoutingMode:       "composite_score",
		WeightKV:          "2",
		WeightWaiting:     "0.75",
		WeightRunning:     "0.25",
		MetricsTimeoutSec: "2",
		MetricsMaxAgeSec:  "12",
		KVCacheThreshold:  "0.8",
		QueueThreshold:    "5",
		WorkerWaitTimeout: "30",
	})
	if err != nil {
		t.Fatalf("DeployEPP failed: %v", err)
	}
	if len(applied) < 2 || !strings.Contains(applied[0], "name: oscar-inferencemesh-epp-oscar-auth") {
		t.Fatalf("expected Secret applied first via stdin, got %d manifests", len(applied))
	}
	eppYAML := applied[1]
	for _, want := range []string{
		`value: "http://oscar.oscar.svc.cluster.local:8080"`,
		`name: EPP_WEIGHT_KV`,
		`value: "2"`,
		`name: oscar-inferencemesh-epp-oscar-auth`,
	} {
		if !strings.Contains(eppYAML, want) {
			t.Fatalf("missing %q in rendered EPP manifest", want)
		}
	}
	for _, forbidden := range []string{"EPP_MIN_REPLICAS", "EPP_MAX_REPLICAS", "EPP_MODEL_NAME"} {
		if strings.Contains(eppYAML, forbidden) {
			t.Fatalf("did not expect %q in rendered EPP manifest", forbidden)
		}
	}
	for _, wantRBAC := range []string{
		`apiGroups: ["aigateway.envoyproxy.io"]`,
		`resources: ["aigatewayroutes"]`,
		`apiGroups: ["inference.networking.k8s.io"]`,
		`resources: ["inferencepools"]`,
		`apiGroups: ["serving.kserve.io"]`,
		`resources: ["llminferenceservices"]`,
		`verbs: ["get", "patch"]`,
	} {
		if !strings.Contains(eppYAML, wantRBAC) {
			t.Fatalf("missing RBAC %q in rendered EPP manifest", wantRBAC)
		}
	}
	if idx := strings.Index(eppYAML, `resources: ["llminferenceservices"]`); idx >= 0 {
		snippet := eppYAML[idx:]
		if end := strings.Index(snippet, "\n  - "); end >= 0 {
			snippet = snippet[:end]
		}
		if strings.Contains(snippet, "delete") || strings.Contains(snippet, "create") {
			t.Fatalf("llminferenceservices RBAC rule must not grant create/delete:\n%s", snippet)
		}
	}
	for _, cmdLine := range cmds {
		if strings.Contains(cmdLine, "e2e-secret-password") {
			t.Fatalf("credential leaked into CLI args: %s", cmdLine)
		}
	}

	// 2. ConnectModelRoute & DisconnectModelRoute manage InferencePool + AIGatewayRoute.
	if err := deployer.ConnectModelRoute(context.Background(), k8s.ModelRouteOptions{
		Namespace:         "oscar-svc",
		ModelName:         "qwen2-5-05b-instruct",
		GatewayName:       "envoy-ai-gateway",
		TargetBackendPort: 8000,
		EPPGRPCPort:       9002,
	}); err != nil {
		t.Fatalf("ConnectModelRoute failed: %v", err)
	}
	if err := deployer.DisconnectModelRoute(context.Background(), k8s.ModelRouteOptions{
		Namespace: "oscar-svc",
		ModelName: "qwen2-5-05b-instruct",
	}); err != nil {
		t.Fatalf("DisconnectModelRoute failed: %v", err)
	}

	// 3. RemoveEPP deletes Deployment, Service, Secret, RBAC, and ServiceAccount.
	if err := deployer.RemoveEPP(context.Background(), k8s.EPPDeployOptions{Namespace: "oscar-svc"}); err != nil {
		t.Fatalf("RemoveEPP failed: %v", err)
	}
	joined := strings.Join(cmds, "\n")
	if !strings.Contains(joined, "delete secret oscar-inferencemesh-epp-oscar-auth") {
		t.Fatalf("expected RemoveEPP to delete OSCAR auth Secret")
	}
}
