// Package config implements persistent file configuration for OSCAR InferenceMesh.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"gopkg.in/yaml.v3"
)

// ClusterConfig holds connection and authentication details for an OSCAR cluster.
type ClusterConfig struct {
	Endpoint       string `yaml:"endpoint" json:"endpoint"`
	AuthUser       string `yaml:"auth_user,omitempty" json:"auth_user,omitempty"`
	AuthPassword   string `yaml:"auth_password,omitempty" json:"-"`
	AuthToken      string `yaml:"auth_token,omitempty" json:"-"`
	SSLVerify      bool   `yaml:"ssl_verify" json:"ssl_verify"`
	KubeAPIServer  string `yaml:"kube_api_server,omitempty" json:"kube_api_server,omitempty"`
	KubeContext    string `yaml:"kube_context,omitempty" json:"kube_context,omitempty"`
	KubeconfigPath string `yaml:"kubeconfig_path,omitempty" json:"kubeconfig_path,omitempty"`
	// KubeToken is omitted from JSON output to avoid leaking bearer tokens.
	KubeToken       string `yaml:"kube_token,omitempty" json:"-"`
	KubeTokenFile   string `yaml:"kube_token_file,omitempty" json:"kube_token_file,omitempty"`
	KubeCAFile      string `yaml:"kube_ca_file,omitempty" json:"kube_ca_file,omitempty"`
	Namespace       string `yaml:"namespace,omitempty" json:"namespace,omitempty"`
	RoutableAddress string `yaml:"routable_address,omitempty" json:"routable_address,omitempty"`
	RoutablePort    int    `yaml:"routable_port,omitempty" json:"routable_port,omitempty"`
}

// DefaultsConfig defines default parameters for EPP runtime and CLI initialization.
// Optional numeric fields use pointers so an explicit zero value is distinguishable from unset.
type DefaultsConfig struct {
	Namespace                   string   `yaml:"namespace" json:"namespace"`
	Model                       string   `yaml:"model" json:"model"`
	HTTPPort                    int      `yaml:"http_port" json:"http_port"`
	GRPCPort                    int      `yaml:"grpc_port" json:"grpc_port"`
	WorkerWaitTimeout           int      `yaml:"worker_wait_timeout_sec" json:"worker_wait_timeout_sec"`
	RoutingMode                 string   `yaml:"routing_mode,omitempty" json:"routing_mode,omitempty"`
	CompositeWeightKV           *float64 `yaml:"weight_kv,omitempty" json:"weight_kv,omitempty"`
	CompositeWeightWaiting      *float64 `yaml:"weight_waiting,omitempty" json:"weight_waiting,omitempty"`
	CompositeWeightRunning      *float64 `yaml:"weight_running,omitempty" json:"weight_running,omitempty"`
	MetricsScrapeTimeoutSec     float64  `yaml:"metrics_scrape_timeout_sec,omitempty" json:"metrics_scrape_timeout_sec,omitempty"`
	MetricsMaxAgeSec            float64  `yaml:"metrics_max_age_sec,omitempty" json:"metrics_max_age_sec,omitempty"`
	AutoscalerMode              string   `yaml:"autoscaler_mode,omitempty" json:"autoscaler_mode,omitempty"`
	KVCacheUpscaleThreshold     float64  `yaml:"kv_cache_upscale_threshold,omitempty" json:"kv_cache_upscale_threshold,omitempty"`
	KVCacheDownscaleThreshold   *float64 `yaml:"kv_cache_downscale_threshold,omitempty" json:"kv_cache_downscale_threshold,omitempty"`
	WaitingQueueUpscaleThresh   *int     `yaml:"waiting_queue_upscale_threshold,omitempty" json:"waiting_queue_upscale_threshold,omitempty"`
	WaitingQueueDownscaleThresh *int     `yaml:"waiting_queue_downscale_threshold,omitempty" json:"waiting_queue_downscale_threshold,omitempty"`
	ScaleUpCooldownSec          *int     `yaml:"scale_up_cooldown_sec,omitempty" json:"scale_up_cooldown_sec,omitempty"`
	ScaleDownCooldownSec        *int     `yaml:"scale_down_cooldown_sec,omitempty" json:"scale_down_cooldown_sec,omitempty"`
	ReconcileIntervalSec        *int     `yaml:"reconcile_interval_sec,omitempty" json:"reconcile_interval_sec,omitempty"`
	FederatedClusters           []string `yaml:"federated_clusters,omitempty" json:"federated_clusters,omitempty"`
}

// intPtr returns a pointer to v for optional integer config fields.
func intPtr(v int) *int {
	return &v
}

// float64Ptr returns a pointer to v for optional floating-point config fields.
func float64Ptr(v float64) *float64 {
	return &v
}

// FileConfig models the complete persistent configuration file (~/.config/oscar-im/config.yaml).
type FileConfig struct {
	// CurrentCluster names the active key in Clusters.
	CurrentCluster string `yaml:"current_cluster" json:"current_cluster"`
	// Clusters maps cluster identifiers to their connection and auth profiles.
	Clusters map[string]ClusterConfig `yaml:"clusters" json:"clusters"`
	// Defaults stores baseline runtime and CLI values shared across commands.
	Defaults DefaultsConfig `yaml:"defaults" json:"defaults"`
}

// GetConfigFilePath returns the canonical XDG path to oscar-im configuration.
func GetConfigFilePath() string {
	if custom := os.Getenv("OSCAR_IM_CONFIG"); custom != "" {
		return custom
	}
	if custom := os.Getenv("INFERENCEMESH_CONFIG"); custom != "" {
		return custom
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "oscar-im", "config.yaml")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	newPath := filepath.Join(home, ".config", "oscar-im", "config.yaml")
	if _, err := os.Stat(newPath); err == nil {
		return newPath
	}
	legacyPath := filepath.Join(home, ".config", "inferencemesh", "config.yaml")
	if _, err := os.Stat(legacyPath); err == nil {
		return legacyPath
	}
	return newPath
}

