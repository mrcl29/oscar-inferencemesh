package config_test

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
)

func validBaseSettings() config.Settings {
	return config.Settings{
		HTTPHost:                    "0.0.0.0",
		HTTPPort:                    9091,
		GRPCExtProcPort:             9002,
		ModelName:                   "qwen2-5-05b-instruct",
		Namespace:                   "oscar-svc",
		DefaultBackendFQDN:          "qwen2-5-05b-instruct-kserve-workload-svc.oscar-svc.svc.cluster.local",
		DefaultBackendPort:          8000,
		RoutingMode:                 "composite_score",
		CompositeWeightKV:           1.0,
		CompositeWeightWaiting:      0.5,
		CompositeWeightRunning:      0.1,
		MetricsScrapeTimeout:        1500 * time.Millisecond,
		MetricsMaxAge:               10 * time.Second,
		WorkerWaitTimeout:           30 * time.Second,
		OscarEndpoint:               "https://localhost.direct",
		OscarClusterID:              "local",
		AutoscalerMode:              "active",
		KVCacheUpscaleThreshold:     0.80,
		KVCacheDownscaleThreshold:   0.30,
		WaitingQueueUpscaleThresh:   5,
		WaitingQueueDownscaleThresh: 0,
		ScaleUpCooldown:             30 * time.Second,
		ScaleDownCooldown:           120 * time.Second,
		ReconcileInterval:           10 * time.Second,
	}
}

