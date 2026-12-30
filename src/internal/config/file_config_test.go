package config_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"gopkg.in/yaml.v3"
)

func TestFileConfigCreateAndLoad(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "inferencemesh", "config.yaml")

	// 1. Initial creation when missing
	cfg, err := config.LoadOrCreateFileConfig(configPath)
	if err != nil {
		t.Fatalf("failed to create initial config: %v", err)
	}

	if cfg.CurrentCluster != "local" {
		t.Fatalf("expected default cluster 'local', got '%s'", cfg.CurrentCluster)
	}
	if cfg.Defaults.Model != "qwen2-5-05b-instruct" {
		t.Fatalf("expected default model 'qwen2-5-05b-instruct', got '%s'", cfg.Defaults.Model)
	}

	// 2. Modify and save
	cfg.Clusters["prod"] = config.ClusterConfig{
		Endpoint:  "https://oscar.prod.org",
		AuthUser:  "admin",
		SSLVerify: true,
	}
	cfg.CurrentCluster = "prod"
	cfg.Defaults.Namespace = "custom-ns"

	if err := config.SaveFileConfig(configPath, cfg); err != nil {
		t.Fatalf("failed to save config: %v", err)
	}

	// 3. Reload from disk
	reloaded, err := config.LoadOrCreateFileConfig(configPath)
	if err != nil {
		t.Fatalf("failed to reload config: %v", err)
	}

	if reloaded.CurrentCluster != "prod" {
		t.Fatalf("expected current cluster 'prod', got '%s'", reloaded.CurrentCluster)
	}
	if reloaded.Clusters["prod"].Endpoint != "https://oscar.prod.org" {
		t.Fatalf("expected endpoint 'https://oscar.prod.org', got '%s'", reloaded.Clusters["prod"].Endpoint)
	}
	if reloaded.Defaults.Namespace != "custom-ns" {
		t.Fatalf("expected namespace 'custom-ns', got '%s'", reloaded.Defaults.Namespace)
	}
}

func TestImportFromOscarCLI(t *testing.T) {
	tempDir := t.TempDir()
	oscarPath := filepath.Join(tempDir, "oscar-config.yaml")

	rawOscarYAML := `
oscar:
  cluster-a:
    endpoint: https://cluster-a.oscar.es
    auth_user: user-a
    auth_password: secret-password
    ssl_verify: true
  cluster-b:
    endpoint: http://cluster-b.oscar.es
    ssl_verify: false
default: cluster-a
`
	if err := os.WriteFile(oscarPath, []byte(rawOscarYAML), 0600); err != nil {
		t.Fatalf("failed to write mock oscar config: %v", err)
	}

	cfg := config.DefaultFileConfig()
	if err := cfg.ImportFromOscarCLI(oscarPath); err != nil {
		t.Fatalf("failed to import oscar-cli config: %v", err)
	}

	if cfg.CurrentCluster != "cluster-a" {
		t.Fatalf("expected current cluster 'cluster-a', got '%s'", cfg.CurrentCluster)
	}
	if cfg.Clusters["cluster-a"].Endpoint != "https://cluster-a.oscar.es" {
		t.Fatalf("unexpected cluster-a endpoint: %s", cfg.Clusters["cluster-a"].Endpoint)
	}
	if cfg.Clusters["cluster-b"].Endpoint != "http://cluster-b.oscar.es" {
		t.Fatalf("unexpected cluster-b endpoint: %s", cfg.Clusters["cluster-b"].Endpoint)
	}
}

func TestLoadFileConfigIfExists_DoesNotCreateMissingFile(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "nonexistent", "config.yaml")

	cfg, err := config.LoadFileConfigIfExists(missingDir)
	if err != nil {
		t.Fatalf("expected nil error for missing file, got: %v", err)
	}
	if cfg != nil {
		t.Fatalf("expected nil config for missing file, got: %+v", cfg)
	}
	if _, statErr := os.Stat(filepath.Dir(missingDir)); !os.IsNotExist(statErr) {
		t.Fatalf("expected parent directory not to be created, stat err = %v", statErr)
	}
}

func TestClusterConfigJSONRedactsSecrets(t *testing.T) {
	cl := config.ClusterConfig{
		Endpoint:     "https://oscar.example.com",
		AuthUser:     "admin",
		AuthPassword: "super-secret-password",
		AuthToken:    "super-secret-token",
		KubeToken:    "super-secret-kube-token",
		SSLVerify:    true,
	}

	rawJSON, err := json.Marshal(cl)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	jsonText := string(rawJSON)
	for _, secret := range []string{"super-secret-password", "super-secret-token", "super-secret-kube-token", "auth_password", "auth_token", "kube_token"} {
		if strings.Contains(jsonText, secret) {
			t.Fatalf("JSON output leaked %q: %s", secret, jsonText)
		}
	}

	rawYAML, err := yaml.Marshal(cl)
	if err != nil {
		t.Fatalf("yaml.Marshal failed: %v", err)
	}
	yamlText := string(rawYAML)
	for _, secret := range []string{"super-secret-password", "super-secret-token"} {
		if !strings.Contains(yamlText, secret) {
			t.Fatalf("YAML output should preserve %q: %s", secret, yamlText)
		}
	}
}

func TestGetActiveClusterDeterministicWhenEmpty(t *testing.T) {
	emptyCfg := &config.FileConfig{Clusters: map[string]config.ClusterConfig{}}
	if name, _, ok := emptyCfg.GetActiveCluster(); ok || name != "" {
		t.Fatalf("expected empty map to return ok=false, got name=%q ok=%v", name, ok)
	}

	cfg := &config.FileConfig{
		CurrentCluster: "",
		Clusters: map[string]config.ClusterConfig{
			"zeta":  {Endpoint: "https://zeta.example"},
			"alpha": {Endpoint: "https://alpha.example"},
			"mid":   {Endpoint: "https://mid.example"},
		},
	}
	for i := 0; i < 20; i++ {
		name, cl, ok := cfg.GetActiveCluster()
		if !ok || name != "alpha" || cl.Endpoint != "https://alpha.example" {
			t.Fatalf("iteration %d: expected alpha, got name=%q endpoint=%q ok=%v", i, name, cl.Endpoint, ok)
		}
	}
}
