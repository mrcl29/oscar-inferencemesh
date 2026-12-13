package config_test

import (
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
)

func validBaseSettings() config.Settings {
	return config.Settings{
		HTTPHost:                  "0.0.0.0",
		HTTPPort:                  9091,
		GRPCExtProcPort:           9002,
		ModelName:                 "qwen2-5-05b-instruct",
		Namespace:                 "oscar-svc",
		DefaultBackendFQDN:        "qwen2-5-05b-instruct-kserve-workload-svc.oscar-svc.svc.cluster.local",
		DefaultBackendPort:        8000,
		RoutingMode:               "composite_score",
		MetricsScrapeTimeout:      1500 * time.Millisecond,
		MetricsMaxAge:             10 * time.Second,
		WorkerWaitTimeout:         30 * time.Second,
		OscarEndpoint:             "https://localhost.direct",
		OscarClusterID:            "local",
		KVCacheUpscaleThreshold:   0.80,
		WaitingQueueUpscaleThresh: 5,
		MinReplicas:               1,
		MaxReplicas:               4,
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
			name: "valid_scale_to_zero_min_replicas",
			mutate: func(s *config.Settings) {
				s.MinReplicas = 0
				s.MaxReplicas = 0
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
			name: "empty_model_name",
			mutate: func(s *config.Settings) {
				s.ModelName = "   "
			},
			wantErr:     true,
			errContains: "model_name",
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
			name: "negative_min_replicas",
			mutate: func(s *config.Settings) {
				s.MinReplicas = -1
			},
			wantErr:     true,
			errContains: "min_replicas",
		},
		{
			name: "min_replicas_exceeds_max_replicas",
			mutate: func(s *config.Settings) {
				s.MinReplicas = 5
				s.MaxReplicas = 4
			},
			wantErr:     true,
			errContains: "max_replicas",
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
	t.Run("preserves_zero_min_replicas_from_file_and_env_overrides", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		cfg := config.DefaultFileConfig()
		zero := 0
		cfg.Defaults.MinReplicas = &zero
		cfg.Defaults.RoutingMode = "least_kv_cache"
		if err := config.SaveFileConfig(path, cfg); err != nil {
			t.Fatal(err)
		}

		t.Setenv("OSCAR_IM_CONFIG", path)
		t.Setenv("EPP_ROUTING_MODE", "least_queue_depth")
		t.Setenv("EPP_KV_CACHE_THRESHOLD", "0.75")
		t.Setenv("EPP_MAX_REPLICAS", "6")

		got := config.FromEnv()
		if err := got.Validate(); err != nil {
			t.Fatalf("expected valid settings, got: %v", err)
		}
		if got.MinReplicas != 0 {
			t.Fatalf("MinReplicas = %d, want 0", got.MinReplicas)
		}
		if got.RoutingMode != "least_queue_depth" {
			t.Fatalf("RoutingMode = %q, want least_queue_depth", got.RoutingMode)
		}
		if got.KVCacheUpscaleThreshold != 0.75 {
			t.Fatalf("KVCacheUpscaleThreshold = %v, want 0.75", got.KVCacheUpscaleThreshold)
		}
		if got.MaxReplicas != 6 {
			t.Fatalf("MaxReplicas = %d, want 6", got.MaxReplicas)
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
}