func TestSettingsValidate(t *testing.T) {
	tests := []struct {
		name        string
		mutate      func(*config.Settings)
		wantErr     bool
		errContains string
	}{
		{
			name:   "valid_defaults",
			mutate: func(s *config.Settings) {},
		},
		{
			name: "valid_zero_wait_timeout_and_edge_thresholds",
			mutate: func(s *config.Settings) {
				s.WorkerWaitTimeout = 0
				s.KVCacheUpscaleThreshold = 1.0
				s.WaitingQueueUpscaleThresh = 0
			},
		},
		{
			name: "invalid_http_port_zero",
			mutate: func(s *config.Settings) {
				s.HTTPPort = 0
			},
			wantErr:     true,
			errContains: "http_port",
		},
		{
			name: "invalid_http_port_above_max",
			mutate: func(s *config.Settings) {
				s.HTTPPort = 65536
			},
			wantErr:     true,
			errContains: "http_port",
		},
		{
			name: "invalid_grpc_port_zero",
			mutate: func(s *config.Settings) {
				s.GRPCExtProcPort = 0
			},
			wantErr:     true,
			errContains: "grpc_ext_proc_port",
		},
		{
			name: "http_and_grpc_ports_collide",
			mutate: func(s *config.Settings) {
				s.HTTPPort = 9002
				s.GRPCExtProcPort = 9002
			},
			wantErr:     true,
			errContains: "must differ",
		},
		{
			name: "invalid_default_backend_port",
			mutate: func(s *config.Settings) {
				s.DefaultBackendPort = 70000
			},
			wantErr:     true,
			errContains: "default_backend_port",
		},
		{
			name: "empty_model_name_allowed_for_dynamic_discovery",
			mutate: func(s *config.Settings) {
				s.ModelName = "   "
			},
			wantErr: false,
		},
		{
			name: "empty_namespace",
			mutate: func(s *config.Settings) {
				s.Namespace = ""
			},
			wantErr:     true,
			errContains: "namespace",
		},
		{
			name: "invalid_routing_mode",
			mutate: func(s *config.Settings) {
				s.RoutingMode = "random_invalid"
			},
			wantErr:     true,
			errContains: "routing_mode",
		},
		{
			name: "non_positive_scrape_timeout",
			mutate: func(s *config.Settings) {
				s.MetricsScrapeTimeout = 0
			},
			wantErr:     true,
			errContains: "metrics_scrape_timeout",
		},
		{
			name: "non_positive_metrics_max_age",
			mutate: func(s *config.Settings) {
				s.MetricsMaxAge = -time.Second
			},
			wantErr:     true,
			errContains: "metrics_max_age",
		},
		{
			name: "negative_worker_wait_timeout",
			mutate: func(s *config.Settings) {
				s.WorkerWaitTimeout = -time.Second
			},
			wantErr:     true,
			errContains: "worker_wait_timeout",
		},
		{
			name: "kv_threshold_zero",
			mutate: func(s *config.Settings) {
				s.KVCacheUpscaleThreshold = 0
			},
			wantErr:     true,
			errContains: "kv_cache_upscale_threshold",
		},
		{
			name: "kv_threshold_negative",
			mutate: func(s *config.Settings) {
				s.KVCacheUpscaleThreshold = -0.1
			},
			wantErr:     true,
			errContains: "kv_cache_upscale_threshold",
		},
		{
			name: "kv_threshold_above_one",
			mutate: func(s *config.Settings) {
				s.KVCacheUpscaleThreshold = 1.1
			},
			wantErr:     true,
			errContains: "kv_cache_upscale_threshold",
		},
		{
			name: "kv_threshold_nan",
			mutate: func(s *config.Settings) {
				s.KVCacheUpscaleThreshold = math.NaN()
			},
			wantErr:     true,
			errContains: "kv_cache_upscale_threshold",
		},
		{
			name: "kv_threshold_inf",
			mutate: func(s *config.Settings) {
				s.KVCacheUpscaleThreshold = math.Inf(1)
			},
			wantErr:     true,
			errContains: "kv_cache_upscale_threshold",
		},
		{
			name: "negative_waiting_queue_threshold",
			mutate: func(s *config.Settings) {
				s.WaitingQueueUpscaleThresh = -1
			},
			wantErr:     true,
			errContains: "waiting_queue_upscale_threshold",
		},
		{
			name: "custom_composite_weights_with_zero_component",
			mutate: func(s *config.Settings) {
				s.CompositeWeightKV = 2.0
				s.CompositeWeightWaiting = 0.0
				s.CompositeWeightRunning = 0.25
			},
		},
		{
			name: "negative_composite_weight_rejected",
			mutate: func(s *config.Settings) {
				s.CompositeWeightKV = -0.1
			},
			wantErr:     true,
			errContains: "composite_weight_kv",
		},
		{
			name: "nan_composite_weight_rejected",
			mutate: func(s *config.Settings) {
				s.CompositeWeightWaiting = math.NaN()
			},
			wantErr:     true,
			errContains: "composite_weight_waiting",
		},
		{
			name: "inf_composite_weight_rejected",
			mutate: func(s *config.Settings) {
				s.CompositeWeightRunning = math.Inf(1)
			},
			wantErr:     true,
			errContains: "composite_weight_running",
		},
		{
			name: "all_zero_composite_weights_rejected_in_composite_mode",
			mutate: func(s *config.Settings) {
				s.RoutingMode = "composite_score"
				s.CompositeWeightKV = 0
				s.CompositeWeightWaiting = 0
				s.CompositeWeightRunning = 0
			},
			wantErr:     true,
			errContains: "composite_weight",
		},
		{
			name: "all_zero_composite_weights_allowed_outside_composite_mode",
			mutate: func(s *config.Settings) {
				s.RoutingMode = "least_kv_cache"
				s.CompositeWeightKV = 0
				s.CompositeWeightWaiting = 0
				s.CompositeWeightRunning = 0
			},
		},
		{
			name: "invalid_autoscaler_mode_rejected",
			mutate: func(s *config.Settings) {
				s.AutoscalerMode = "magic"
			},
			wantErr:     true,
			errContains: "autoscaler_mode",
		},
		{
			name: "kv_downscale_ge_upscale_rejected",
			mutate: func(s *config.Settings) {
				s.KVCacheDownscaleThreshold = 0.80
			},
			wantErr:     true,
			errContains: "kv_cache_downscale_threshold",
		},
		{
			name: "queue_downscale_gt_upscale_rejected",
			mutate: func(s *config.Settings) {
				s.WaitingQueueDownscaleThresh = 6
			},
			wantErr:     true,
			errContains: "waiting_queue_downscale_threshold",
		},
		{
			name: "queue_downscale_eq_upscale_rejected_when_enabled",
			mutate: func(s *config.Settings) {
				s.WaitingQueueUpscaleThresh = 5
				s.WaitingQueueDownscaleThresh = 5
			},
			wantErr:     true,
			errContains: "waiting_queue_downscale_threshold",
		},
		{
			name: "queue_downscale_nonzero_rejected_when_upscale_zero",
			mutate: func(s *config.Settings) {
				s.WaitingQueueUpscaleThresh = 0
				s.WaitingQueueDownscaleThresh = 1
			},
			wantErr:     true,
			errContains: "waiting_queue_downscale_threshold",
		},
		{
			name: "non_positive_reconcile_interval_rejected",
			mutate: func(s *config.Settings) {
				s.ReconcileInterval = 0
			},
			wantErr:     true,
			errContains: "reconcile_interval",
		},
		{
			name: "negative_cooldown_rejected",
			mutate: func(s *config.Settings) {
				s.ScaleDownCooldown = -time.Second
			},
			wantErr:     true,
			errContains: "scale_down_cooldown",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := validBaseSettings()
			tt.mutate(&s)
			err := s.Validate()
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected validation error, got nil")
				}
				if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Fatalf("expected error containing %q, got %v", tt.errContains, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected validation error: %v", err)
			}
		})
	}
}

