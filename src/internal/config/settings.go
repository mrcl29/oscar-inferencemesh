// Package config provides environment-backed runtime configuration for the EPP.
package config

import (
	"fmt"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// DefaultInClusterOscarEndpoint is the Kubernetes Service DNS URL for OSCAR inside the cluster.
const DefaultInClusterOscarEndpoint = "http://oscar.oscar.svc.cluster.local:8080"

// Settings holds immutable runtime configuration for the Endpoint Picker and OSCAR connector.
type Settings struct {
	HTTPHost                  string        `json:"http_host"`
	HTTPPort                  int           `json:"http_port"`
	GRPCExtProcPort           int           `json:"grpc_ext_proc_port"`
	ModelName                 string        `json:"model_name"`
	Namespace                 string        `json:"namespace"`
	DefaultBackendFQDN        string        `json:"default_backend_fqdn"`
	DefaultBackendPort        int           `json:"default_backend_port"`
	RoutingMode               string        `json:"routing_mode"`
	CompositeWeightKV         float64       `json:"composite_weight_kv"`
	CompositeWeightWaiting    float64       `json:"composite_weight_waiting"`
	CompositeWeightRunning    float64       `json:"composite_weight_running"`
	MetricsScrapeTimeout      time.Duration `json:"metrics_scrape_timeout"`
	MetricsMaxAge             time.Duration `json:"metrics_max_age"`
	WorkerWaitTimeout         time.Duration `json:"worker_wait_timeout"`
	OscarEndpoint             string        `json:"oscar_endpoint"`
	OscarClusterID            string        `json:"oscar_cluster_id"`
	OscarVerifySSL            bool          `json:"oscar_verify_ssl"`
	OscarAuthUser               string        `json:"-"`
	OscarAuthPassword           string        `json:"-"`
	OscarAuthToken              string        `json:"-"`
	AutoscalerMode              string        `json:"autoscaler_mode"`
	KVCacheUpscaleThreshold     float64       `json:"kv_cache_upscale_threshold"`
	KVCacheDownscaleThreshold   float64       `json:"kv_cache_downscale_threshold"`
	WaitingQueueUpscaleThresh   int           `json:"waiting_queue_upscale_threshold"`
	WaitingQueueDownscaleThresh int           `json:"waiting_queue_downscale_threshold"`
	ScaleUpCooldown             time.Duration `json:"scale_up_cooldown"`
	ScaleDownCooldown           time.Duration `json:"scale_down_cooldown"`
	ReconcileInterval           time.Duration `json:"reconcile_interval"`
	MinReplicas                 int           `json:"min_replicas"`
	MaxReplicas                 int           `json:"max_replicas"`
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
	if strings.TrimSpace(s.ModelName) == "" {
		return fmt.Errorf("model_name must not be empty")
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
	if s.WaitingQueueDownscaleThresh < 0 || s.WaitingQueueDownscaleThresh > s.WaitingQueueUpscaleThresh {
		return fmt.Errorf("waiting_queue_downscale_threshold must be in [0, %d], got %d", s.WaitingQueueUpscaleThresh, s.WaitingQueueDownscaleThresh)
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
	if s.MinReplicas < 0 {
		return fmt.Errorf("min_replicas must be non-negative, got %d", s.MinReplicas)
	}
	if s.MaxReplicas < s.MinReplicas {
		return fmt.Errorf("max_replicas (%d) must be >= min_replicas (%d)", s.MaxReplicas, s.MinReplicas)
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
	minReplicas := 1
	maxReplicas := 4
	oscarEndpoint := "https://localhost.direct"
	oscarClusterID := "local"
	oscarVerifySSL := false
	oscarAuthUser := ""
	oscarAuthPassword := ""
	oscarAuthToken := ""

	// 2. Overlay persistent file config if present
	if fileCfg, err := LoadOrCreateFileConfig(""); err == nil && fileCfg != nil {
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
		if fileCfg.Defaults.MinReplicas != nil {
			minReplicas = *fileCfg.Defaults.MinReplicas
		}
		if fileCfg.Defaults.MaxReplicas != nil {
			maxReplicas = *fileCfg.Defaults.MaxReplicas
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

	return Settings{
		HTTPHost:                  envOrDefault("EPP_HTTP_HOST", "0.0.0.0"),
		HTTPPort:                  envIntOrDefault("EPP_HTTP_PORT", httpPort),
		GRPCExtProcPort:           envIntOrDefault("EPP_GRPC_PORT", grpcPort),
		ModelName:                 model,
		Namespace:                 namespace,
		DefaultBackendFQDN:        defaultFQDN,
		DefaultBackendPort:        envIntOrDefault("EPP_DEFAULT_BACKEND_PORT", 8000),
		RoutingMode:               routingMode,
		CompositeWeightKV:         envFloatOrDefault("EPP_WEIGHT_KV", weightKV),
		CompositeWeightWaiting:    envFloatOrDefault("EPP_WEIGHT_WAITING", weightWaiting),
		CompositeWeightRunning:    envFloatOrDefault("EPP_WEIGHT_RUNNING", weightRunning),
		MetricsScrapeTimeout:      secondsToDuration(timeoutSec),
		MetricsMaxAge:             secondsToDuration(metricsMaxAgeSec),
		WorkerWaitTimeout:         time.Duration(envIntOrDefault("EPP_WORKER_WAIT_TIMEOUT_SEC", workerWaitTimeout)) * time.Second,
		OscarEndpoint:             envOrDefault("OSCAR_ENDPOINT", oscarEndpoint),
		OscarClusterID:            envOrDefault("OSCAR_CLUSTER_ID", oscarClusterID),
		OscarVerifySSL:            envBoolOrDefault("OSCAR_VERIFY_SSL", oscarVerifySSL),
		OscarAuthUser:             envOrDefault("OSCAR_AUTH_USER", oscarAuthUser),
		OscarAuthPassword:         envOrDefault("OSCAR_AUTH_PASSWORD", oscarAuthPassword),
		OscarAuthToken:            envOrDefault("OSCAR_AUTH_TOKEN", oscarAuthToken),
		AutoscalerMode:              envOrDefault("EPP_AUTOSCALER_MODE", autoscalerMode),
		KVCacheUpscaleThreshold:     envFloatOrDefault("EPP_KV_CACHE_THRESHOLD", kvThreshold),
		KVCacheDownscaleThreshold:   envFloatOrDefault("EPP_KV_CACHE_DOWNSCALE_THRESHOLD", kvDownThreshold),
		WaitingQueueUpscaleThresh:   envIntOrDefault("EPP_QUEUE_THRESHOLD", queueThreshold),
		WaitingQueueDownscaleThresh: envIntOrDefault("EPP_QUEUE_DOWNSCALE_THRESHOLD", queueDownThreshold),
		ScaleUpCooldown:             time.Duration(envIntOrDefault("EPP_SCALE_UP_COOLDOWN_SEC", scaleUpCooldownSec)) * time.Second,
		ScaleDownCooldown:           time.Duration(envIntOrDefault("EPP_SCALE_DOWN_COOLDOWN_SEC", scaleDownCooldownSec)) * time.Second,
		ReconcileInterval:           time.Duration(envIntOrDefault("EPP_RECONCILE_INTERVAL_SEC", reconcileIntervalSec)) * time.Second,
		MinReplicas:                 envIntOrDefault("EPP_MIN_REPLICAS", minReplicas),
		MaxReplicas:                 envIntOrDefault("EPP_MAX_REPLICAS", maxReplicas),
	}
}

func validateNonNegativeFinite(name string, v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return fmt.Errorf("%s must be finite and non-negative, got %v", name, v)
	}
	return nil
}

func secondsToDuration(sec float64) time.Duration {
	if math.IsNaN(sec) || math.IsInf(sec, 0) || sec <= 0 {
		return -1
	}
	return time.Duration(sec * float64(time.Second))
}

func envBoolOrDefault(key string, fallback bool) bool {
	val, ok := os.LookupEnv(key)
	if !ok || val == "" {
		return fallback
	}
	return val == "true" || val == "1"
}

func envOrDefault(key, fallback string) string {
	if val, ok := os.LookupEnv(key); ok && val != "" {
		return val
	}
	return fallback
}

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
