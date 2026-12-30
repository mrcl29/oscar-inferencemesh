package main

import (
	"context"
	"flag"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/oscar"
)

func setupIsolatedCLIConfig(t *testing.T, cfg *config.FileConfig) string {
	t.Helper()
	for _, key := range []string{
		"OSCAR_AUTH_USER",
		"OSCAR_AUTH_PASSWORD",
		"OSCAR_AUTH_TOKEN",
		"OSCAR_VERIFY_SSL",
		"OSCAR_ENDPOINT",
		"OSCAR_CLUSTER_ID",
	} {
		t.Setenv(key, "")
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("OSCAR_IM_CONFIG", path)
	if err := config.SaveFileConfig(path, cfg); err != nil {
		t.Fatalf("SaveFileConfig: %v", err)
	}
	return path
}

func TestBuildCLISettings(t *testing.T) {
	baseCfg := func() *config.FileConfig {
		cfg := config.DefaultFileConfig()
		cfg.CurrentCluster = "local"
		cfg.Clusters = map[string]config.ClusterConfig{
			"local": {
				Endpoint:     "http://localhost.direct",
				AuthUser:     "local-user",
				AuthPassword: "local-password",
				AuthToken:    "local-token",
				SSLVerify:    true,
			},
			"remote": {
				Endpoint:     "https://remote.example",
				AuthUser:     "remote-user",
				AuthPassword: "remote-password",
				AuthToken:    "remote-token",
				SSLVerify:    false,
			},
		}
		return cfg
	}

	tests := []struct {
		name          string
		env           map[string]string
		endpoint      string
		clusterID     string
		modelName     string
		namespace     string
		backendPort   int
		wantEndpoint  string
		wantClusterID string
		wantModel     string
		wantNamespace string
		wantPort      int
		wantUser      string
		wantPassword  string
		wantToken     string
		wantVerifySSL bool
	}{
		{
			name:          "preserves active cluster auth and tls when cli overrides routing fields",
			endpoint:      "https://override.example",
			clusterID:     "local",
			modelName:     "custom-model",
			namespace:     "custom-ns",
			backendPort:   9000,
			wantEndpoint:  "https://override.example",
			wantClusterID: "local",
			wantModel:     "custom-model",
			wantNamespace: "custom-ns",
			wantPort:      9000,
			wantUser:      "local-user",
			wantPassword:  "local-password",
			wantToken:     "local-token",
			wantVerifySSL: true,
		},
		{
			name: "environment variables override active cluster config",
			env: map[string]string{
				"OSCAR_AUTH_USER":     "env-user",
				"OSCAR_AUTH_PASSWORD": "env-password",
				"OSCAR_AUTH_TOKEN":    "env-token",
				"OSCAR_VERIFY_SSL":    "false",
			},
			clusterID:     "local",
			wantEndpoint:  "http://localhost.direct",
			wantClusterID: "local",
			wantModel:     "qwen2-5-05b-instruct",
			wantNamespace: "oscar-svc",
			wantPort:      8000,
			wantUser:      "env-user",
			wantPassword:  "env-password",
			wantToken:     "env-token",
			wantVerifySSL: false,
		},
		{
			name:          "non-active cluster loads its own auth and tls settings",
			clusterID:     "remote",
			wantEndpoint:  "https://remote.example",
			wantClusterID: "remote",
			wantModel:     "qwen2-5-05b-instruct",
			wantNamespace: "oscar-svc",
			wantPort:      8000,
			wantUser:      "remote-user",
			wantPassword:  "remote-password",
			wantToken:     "remote-token",
			wantVerifySSL: false,
		},
		{
			name: "env vars override non-active cluster auth and tls settings",
			env: map[string]string{
				"OSCAR_AUTH_USER":     "env-remote-user",
				"OSCAR_AUTH_PASSWORD": "env-remote-password",
				"OSCAR_AUTH_TOKEN":    "env-remote-token",
				"OSCAR_VERIFY_SSL":    "true",
			},
			clusterID:     "remote",
			endpoint:      "https://remote.example",
			wantEndpoint:  "https://remote.example",
			wantClusterID: "remote",
			wantModel:     "qwen2-5-05b-instruct",
			wantNamespace: "oscar-svc",
			wantPort:      8000,
			wantUser:      "env-remote-user",
			wantPassword:  "env-remote-password",
			wantToken:     "env-remote-token",
			wantVerifySSL: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := baseCfg()
			setupIsolatedCLIConfig(t, cfg)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			got := buildCLISettings(cfg, tt.endpoint, tt.clusterID, tt.modelName, tt.namespace, tt.backendPort)
			if got.OscarEndpoint != tt.wantEndpoint {
				t.Errorf("OscarEndpoint = %q, want %q", got.OscarEndpoint, tt.wantEndpoint)
			}
			if got.OscarClusterID != tt.wantClusterID {
				t.Errorf("OscarClusterID = %q, want %q", got.OscarClusterID, tt.wantClusterID)
			}
			if got.ModelName != tt.wantModel {
				t.Errorf("ModelName = %q, want %q", got.ModelName, tt.wantModel)
			}
			if got.Namespace != tt.wantNamespace {
				t.Errorf("Namespace = %q, want %q", got.Namespace, tt.wantNamespace)
			}
			if got.DefaultBackendPort != tt.wantPort {
				t.Errorf("DefaultBackendPort = %d, want %d", got.DefaultBackendPort, tt.wantPort)
			}
			if got.OscarAuthUser != tt.wantUser {
				t.Errorf("OscarAuthUser = %q, want %q", got.OscarAuthUser, tt.wantUser)
			}
			if got.OscarAuthPassword != tt.wantPassword {
				t.Errorf("OscarAuthPassword = %q, want %q", got.OscarAuthPassword, tt.wantPassword)
			}
			if got.OscarAuthToken != tt.wantToken {
				t.Errorf("OscarAuthToken = %q, want %q", got.OscarAuthToken, tt.wantToken)
			}
			if got.OscarVerifySSL != tt.wantVerifySSL {
				t.Errorf("OscarVerifySSL = %v, want %v", got.OscarVerifySSL, tt.wantVerifySSL)
			}
		})
	}
}