// GetOscarCLIConfigPath returns the path to oscar-cli's configuration file.
func GetOscarCLIConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".oscar-cli", "config.yaml")
}

// DefaultFileConfig generates a baseline configuration.
func DefaultFileConfig() *FileConfig {
	return &FileConfig{
		CurrentCluster: "local",
		Clusters: map[string]ClusterConfig{
			"local": {
				Endpoint:  "https://localhost.direct",
				SSLVerify: false,
			},
		},
		Defaults: DefaultsConfig{
			Namespace:                   "oscar-svc",
			Model:                       "qwen2-5-05b-instruct",
			HTTPPort:                    9091,
			GRPCPort:                    9002,
			WorkerWaitTimeout:           30,
			RoutingMode:                 "composite_score",
			CompositeWeightKV:           float64Ptr(1.0),
			CompositeWeightWaiting:      float64Ptr(0.5),
			CompositeWeightRunning:      float64Ptr(0.1),
			MetricsScrapeTimeoutSec:     1.5,
			MetricsMaxAgeSec:            10.0,
			AutoscalerMode:              "active",
			KVCacheUpscaleThreshold:     0.80,
			KVCacheDownscaleThreshold:   float64Ptr(0.30),
			WaitingQueueUpscaleThresh:   intPtr(5),
			WaitingQueueDownscaleThresh: intPtr(0),
			ScaleUpCooldownSec:          intPtr(30),
			ScaleDownCooldownSec:        intPtr(120),
			ReconcileIntervalSec:        intPtr(10),
		},
	}
}

// LoadFileConfigIfExists reads the configuration file from disk without creating
// directories or files when it does not exist. Returns (nil, nil) if missing.
func LoadFileConfigIfExists(path string) (*FileConfig, error) {
	if path == "" {
		path = GetConfigFilePath()
	}

	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("failed to read config file at %s: %w", path, err)
	}

	var cfg FileConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("malformed configuration YAML at %s: %w", path, err)
	}

	if cfg.Clusters == nil {
		cfg.Clusters = make(map[string]ClusterConfig)
	}
	return &cfg, nil
}

// LoadOrCreateFileConfig reads the configuration file from disk. If missing, it creates
// the directory and file, attempting to pre-populate clusters from ~/.oscar-cli/config.yaml.
func LoadOrCreateFileConfig(path string) (*FileConfig, error) {
	if path == "" {
		path = GetConfigFilePath()
	}

	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		cfg := DefaultFileConfig()

		// Attempt automatic seed import from ~/.oscar-cli/config.yaml
		_ = cfg.ImportFromOscarCLI(GetOscarCLIConfigPath())

		if err := SaveFileConfig(path, cfg); err != nil {
			return nil, fmt.Errorf("failed to create initial config file at %s: %w", path, err)
		}
		return cfg, nil
	} else if err != nil {
		return nil, fmt.Errorf("failed to read config file at %s: %w", path, err)
	}

	var cfg FileConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("malformed configuration YAML at %s: %w", path, err)
	}

	if cfg.Clusters == nil {
		cfg.Clusters = make(map[string]ClusterConfig)
	}
	return &cfg, nil
}

// SaveFileConfig writes the configuration safely to disk with 0600 permissions.
func SaveFileConfig(path string, cfg *FileConfig) error {
	if path == "" {
		path = GetConfigFilePath()
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("failed to create config directory %s: %w", dir, err)
	}

	encoded, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("failed to serialize configuration to YAML: %w", err)
	}

	if err := os.WriteFile(path, encoded, 0600); err != nil {
		return fmt.Errorf("failed to write config file %s: %w", path, err)
	}
	return nil
}

// oscarCLIFile mirrors the top-level YAML layout of ~/.oscar-cli/config.yaml.
type oscarCLIFile struct {
	Oscar   map[string]ClusterConfig `yaml:"oscar"`
	Default string                   `yaml:"default"`
}

// ImportFromOscarCLI imports cluster profiles from ~/.oscar-cli/config.yaml into FileConfig.
func (c *FileConfig) ImportFromOscarCLI(path string) error {
	if path == "" {
		path = GetOscarCLIConfigPath()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	var raw oscarCLIFile
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return err
	}

	if len(raw.Oscar) == 0 {
		return fmt.Errorf("no clusters found in %s", path)
	}

	if c.Clusters == nil {
		c.Clusters = make(map[string]ClusterConfig)
	}

	for name, cluster := range raw.Oscar {
		c.Clusters[name] = cluster
	}

	if raw.Default != "" && c.Clusters[raw.Default].Endpoint != "" {
		c.CurrentCluster = raw.Default
	}
	return nil
}

// GetActiveCluster returns the currently active ClusterConfig.
// When CurrentCluster is empty, it deterministically selects the alphabetically first cluster.
func (c *FileConfig) GetActiveCluster() (string, ClusterConfig, bool) {
	if c.CurrentCluster == "" {
		if len(c.Clusters) == 0 {
			return "", ClusterConfig{}, false
		}
		names := make([]string, 0, len(c.Clusters))
		for name := range c.Clusters {
			names = append(names, name)
		}
		sort.Strings(names)
		first := names[0]
		return first, c.Clusters[first], true
	}
	cl, ok := c.Clusters[c.CurrentCluster]
	return c.CurrentCluster, cl, ok
}
