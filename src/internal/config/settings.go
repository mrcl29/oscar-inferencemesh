// Package config provides environment-backed runtime configuration for the EPP.
package config

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultInClusterOscarEndpoint is the Kubernetes Service DNS URL for OSCAR inside the cluster.
const DefaultInClusterOscarEndpoint = "http://oscar.oscar.svc.cluster.local:8080"

// FederatedClusterConfig defines explicit per-cluster Kubernetes access and routable
// endpoint addressing for cross-cluster discovery. Credentials are redacted from JSON.
type FederatedClusterConfig struct {
	// ClusterID is the unique identifier assigned to endpoints discovered from this cluster.
	ClusterID string `json:"cluster_id" yaml:"cluster_id"`
	// Namespace overrides the default Kubernetes namespace queried in this cluster.
	Namespace      string `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	KubeAPIServer  string `json:"kube_api_server,omitempty" yaml:"kube_api_server,omitempty"`
	KubeContext    string `json:"kube_context,omitempty" yaml:"kube_context,omitempty"`
	KubeconfigPath string `json:"kubeconfig_path,omitempty" yaml:"kubeconfig_path,omitempty"`
	// KubeToken is excluded from JSON serialization to prevent leaking bearer credentials.
	KubeToken     string `json:"-" yaml:"kube_token,omitempty"`
	KubeTokenFile string `json:"kube_token_file,omitempty" yaml:"kube_token_file,omitempty"`
	KubeCAFile    string `json:"kube_ca_file,omitempty" yaml:"kube_ca_file,omitempty"`
	// RoutableAddress overrides pod IPs for cross-cluster routing (or "pod_ip" on flat networks).
	RoutableAddress string `json:"routable_address,omitempty" yaml:"routable_address,omitempty"`
	// RoutablePort overrides the worker port exposed by the remote cluster endpoint.
	RoutablePort int `json:"routable_port,omitempty" yaml:"routable_port,omitempty"`
	// Local marks the cluster hosting the EPP itself so in-cluster discovery is reused.
	Local bool `json:"local,omitempty" yaml:"local,omitempty"`
}

// Settings holds immutable runtime configuration for the Endpoint Picker and OSCAR connector.
type Settings struct {
	HTTPHost               string        `json:"http_host"`
	HTTPPort               int           `json:"http_port"`
	GRPCExtProcPort        int           `json:"grpc_ext_proc_port"`
	ModelName              string        `json:"model_name"`
	Namespace              string        `json:"namespace"`
	DefaultBackendFQDN     string        `json:"default_backend_fqdn"`
	DefaultBackendPort     int           `json:"default_backend_port"`
	RoutingMode            string        `json:"routing_mode"`
	CompositeWeightKV      float64       `json:"composite_weight_kv"`
	CompositeWeightWaiting float64       `json:"composite_weight_waiting"`
	CompositeWeightRunning float64       `json:"composite_weight_running"`
	MetricsScrapeTimeout   time.Duration `json:"metrics_scrape_timeout"`
	// MetricsMaxAge defines the staleness threshold beyond which scraped telemetry is ignored.
	MetricsMaxAge time.Duration `json:"metrics_max_age"`
	// WorkerWaitTimeout bounds how long requests wait for a ready worker during cold starts.
	WorkerWaitTimeout time.Duration `json:"worker_wait_timeout"`
	OscarEndpoint     string        `json:"oscar_endpoint"`
	OscarClusterID    string        `json:"oscar_cluster_id"`
	OscarVerifySSL    bool          `json:"oscar_verify_ssl"`
	// OscarAuthUser, OscarAuthPassword, and OscarAuthToken are redacted from JSON output.
	OscarAuthUser               string                   `json:"-"`
	OscarAuthPassword           string                   `json:"-"`
	OscarAuthToken              string                   `json:"-"`
	AutoscalerMode              string                   `json:"autoscaler_mode"`
	KVCacheUpscaleThreshold     float64                  `json:"kv_cache_upscale_threshold"`
	KVCacheDownscaleThreshold   float64                  `json:"kv_cache_downscale_threshold"`
	WaitingQueueUpscaleThresh   int                      `json:"waiting_queue_upscale_threshold"`
	WaitingQueueDownscaleThresh int                      `json:"waiting_queue_downscale_threshold"`
	ScaleUpCooldown             time.Duration            `json:"scale_up_cooldown"`
	ScaleDownCooldown           time.Duration            `json:"scale_down_cooldown"`
	ReconcileInterval           time.Duration            `json:"reconcile_interval"`
	LeaderElectionEnabled       bool                     `json:"leader_election_enabled"`
	LeaderElectionLeaseName     string                   `json:"leader_election_lease_name,omitempty"`
	PodName                     string                   `json:"pod_name,omitempty"`
	FederatedClusters           []FederatedClusterConfig `json:"federated_clusters,omitempty"`
	// federatedConfigErr defers federated config parse errors until Validate is called.
	federatedConfigErr error
	// fileConfigErr defers config file parse errors until Validate is called.
	fileConfigErr error
}

// NormalizeInClusterOscarEndpoint maps host-local loopback or Kind ingress aliases
// to the in-cluster OSCAR Service DNS URL while leaving remote endpoints unchanged.
func NormalizeInClusterOscarEndpoint(endpoint string) string {
	trimmed := strings.TrimSpace(endpoint)
	if trimmed == "" {
		return DefaultInClusterOscarEndpoint
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return trimmed
	}
	host := strings.ToLower(parsed.Hostname())
	switch host {
	case "localhost", "127.0.0.1", "localhost.direct":
		return DefaultInClusterOscarEndpoint
	default:
		return strings.TrimRight(trimmed, "/")
	}
}

// Validate checks that effective startup settings satisfy all runtime invariants.
func (s Settings) Validate() error {
	if s.HTTPPort < 1 || s.HTTPPort > 65535 {
		return fmt.Errorf("http_port must be in 1..65535, got %d", s.HTTPPort)
	}
	if s.GRPCExtProcPort < 1 || s.GRPCExtProcPort > 65535 {
		return fmt.Errorf("grpc_ext_proc_port must be in 1..65535, got %d", s.GRPCExtProcPort)
	}
	if s.HTTPPort == s.GRPCExtProcPort {
		return fmt.Errorf("http_port and grpc_ext_proc_port must differ, both are %d", s.HTTPPort)
	}
	if s.DefaultBackendPort < 1 || s.DefaultBackendPort > 65535 {
		return fmt.Errorf("default_backend_port must be in 1..65535, got %d", s.DefaultBackendPort)
	}
	if strings.TrimSpace(s.Namespace) == "" {
		return fmt.Errorf("namespace must not be empty")
	}
	if !IsValidRoutingMode(s.RoutingMode) {
		return fmt.Errorf("invalid routing_mode %q (want pass_through, composite_score, least_kv_cache, or least_queue_depth)", s.RoutingMode)
	}
	if err := validateNonNegativeFinite("composite_weight_kv", s.CompositeWeightKV); err != nil {
		return err
	}
	if err := validateNonNegativeFinite("composite_weight_waiting", s.CompositeWeightWaiting); err != nil {
		return err
	}
	if err := validateNonNegativeFinite("composite_weight_running", s.CompositeWeightRunning); err != nil {
		return err
	}
	if s.RoutingMode == "composite_score" && s.CompositeWeightKV+s.CompositeWeightWaiting+s.CompositeWeightRunning <= 0 {
		return fmt.Errorf("composite_weight sum must be positive when routing_mode is composite_score")
	}
	if s.MetricsScrapeTimeout <= 0 {
		return fmt.Errorf("metrics_scrape_timeout must be positive and finite, got %v", s.MetricsScrapeTimeout)
	}
	if s.MetricsMaxAge <= 0 {
		return fmt.Errorf("metrics_max_age must be positive and finite, got %v", s.MetricsMaxAge)
	}
	if s.WorkerWaitTimeout < 0 {
		return fmt.Errorf("worker_wait_timeout must be non-negative, got %v", s.WorkerWaitTimeout)
	}
	if !IsValidAutoscalerMode(s.AutoscalerMode) {
		return fmt.Errorf("invalid autoscaler_mode %q (want active or no_op)", s.AutoscalerMode)
	}
	if math.IsNaN(s.KVCacheUpscaleThreshold) || math.IsInf(s.KVCacheUpscaleThreshold, 0) ||
		s.KVCacheUpscaleThreshold <= 0 || s.KVCacheUpscaleThreshold > 1.0 {
		return fmt.Errorf("kv_cache_upscale_threshold must be finite in (0, 1], got %v", s.KVCacheUpscaleThreshold)
	}
	if math.IsNaN(s.KVCacheDownscaleThreshold) || math.IsInf(s.KVCacheDownscaleThreshold, 0) ||
		s.KVCacheDownscaleThreshold < 0 || s.KVCacheDownscaleThreshold >= s.KVCacheUpscaleThreshold {
		return fmt.Errorf("kv_cache_downscale_threshold must be finite in [0, %v), got %v", s.KVCacheUpscaleThreshold, s.KVCacheDownscaleThreshold)
	}
	if s.WaitingQueueUpscaleThresh < 0 {
		return fmt.Errorf("waiting_queue_upscale_threshold must be non-negative, got %d", s.WaitingQueueUpscaleThresh)
	}
	if s.WaitingQueueUpscaleThresh == 0 {
		if s.WaitingQueueDownscaleThresh != 0 {
			return fmt.Errorf("waiting_queue_downscale_threshold must be 0 when waiting_queue_upscale_threshold is 0 (disabled), got %d", s.WaitingQueueDownscaleThresh)
		}
	} else if s.WaitingQueueDownscaleThresh < 0 || s.WaitingQueueDownscaleThresh >= s.WaitingQueueUpscaleThresh {
		return fmt.Errorf("waiting_queue_downscale_threshold must be in [0, %d), got %d", s.WaitingQueueUpscaleThresh, s.WaitingQueueDownscaleThresh)
	}
	if s.ScaleUpCooldown < 0 {
		return fmt.Errorf("scale_up_cooldown must be non-negative, got %v", s.ScaleUpCooldown)
	}
	if s.ScaleDownCooldown < 0 {
		return fmt.Errorf("scale_down_cooldown must be non-negative, got %v", s.ScaleDownCooldown)
	}
	if s.ReconcileInterval <= 0 {
		return fmt.Errorf("reconcile_interval must be positive, got %v", s.ReconcileInterval)
	}
	if s.LeaderElectionEnabled && strings.TrimSpace(s.LeaderElectionLeaseName) == "" {
		return fmt.Errorf("leader_election_lease_name must not be empty when leader_election_enabled is true")
	}
	if s.fileConfigErr != nil {
		return s.fileConfigErr
	}
	if s.federatedConfigErr != nil {
		return s.federatedConfigErr
	}
	if err := validateFederatedClusters(s.FederatedClusters); err != nil {
		return err
	}
	return nil
}

// validateFederatedClusters enforces unique cluster IDs, valid ports, explicit remote
// Kubernetes auth/TLS settings, and routable endpoint addressing for non-local clusters.
func validateFederatedClusters(clusters []FederatedClusterConfig) error {
	if len(clusters) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(clusters))
	for i, c := range clusters {
		id := strings.TrimSpace(c.ClusterID)
		if id == "" {
			return fmt.Errorf("federated_clusters[%d]: cluster_id must not be empty", i)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("federated_clusters[%d]: duplicate cluster_id %q", i, id)
		}
		seen[id] = struct{}{}

		if c.RoutablePort < 0 || c.RoutablePort > 65535 {
			return fmt.Errorf("federated_clusters[%d] (%s): routable_port must be in 0..65535, got %d", i, id, c.RoutablePort)
		}
		if c.Local {
			continue
		}

		apiServer := strings.TrimSpace(c.KubeAPIServer)
		hasAPIServer := apiServer != ""
		hasKubeconfig := strings.TrimSpace(c.KubeContext) != "" || strings.TrimSpace(c.KubeconfigPath) != ""
		if hasAPIServer {
			parsed, err := url.Parse(apiServer)
			if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
				return fmt.Errorf("federated_clusters[%d] (%s): kube_api_server must be a valid https:// URL", i, id)
			}
			if !hasKubeconfig {
				if strings.TrimSpace(c.KubeToken) == "" && strings.TrimSpace(c.KubeTokenFile) == "" {
					return fmt.Errorf("federated_clusters[%d] (%s): remote cluster API server requires kube_token or kube_token_file", i, id)
				}
				if strings.TrimSpace(c.KubeCAFile) == "" {
					return fmt.Errorf("federated_clusters[%d] (%s): remote cluster API server requires kube_ca_file", i, id)
				}
			}
		} else if !hasKubeconfig {
			return fmt.Errorf("federated_clusters[%d] (%s): remote cluster requires explicit Kubernetes access (kube_api_server with credentials, or kubeconfig_path/kube_context)", i, id)
		}

		if strings.TrimSpace(c.RoutableAddress) == "" {
			return fmt.Errorf("federated_clusters[%d] (%s): remote cluster requires routable_address (host/IP or \"pod_ip\" for flat cluster-mesh networks)", i, id)
		}
	}
	return nil
}

// IsValidAutoscalerMode reports whether mode matches a supported autoscaler policy.
func IsValidAutoscalerMode(mode string) bool {
	switch mode {
	case "active", "no_op":
		return true
	default:
		return false
	}
}

// IsValidRoutingMode reports whether mode matches a supported EPP routing strategy.
func IsValidRoutingMode(mode string) bool {
	switch mode {
	case "pass_through", "composite_score", "least_kv_cache", "least_queue_depth":
		return true
	default:
		return false
	}
}

// FromEnv loads EPP configuration with full hierarchical precedence:
// Environment Variables > Persistent File (~/.config/oscar-im/config.yaml) > Built-in Defaults.
func FromEnv() Settings {
	// 1. Start with built-in defaults
	model := "qwen2-5-05b-instruct"
	namespace := "oscar-svc"
	httpPort := 9091
	grpcPort := 9002
	workerWaitTimeout := 30
	routingMode := "composite_score"
	weightKV := 1.0
	weightWaiting := 0.5
	weightRunning := 0.1
	timeoutSec := 1.5
	metricsMaxAgeSec := 10.0
	autoscalerMode := "active"
	kvThreshold := 0.80
	kvDownThreshold := 0.30
	queueThreshold := 5
	queueDownThreshold := 0
	scaleUpCooldownSec := 30
	scaleDownCooldownSec := 120
	reconcileIntervalSec := 10
	oscarEndpoint := "https://localhost.direct"
	oscarClusterID := "local"
	oscarVerifySSL := false
	oscarAuthUser := ""
	oscarAuthPassword := ""
	oscarAuthToken := ""
	var federatedClusters []FederatedClusterConfig
	var federatedConfigErr error
	var fileConfigErr error

	// 2. Overlay persistent file config if present (read-only so EPP works with readOnlyRootFilesystem)
	fileCfg, fileErr := LoadFileConfigIfExists("")
	if fileErr != nil {
		fileConfigErr = fileErr
	} else if fileCfg != nil {
		if fileCfg.Defaults.Model != "" {
			model = fileCfg.Defaults.Model
		}
		if fileCfg.Defaults.Namespace != "" {
			namespace = fileCfg.Defaults.Namespace
		}
		if fileCfg.Defaults.HTTPPort > 0 {
			httpPort = fileCfg.Defaults.HTTPPort
		}
		if fileCfg.Defaults.GRPCPort > 0 {
			grpcPort = fileCfg.Defaults.GRPCPort
		}
		if fileCfg.Defaults.WorkerWaitTimeout > 0 {
			workerWaitTimeout = fileCfg.Defaults.WorkerWaitTimeout
		}
		if fileCfg.Defaults.RoutingMode != "" {
			routingMode = fileCfg.Defaults.RoutingMode
		}
		if fileCfg.Defaults.CompositeWeightKV != nil {
			weightKV = *fileCfg.Defaults.CompositeWeightKV
		}
		if fileCfg.Defaults.CompositeWeightWaiting != nil {
			weightWaiting = *fileCfg.Defaults.CompositeWeightWaiting
		}
		if fileCfg.Defaults.CompositeWeightRunning != nil {
			weightRunning = *fileCfg.Defaults.CompositeWeightRunning
		}
		if fileCfg.Defaults.MetricsScrapeTimeoutSec > 0 {
			timeoutSec = fileCfg.Defaults.MetricsScrapeTimeoutSec
		}
		if fileCfg.Defaults.MetricsMaxAgeSec > 0 {
			metricsMaxAgeSec = fileCfg.Defaults.MetricsMaxAgeSec
		}
		if fileCfg.Defaults.AutoscalerMode != "" {
			autoscalerMode = fileCfg.Defaults.AutoscalerMode
		}
		if fileCfg.Defaults.KVCacheUpscaleThreshold > 0 {
			kvThreshold = fileCfg.Defaults.KVCacheUpscaleThreshold
		}
		if fileCfg.Defaults.KVCacheDownscaleThreshold != nil {
			kvDownThreshold = *fileCfg.Defaults.KVCacheDownscaleThreshold
		}
		if fileCfg.Defaults.WaitingQueueUpscaleThresh != nil {
			queueThreshold = *fileCfg.Defaults.WaitingQueueUpscaleThresh
		}
		if fileCfg.Defaults.WaitingQueueDownscaleThresh != nil {
			queueDownThreshold = *fileCfg.Defaults.WaitingQueueDownscaleThresh
		}
		if fileCfg.Defaults.ScaleUpCooldownSec != nil {
			scaleUpCooldownSec = *fileCfg.Defaults.ScaleUpCooldownSec
		}
		if fileCfg.Defaults.ScaleDownCooldownSec != nil {
			scaleDownCooldownSec = *fileCfg.Defaults.ScaleDownCooldownSec
		}
		if fileCfg.Defaults.ReconcileIntervalSec != nil {
			reconcileIntervalSec = *fileCfg.Defaults.ReconcileIntervalSec
		}
		if name, cluster, ok := fileCfg.GetActiveCluster(); ok {
			oscarClusterID = name
			if cluster.Endpoint != "" {
				oscarEndpoint = cluster.Endpoint
			}
			oscarVerifySSL = cluster.SSLVerify
			oscarAuthUser = cluster.AuthUser
			oscarAuthPassword = cluster.AuthPassword
			oscarAuthToken = cluster.AuthToken
		}
		effectiveClusterID := envOrDefault("OSCAR_CLUSTER_ID", oscarClusterID)
		if len(fileCfg.Defaults.FederatedClusters) > 0 {
			for _, rawName := range fileCfg.Defaults.FederatedClusters {
				name := strings.TrimSpace(rawName)
				cl, ok := fileCfg.Clusters[name]
				if !ok {
					federatedConfigErr = fmt.Errorf("federated_clusters references unknown cluster %q in config file", name)
					break
				}
				isLocal := name == effectiveClusterID &&
					strings.TrimSpace(cl.KubeAPIServer) == "" &&
					strings.TrimSpace(cl.KubeContext) == "" &&
					strings.TrimSpace(cl.KubeconfigPath) == ""
				federatedClusters = append(federatedClusters, FederatedClusterConfig{
					ClusterID:       name,
					Namespace:       cl.Namespace,
					KubeAPIServer:   cl.KubeAPIServer,
					KubeContext:     cl.KubeContext,
					KubeconfigPath:  cl.KubeconfigPath,
					KubeToken:       cl.KubeToken,
					KubeTokenFile:   cl.KubeTokenFile,
					KubeCAFile:      cl.KubeCAFile,
					RoutableAddress: cl.RoutableAddress,
					RoutablePort:    cl.RoutablePort,
					Local:           isLocal,
				})
			}
		}
	}

	if filePath := strings.TrimSpace(os.Getenv("EPP_FEDERATED_CLUSTERS_FILE")); filePath != "" {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			federatedConfigErr = fmt.Errorf("failed to read EPP_FEDERATED_CLUSTERS_FILE %q: %w", filePath, err)
		} else {
			var parsed []FederatedClusterConfig
			if err := yaml.Unmarshal(raw, &parsed); err != nil {
				federatedConfigErr = fmt.Errorf("failed to parse EPP_FEDERATED_CLUSTERS_FILE %q: %w", filePath, err)
			} else {
				federatedClusters = parsed
				federatedConfigErr = nil
			}
		}
	}
	if rawJSON := strings.TrimSpace(os.Getenv("EPP_FEDERATED_CLUSTERS_JSON")); rawJSON != "" {
		var parsed []FederatedClusterConfig
		if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
			federatedConfigErr = fmt.Errorf("failed to parse EPP_FEDERATED_CLUSTERS_JSON: %w", err)
		} else {
			federatedClusters = parsed
			federatedConfigErr = nil
		}
	}

	// 3. Overlay Environment Variables (highest non-flag precedence)
	model = envOrDefault("EPP_MODEL_NAME", model)
	namespace = envOrDefault("EPP_NAMESPACE", namespace)
	defaultFQDN := envOrDefault(
		"EPP_DEFAULT_BACKEND_FQDN",
		fmt.Sprintf("%s-kserve-workload-svc.%s.svc.cluster.local", model, namespace),
	)

	timeoutSec = envFloatOrDefault("EPP_METRICS_TIMEOUT_SEC", timeoutSec)
	metricsMaxAgeSec = envFloatOrDefault("EPP_METRICS_MAX_AGE_SEC", metricsMaxAgeSec)
	routingMode = envOrDefault("EPP_ROUTING_MODE", routingMode)

	podName := envOrDefault("POD_NAME", "")
	if podName == "" {
		if host, err := os.Hostname(); err == nil {
			podName = host
		}
	}

	return Settings{
		HTTPHost:                    envOrDefault("EPP_HTTP_HOST", "0.0.0.0"),
		HTTPPort:                    envIntOrDefault("EPP_HTTP_PORT", httpPort),
		GRPCExtProcPort:             envIntOrDefault("EPP_GRPC_PORT", grpcPort),
		ModelName:                   model,
		Namespace:                   namespace,
		DefaultBackendFQDN:          defaultFQDN,
		DefaultBackendPort:          envIntOrDefault("EPP_DEFAULT_BACKEND_PORT", 8000),
		RoutingMode:                 routingMode,
		CompositeWeightKV:           envFloatOrDefault("EPP_WEIGHT_KV", weightKV),
		CompositeWeightWaiting:      envFloatOrDefault("EPP_WEIGHT_WAITING", weightWaiting),
		CompositeWeightRunning:      envFloatOrDefault("EPP_WEIGHT_RUNNING", weightRunning),
		MetricsScrapeTimeout:        secondsToDuration(timeoutSec),
		MetricsMaxAge:               secondsToDuration(metricsMaxAgeSec),
		WorkerWaitTimeout:           time.Duration(envIntOrDefault("EPP_WORKER_WAIT_TIMEOUT_SEC", workerWaitTimeout)) * time.Second,
		OscarEndpoint:               envOrDefault("OSCAR_ENDPOINT", oscarEndpoint),
		OscarClusterID:              envOrDefault("OSCAR_CLUSTER_ID", oscarClusterID),
		OscarVerifySSL:              envBoolOrDefault("OSCAR_VERIFY_SSL", oscarVerifySSL),
		OscarAuthUser:               envOrDefault("OSCAR_AUTH_USER", oscarAuthUser),
		OscarAuthPassword:           envOrDefault("OSCAR_AUTH_PASSWORD", oscarAuthPassword),
		OscarAuthToken:              envOrDefault("OSCAR_AUTH_TOKEN", oscarAuthToken),
		AutoscalerMode:              envOrDefault("EPP_AUTOSCALER_MODE", autoscalerMode),
		KVCacheUpscaleThreshold:     envFloatOrDefault("EPP_KV_CACHE_THRESHOLD", kvThreshold),
		KVCacheDownscaleThreshold:   envFloatOrDefault("EPP_KV_CACHE_DOWNSCALE_THRESHOLD", kvDownThreshold),
		WaitingQueueUpscaleThresh:   envIntOrDefault("EPP_QUEUE_THRESHOLD", queueThreshold),
		WaitingQueueDownscaleThresh: envIntOrDefault("EPP_QUEUE_DOWNSCALE_THRESHOLD", queueDownThreshold),
		ScaleUpCooldown:             time.Duration(envIntOrDefault("EPP_SCALE_UP_COOLDOWN_SEC", scaleUpCooldownSec)) * time.Second,
		ScaleDownCooldown:           time.Duration(envIntOrDefault("EPP_SCALE_DOWN_COOLDOWN_SEC", scaleDownCooldownSec)) * time.Second,
		ReconcileInterval:           time.Duration(envIntOrDefault("EPP_RECONCILE_INTERVAL_SEC", reconcileIntervalSec)) * time.Second,
		LeaderElectionEnabled:       envBoolOrDefault("EPP_LEADER_ELECTION", true),
		LeaderElectionLeaseName:     envOrDefault("EPP_LEADER_ELECTION_LEASE_NAME", "oscar-inferencemesh-epp-leader"),
		PodName:                     podName,
		FederatedClusters:           federatedClusters,
		federatedConfigErr:          federatedConfigErr,
		fileConfigErr:               fileConfigErr,
	}
}

// validateNonNegativeFinite verifies that a named floating-point setting is finite and >= 0.
func validateNonNegativeFinite(name string, v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return fmt.Errorf("%s must be finite and non-negative, got %v", name, v)
	}
	return nil
}

// secondsToDuration converts a positive finite number of seconds into a time.Duration,
// returning -1 as a sentinel for invalid values so Validate can reject them cleanly.
func secondsToDuration(sec float64) time.Duration {
	if math.IsNaN(sec) || math.IsInf(sec, 0) || sec <= 0 {
		return -1
	}
	return time.Duration(sec * float64(time.Second))
}

// envBoolOrDefault parses environment variable key with strconv.ParseBool after
// trimming whitespace, returning fallback when unset, empty, or malformed.
func envBoolOrDefault(key string, fallback bool) bool {
	val, ok := os.LookupEnv(key)
	if !ok {
		return fallback
	}
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(trimmed)
	if err != nil {
		return fallback
	}
	return parsed
}

// envOrDefault returns the value of environment variable key, or fallback when unset or empty.
func envOrDefault(key, fallback string) string {
	if val, ok := os.LookupEnv(key); ok && val != "" {
		return val
	}
	return fallback
}

// envIntOrDefault parses environment variable key as an integer,
// returning fallback when unset, empty, or malformed.
func envIntOrDefault(key string, fallback int) int {
	val, ok := os.LookupEnv(key)
	if !ok || val == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(val)
	if err != nil {
		return fallback
	}
	return parsed
}

// envFloatOrDefault parses environment variable key as a float64,
// returning fallback when unset, empty, or malformed.
func envFloatOrDefault(key string, fallback float64) float64 {
	val, ok := os.LookupEnv(key)
	if !ok || val == "" {
		return fallback
	}
	parsed, err := strconv.ParseFloat(val, 64)
	if err != nil {
		return fallback
	}
	return parsed
}