func TestBuildCLISettingsAuthenticatesControlPlane(t *testing.T) {
	const wantUser = "oscar"
	const wantPass = "test-secret"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != wantUser || pass != wantPass {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/system/info":
			_, _ = w.Write([]byte(`{"version":"v4.4.0"}`))
		case "/system/services":
			_, _ = w.Write([]byte(`[{"name":"qwen2-5-05b-instruct","cluster_id":"local"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultFileConfig()
	cfg.CurrentCluster = "local"
	cfg.Clusters = map[string]config.ClusterConfig{
		"local": {
			Endpoint:     srv.URL,
			AuthUser:     wantUser,
			AuthPassword: wantPass,
			SSLVerify:    true,
		},
	}
	setupIsolatedCLIConfig(t, cfg)

	settings := buildCLISettings(cfg, srv.URL, "local", "qwen2-5-05b-instruct", "oscar-svc", 8000)
	adapter := oscar.NewControlPlaneAdapter(settings)
	status := adapter.GetClusterInfo(context.Background())

	if !status.Connected {
		t.Fatalf("expected Connected=true, got false (error=%q)", status.Error)
	}
	if status.Error != "" {
		t.Fatalf("expected empty Error, got %q", status.Error)
	}
}

func TestResolveCLIEndpointArg(t *testing.T) {
	cfg := config.DefaultFileConfig()
	cfg.CurrentCluster = "local"
	cfg.Clusters = map[string]config.ClusterConfig{
		"local":  {Endpoint: "http://localhost.direct"},
		"remote": {Endpoint: "https://remote.example"},
	}

	t.Run("clears default endpoint when switching to non-active cluster implicitly", func(t *testing.T) {
		t.Setenv("OSCAR_ENDPOINT", "")
		fs := flag.NewFlagSet("status", flag.ContinueOnError)
		var ep string
		fs.StringVar(&ep, "oscar-endpoint", "http://localhost.direct", "")
		if err := fs.Parse(nil); err != nil {
			t.Fatal(err)
		}
		if got := resolveCLIEndpointArg(fs, ep, "remote", cfg); got != "" {
			t.Fatalf("resolveCLIEndpointArg() = %q, want empty string", got)
		}
	})

	t.Run("preserves explicit --oscar-endpoint flag for non-active cluster", func(t *testing.T) {
		t.Setenv("OSCAR_ENDPOINT", "")
		fs := flag.NewFlagSet("status", flag.ContinueOnError)
		var ep string
		fs.StringVar(&ep, "oscar-endpoint", "http://localhost.direct", "")
		if err := fs.Parse([]string{"--oscar-endpoint", "https://custom.example"}); err != nil {
			t.Fatal(err)
		}
		if got := resolveCLIEndpointArg(fs, ep, "remote", cfg); got != "https://custom.example" {
			t.Fatalf("resolveCLIEndpointArg() = %q, want https://custom.example", got)
		}
	})

	t.Run("preserves OSCAR_ENDPOINT env var for non-active cluster", func(t *testing.T) {
		t.Setenv("OSCAR_ENDPOINT", "https://env.example")
		fs := flag.NewFlagSet("status", flag.ContinueOnError)
		var ep string
		fs.StringVar(&ep, "oscar-endpoint", "https://env.example", "")
		if err := fs.Parse(nil); err != nil {
			t.Fatal(err)
		}
		if got := resolveCLIEndpointArg(fs, ep, "remote", cfg); got != "https://env.example" {
			t.Fatalf("resolveCLIEndpointArg() = %q, want https://env.example", got)
		}
	})
}