func TestFromEnv_ValidationAndFileOverlay(t *testing.T) {
	t.Run("ignores_legacy_replica_bounds_in_file_and_applies_env_overrides", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		legacyYAML := "current_cluster: local\nclusters:\n  local:\n    endpoint: https://localhost.direct\ndefaults:\n  model: qwen2-5-05b-instruct\n  namespace: oscar-svc\n  http_port: 9091\n  grpc_port: 9002\n  worker_wait_timeout_sec: 30\n  routing_mode: least_kv_cache\n  min_replicas: 0\n  max_replicas: 8\n"
		if err := os.WriteFile(path, []byte(legacyYAML), 0o600); err != nil {
			t.Fatal(err)
		}

		t.Setenv("OSCAR_IM_CONFIG", path)
		t.Setenv("EPP_ROUTING_MODE", "least_queue_depth")
		t.Setenv("EPP_KV_CACHE_THRESHOLD", "0.75")

		got := config.FromEnv()
		if err := got.Validate(); err != nil {
			t.Fatalf("expected valid settings with legacy YAML keys, got: %v", err)
		}
		if got.RoutingMode != "least_queue_depth" {
			t.Fatalf("RoutingMode = %q, want least_queue_depth", got.RoutingMode)
		}
		if got.KVCacheUpscaleThreshold != 0.75 {
			t.Fatalf("KVCacheUpscaleThreshold = %v, want 0.75", got.KVCacheUpscaleThreshold)
		}
	})

	t.Run("rejects_setting_min_or_max_replicas_via_cli_config", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		t.Setenv("OSCAR_IM_CONFIG", path)
		for _, key := range []string{"min_replicas", "max_replicas"} {
			var out bytes.Buffer
			err := config.RunConfigCommand([]string{"set", key, "2"}, strings.NewReader(""), &out)
			if err == nil || !strings.Contains(err.Error(), "OSCAR") {
				t.Fatalf("expected config set %s to reject with OSCAR source-of-truth error, got %v", key, err)
			}
		}
	})

	t.Run("nan_or_inf_env_values_fail_validate", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := config.SaveFileConfig(path, config.DefaultFileConfig()); err != nil {
			t.Fatal(err)
		}

		t.Setenv("OSCAR_IM_CONFIG", path)
		t.Setenv("EPP_METRICS_TIMEOUT_SEC", "NaN")
		if err := config.FromEnv().Validate(); err == nil {
			t.Fatal("expected NaN scrape timeout to fail validation")
		}

		t.Setenv("EPP_METRICS_TIMEOUT_SEC", "+Inf")
		if err := config.FromEnv().Validate(); err == nil {
			t.Fatal("expected +Inf scrape timeout to fail validation")
		}
	})

	t.Run("preserves_zero_weight_from_file_and_env_overrides", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		cfg := config.DefaultFileConfig()
		zero := 0.0
		cfg.Defaults.CompositeWeightRunning = &zero
		if err := config.SaveFileConfig(path, cfg); err != nil {
			t.Fatal(err)
		}

		t.Setenv("OSCAR_IM_CONFIG", path)
		t.Setenv("EPP_WEIGHT_KV", "2.5")
		t.Setenv("EPP_WEIGHT_WAITING", "1.25")

		got := config.FromEnv()
		if err := got.Validate(); err != nil {
			t.Fatalf("expected valid settings, got: %v", err)
		}
		if got.CompositeWeightKV != 2.5 {
			t.Fatalf("CompositeWeightKV = %v, want 2.5", got.CompositeWeightKV)
		}
		if got.CompositeWeightWaiting != 1.25 {
			t.Fatalf("CompositeWeightWaiting = %v, want 1.25", got.CompositeWeightWaiting)
		}
		if got.CompositeWeightRunning != 0 {
			t.Fatalf("CompositeWeightRunning = %v, want 0", got.CompositeWeightRunning)
		}
	})

	t.Run("loads_oscar_auth_from_file_env_override_and_redacts_json", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		cfg := config.DefaultFileConfig()
		cfg.Clusters["local"] = config.ClusterConfig{
			Endpoint:     "http://localhost.direct",
			AuthUser:     "file-user",
			AuthPassword: "file-password-secret",
			AuthToken:    "file-token-secret",
			SSLVerify:    true,
		}
		if err := config.SaveFileConfig(path, cfg); err != nil {
			t.Fatal(err)
		}

		t.Setenv("OSCAR_IM_CONFIG", path)
		t.Setenv("OSCAR_AUTH_PASSWORD", "env-password-secret")

		got := config.FromEnv()
		if got.OscarAuthUser != "file-user" {
			t.Fatalf("OscarAuthUser = %q, want file-user", got.OscarAuthUser)
		}
		if got.OscarAuthPassword != "env-password-secret" {
			t.Fatalf("OscarAuthPassword = %q, want env-password-secret", got.OscarAuthPassword)
		}
		if got.OscarAuthToken != "file-token-secret" {
			t.Fatalf("OscarAuthToken = %q, want file-token-secret", got.OscarAuthToken)
		}

		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("json.Marshal failed: %v", err)
		}
		text := string(encoded)
		for _, forbidden := range []string{
			"file-user",
			"file-password-secret",
			"env-password-secret",
			"file-token-secret",
			"oscar_auth_user",
			"oscar_auth_password",
			"oscar_auth_token",
		} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("marshaled Settings leaked %q: %s", forbidden, text)
			}
		}
	})
}

func TestNormalizeInClusterOscarEndpoint(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"", config.DefaultInClusterOscarEndpoint},
		{"http://localhost.direct", config.DefaultInClusterOscarEndpoint},
		{"https://localhost.direct/", config.DefaultInClusterOscarEndpoint},
		{"http://127.0.0.1:8080", config.DefaultInClusterOscarEndpoint},
		{"http://localhost:8080", config.DefaultInClusterOscarEndpoint},
		{"https://oscar.prod.example.com:8443/", "https://oscar.prod.example.com:8443"},
	}
	for _, tt := range tests {
		if got := config.NormalizeInClusterOscarEndpoint(tt.input); got != tt.want {
			t.Errorf("NormalizeInClusterOscarEndpoint(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestSettingsValidate_FederatedClusters(t *testing.T) {
	tests := []struct {
		name        string
		clusters    []config.FederatedClusterConfig
		wantErr     bool
		errContains string
	}{
		{
			name: "valid_local_and_remote_api_and_kubeconfig_and_pod_ip",
			clusters: []config.FederatedClusterConfig{
				{ClusterID: "local", Local: true},
				{
					ClusterID:       "edge-api",
					Namespace:       "oscar-svc",
					KubeAPIServer:   "https://edge.example.com:6443",
					KubeTokenFile:   "/var/secrets/edge-token",
					KubeCAFile:      "/var/secrets/edge-ca.crt",
					RoutableAddress: "203.0.113.10",
					RoutablePort:    8000,
				},
				{
					ClusterID:       "edge-kubeconfig",
					KubeconfigPath:  "/etc/kube/edge.yaml",
					KubeContext:     "edge-ctx",
					RoutableAddress: "pod_ip",
				},
			},
		},
		{
			name:        "empty_cluster_id_rejected",
			clusters:    []config.FederatedClusterConfig{{ClusterID: "   ", Local: true}},
			wantErr:     true,
			errContains: "cluster_id must not be empty",
		},
		{
			name: "duplicate_cluster_id_rejected",
			clusters: []config.FederatedClusterConfig{
				{ClusterID: "c1", Local: true},
				{ClusterID: "c1", Local: true},
			},
			wantErr:     true,
			errContains: "duplicate cluster_id",
		},
		{
			name: "out_of_range_routable_port_rejected",
			clusters: []config.FederatedClusterConfig{
				{ClusterID: "c1", Local: true, RoutablePort: 70000},
			},
			wantErr:     true,
			errContains: "routable_port",
		},
		{
			name: "remote_missing_k8s_access_rejected",
			clusters: []config.FederatedClusterConfig{
				{ClusterID: "remote", RoutableAddress: "203.0.113.10"},
			},
			wantErr:     true,
			errContains: "explicit Kubernetes access",
		},
		{
			name: "remote_non_https_api_server_rejected",
			clusters: []config.FederatedClusterConfig{
				{
					ClusterID:       "remote",
					KubeAPIServer:   "http://edge.example.com:6443",
					KubeToken:       "tok",
					KubeCAFile:      "/etc/ca.crt",
					RoutableAddress: "203.0.113.10",
				},
			},
			wantErr:     true,
			errContains: "https://",
		},
		{
			name: "remote_api_server_missing_token_rejected",
			clusters: []config.FederatedClusterConfig{
				{
					ClusterID:       "remote",
					KubeAPIServer:   "https://edge.example.com:6443",
					KubeCAFile:      "/etc/ca.crt",
					RoutableAddress: "203.0.113.10",
				},
			},
			wantErr:     true,
			errContains: "kube_token",
		},
		{
			name: "remote_api_server_missing_ca_rejected",
			clusters: []config.FederatedClusterConfig{
				{
					ClusterID:       "remote",
					KubeAPIServer:   "https://edge.example.com:6443",
					KubeToken:       "tok",
					RoutableAddress: "203.0.113.10",
				},
			},
			wantErr:     true,
			errContains: "kube_ca_file",
		},
		{
			name: "remote_missing_routable_address_rejected",
			clusters: []config.FederatedClusterConfig{
				{
					ClusterID:     "remote",
					KubeAPIServer: "https://edge.example.com:6443",
					KubeToken:     "tok",
					KubeCAFile:    "/etc/ca.crt",
				},
			},
			wantErr:     true,
			errContains: "routable_address",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := validBaseSettings()
			s.FederatedClusters = tt.clusters
			err := s.Validate()
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Fatalf("expected error containing %q, got %v", tt.errContains, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestFromEnv_FederatedClustersParsingAndRedaction(t *testing.T) {
	t.Run("redacts_kube_token_in_json", func(t *testing.T) {
		s := validBaseSettings()
		s.FederatedClusters = []config.FederatedClusterConfig{
			{
				ClusterID:       "remote-a",
				KubeAPIServer:   "https://a.example.com:6443",
				KubeToken:       "super-secret-kube-token",
				KubeCAFile:      "/etc/ca.crt",
				RoutableAddress: "203.0.113.2",
			},
		}
		encoded, err := json.Marshal(s)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		if strings.Contains(string(encoded), "super-secret-kube-token") || strings.Contains(string(encoded), "kube_token") {
			t.Fatalf("Settings JSON leaked kube token: %s", string(encoded))
		}
	})

	t.Run("malformed_json_env_fails_validate", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		if err := config.SaveFileConfig(cfgPath, config.DefaultFileConfig()); err != nil {
			t.Fatal(err)
		}
		t.Setenv("OSCAR_IM_CONFIG", cfgPath)
		t.Setenv("EPP_FEDERATED_CLUSTERS_JSON", "{not-an-array")
		if err := config.FromEnv().Validate(); err == nil {
			t.Fatal("expected malformed EPP_FEDERATED_CLUSTERS_JSON to fail Validate()")
		}
	})

	t.Run("unreadable_file_env_fails_validate", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		if err := config.SaveFileConfig(cfgPath, config.DefaultFileConfig()); err != nil {
			t.Fatal(err)
		}
		t.Setenv("OSCAR_IM_CONFIG", cfgPath)
		t.Setenv("EPP_FEDERATED_CLUSTERS_FILE", filepath.Join(t.TempDir(), "does-not-exist.yaml"))
		if err := config.FromEnv().Validate(); err == nil {
			t.Fatal("expected unreadable EPP_FEDERATED_CLUSTERS_FILE to fail Validate()")
		}
	})
}

func TestFromEnv_ReadOnlyAndLeaderElection(t *testing.T) {
	t.Run("does_not_create_missing_config_file", func(t *testing.T) {
		xdg := filepath.Join(t.TempDir(), "readonly-xdg")
		t.Setenv("OSCAR_IM_CONFIG", "")
		t.Setenv("INFERENCEMESH_CONFIG", "")
		t.Setenv("XDG_CONFIG_HOME", xdg)

		s := config.FromEnv()
		if !s.LeaderElectionEnabled {
			t.Fatal("expected LeaderElectionEnabled to default to true")
		}
		if s.LeaderElectionLeaseName != "oscar-inferencemesh-epp-leader" {
			t.Fatalf("unexpected default lease name: %q", s.LeaderElectionLeaseName)
		}
		if _, err := os.Stat(xdg); !os.IsNotExist(err) {
			t.Fatalf("FromEnv must not create XDG_CONFIG_HOME directory, stat err = %v", err)
		}
	})

	t.Run("parses_leader_election_false_and_validates_empty_lease_name", func(t *testing.T) {
		t.Setenv("EPP_LEADER_ELECTION", "false")
		if s := config.FromEnv(); s.LeaderElectionEnabled {
			t.Fatal("expected LeaderElectionEnabled=false when EPP_LEADER_ELECTION=false")
		}

		invalid := validBaseSettings()
		invalid.LeaderElectionEnabled = true
		invalid.LeaderElectionLeaseName = "   "
		if err := invalid.Validate(); err == nil {
			t.Fatal("expected Validate() error for empty leader_election_lease_name when enabled")
		}
	})
}

func TestFromEnv_EnvBoolOrDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := config.SaveFileConfig(path, config.DefaultFileConfig()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OSCAR_IM_CONFIG", path)

	tests := []struct {
		raw  string
		want bool
	}{
		{"TRUE", true},
		{" true ", true},
		{"1", true},
		{"false", false},
		{" FALSE ", false},
		{"0", false},
		{"not-a-bool", true}, // fallback for EPP_LEADER_ELECTION is true
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			t.Setenv("EPP_LEADER_ELECTION", tt.raw)
			if got := config.FromEnv().LeaderElectionEnabled; got != tt.want {
				t.Fatalf("EPP_LEADER_ELECTION=%q -> %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestFromEnv_MalformedConfigYAMLFailsValidate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("current_cluster: [\n\tinvalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OSCAR_IM_CONFIG", path)

	err := config.FromEnv().Validate()
	if err == nil || !strings.Contains(err.Error(), "malformed configuration YAML") {
		t.Fatalf("expected malformed config YAML error from Validate(), got %v", err)
	}
}

func TestFromEnv_FederatedLocalDetectionWithEmptyCurrentCluster(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := config.DefaultFileConfig()
	cfg.CurrentCluster = ""
	cfg.Clusters = map[string]config.ClusterConfig{
		"alpha": {Endpoint: "https://alpha.local"},
		"zeta": {
			Endpoint:        "https://zeta.remote",
			KubeAPIServer:   "https://zeta.example:6443",
			KubeToken:       "tok",
			KubeCAFile:      "/etc/ca.crt",
			RoutableAddress: "203.0.113.10",
		},
	}
	cfg.Defaults.FederatedClusters = []string{"alpha", "zeta"}
	if err := config.SaveFileConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OSCAR_IM_CONFIG", path)
	t.Setenv("OSCAR_CLUSTER_ID", "")

	got := config.FromEnv()
	if err := got.Validate(); err != nil {
		t.Fatalf("expected valid federated config when CurrentCluster is empty, got: %v", err)
	}
	if len(got.FederatedClusters) != 2 || !got.FederatedClusters[0].Local || got.FederatedClusters[1].Local {
		t.Fatalf("unexpected Local flags on FederatedClusters: %+v", got.FederatedClusters)
	}
}
