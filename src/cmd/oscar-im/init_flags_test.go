package main

import (
	"errors"
	"flag"
	"io"
	"strings"
	"testing"

	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/k8s"
)

func TestRegisterInitFlags(t *testing.T) {
	defaults := initFlagDefaults{
		oscarEndpoint:     "https://localhost.direct",
		oscarCluster:      "local",
		modelName:         "qwen2-5-05b-instruct",
		namespace:         "oscar-svc",
		httpPort:          9091,
		grpcPort:          9002,
		workerWaitTimeout: 30,
	}

	t.Run("defaults set kubernetes pod build and default epp image", func(t *testing.T) {
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var opts initOptions
		registerInitFlags(fs, &opts, defaults)

		if err := fs.Parse(nil); err != nil {
			t.Fatalf("unexpected parse error: %v", err)
		}
		if opts.noBuild {
			t.Fatal("expected noBuild=false by default")
		}
		if opts.eppImage != "oscar-inferencemesh-epp:latest" {
			t.Fatalf("eppImage = %q, want %q", opts.eppImage, "oscar-inferencemesh-epp:latest")
		}
	})

	t.Run("accepts --no-build and --epp-image", func(t *testing.T) {
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var opts initOptions
		registerInitFlags(fs, &opts, defaults)

		if err := fs.Parse([]string{"--no-build", "--epp-image", "ghcr.io/example/epp:v1"}); err != nil {
			t.Fatalf("unexpected parse error: %v", err)
		}
		if !opts.noBuild {
			t.Fatal("expected noBuild=true")
		}
		if opts.eppImage != "ghcr.io/example/epp:v1" {
			t.Fatalf("eppImage = %q, want %q", opts.eppImage, "ghcr.io/example/epp:v1")
		}
	})

	t.Run("rejects removed --docker flag", func(t *testing.T) {
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var opts initOptions
		registerInitFlags(fs, &opts, defaults)

		if err := fs.Parse([]string{"--docker"}); err == nil {
			t.Fatal("expected --docker flag to be rejected as unknown")
		}
	})

	t.Run("accepts --replicas and env port precedence", func(t *testing.T) {
		t.Setenv("EPP_HTTP_PORT", "9191")
		t.Setenv("EPP_GRPC_PORT", "9102")
		t.Setenv("EPP_REPLICAS", "2")
		t.Setenv("EPP_WORKER_WAIT_TIMEOUT_SEC", "45")
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var opts initOptions
		registerInitFlags(fs, &opts, defaults)

		if err := fs.Parse(nil); err != nil {
			t.Fatalf("unexpected parse error: %v", err)
		}
		if opts.httpPort != 9191 || opts.grpcPort != 9102 || opts.replicas != 2 || opts.workerWaitTimeout != 45 {
			t.Fatalf("got http=%d grpc=%d replicas=%d wait=%d, want 9191/9102/2/45", opts.httpPort, opts.grpcPort, opts.replicas, opts.workerWaitTimeout)
		}
	})

	t.Run("gateway service type and optional node port defaults", func(t *testing.T) {
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var opts initOptions
		registerInitFlags(fs, &opts, defaults)

		if err := fs.Parse(nil); err != nil {
			t.Fatalf("unexpected parse error: %v", err)
		}
		if opts.gatewayServiceType != "NodePort" {
			t.Fatalf("gatewayServiceType = %q, want %q", opts.gatewayServiceType, "NodePort")
		}
		if opts.gatewayNodePort != 0 {
			t.Fatalf("gatewayNodePort = %d, want 0", opts.gatewayNodePort)
		}
	})

	t.Run("accepts GATEWAY_NODE_PORT env var", func(t *testing.T) {
		t.Setenv("GATEWAY_NODE_PORT", "30880")
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var opts initOptions
		registerInitFlags(fs, &opts, defaults)

		if err := fs.Parse(nil); err != nil {
			t.Fatalf("unexpected parse error: %v", err)
		}
		if opts.gatewayNodePort != 30880 {
			t.Fatalf("gatewayNodePort = %d, want 30880", opts.gatewayNodePort)
		}
	})

	t.Run("accepts explicit --gateway-service-type and --gateway-node-port", func(t *testing.T) {
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var opts initOptions
		registerInitFlags(fs, &opts, defaults)

		if err := fs.Parse([]string{"--gateway-service-type", "LoadBalancer"}); err != nil {
			t.Fatalf("unexpected parse error: %v", err)
		}
		if opts.gatewayServiceType != "LoadBalancer" || opts.gatewayNodePort != 0 {
			t.Fatalf("got type=%q nodePort=%d, want LoadBalancer/0", opts.gatewayServiceType, opts.gatewayNodePort)
		}

		fs2 := flag.NewFlagSet("init", flag.ContinueOnError)
		fs2.SetOutput(io.Discard)
		var opts2 initOptions
		registerInitFlags(fs2, &opts2, defaults)

		if err := fs2.Parse([]string{"--gateway-service-type", "NodePort", "--gateway-node-port", "30880"}); err != nil {
			t.Fatalf("unexpected parse error: %v", err)
		}
		if opts2.gatewayServiceType != "NodePort" || opts2.gatewayNodePort != 30880 {
			t.Fatalf("got type=%q nodePort=%d, want NodePort/30880", opts2.gatewayServiceType, opts2.gatewayNodePort)
		}
	})
}

func TestIsUnpinnedOrLocalImage(t *testing.T) {
	tests := []struct {
		image string
		want  bool
	}{
		{"oscar-inferencemesh-epp:latest", true},
		{"oscar-inferencemesh-epp:v0.2.0", true},
		{"ghcr.io/grycap/oscar-inferencemesh-epp:latest", true},
		{"ghcr.io/grycap/oscar-inferencemesh-epp:v0.2.0", false},
	}
	for _, tt := range tests {
		if got := isUnpinnedOrLocalImage(tt.image); got != tt.want {
			t.Fatalf("isUnpinnedOrLocalImage(%q) = %v, want %v", tt.image, got, tt.want)
		}
	}
}

func TestFormatGatewayEndpointSummaryLines(t *testing.T) {
	tests := []struct {
		name         string
		ep           *k8s.GatewayEndpointInfo
		err          error
		wantContains []string
		wantAbsent   []string
	}{
		{
			name: "NodePort Kind host mapping",
			ep: &k8s.GatewayEndpointInfo{
				URL:                "http://127.0.0.1:8080",
				InferenceURL:       "http://127.0.0.1:8080/v1/chat/completions",
				ServiceNamespace:   "envoy-gateway-system",
				ServiceName:        "envoy-gw",
				ServiceType:        "NodePort",
				Port:               8080,
				NodePort:           30880,
				KindHostMapped:     true,
				ReachabilityTested: true,
				Reachable:          true,
				PortForwardHint:    "kubectl -n envoy-gateway-system port-forward svc/envoy-gw 8080:8080",
			},
			wantContains: []string{
				"http://127.0.0.1:8080",
				"NodePort 8080->30880, Kind host mapping",
				"http://127.0.0.1:8080/v1/chat/completions",
			},
			wantAbsent: []string{"port-forwarding"},
		},
		{
			name: "NodePort direct address",
			ep: &k8s.GatewayEndpointInfo{
				URL:                "http://172.18.0.2:31251",
				InferenceURL:       "http://172.18.0.2:31251/v1/chat/completions",
				ServiceNamespace:   "envoy-gateway-system",
				ServiceName:        "envoy-gw",
				ServiceType:        "NodePort",
				Port:               8080,
				NodePort:           31251,
				ReachabilityTested: true,
				Reachable:          true,
			},
			wantContains: []string{
				"http://172.18.0.2:31251",
				"NodePort 8080->31251",
			},
			wantAbsent: []string{"Kind host mapping", "port-forwarding"},
		},
		{
			name: "NodePort unreachable shows port-forward hint",
			ep: &k8s.GatewayEndpointInfo{
				URL:                "http://10.0.0.5:31251",
				InferenceURL:       "http://10.0.0.5:31251/v1/chat/completions",
				ServiceNamespace:   "envoy-gateway-system",
				ServiceName:        "envoy-gw",
				ServiceType:        "NodePort",
				Port:               8080,
				NodePort:           31251,
				ReachabilityTested: true,
				Reachable:          false,
				PortForwardHint:    "kubectl -n envoy-gateway-system port-forward svc/envoy-gw 8080:8080",
			},
			wantContains: []string{
				"http://10.0.0.5:31251",
				"port-forwarding",
				"kubectl -n envoy-gateway-system port-forward svc/envoy-gw 8080:8080",
			},
		},
		{
			name: "ClusterIP marks in-cluster only and shows port-forward hint",
			ep: &k8s.GatewayEndpointInfo{
				URL:              "http://envoy-gw.envoy-gateway-system.svc.cluster.local:8080",
				InferenceURL:     "http://envoy-gw.envoy-gateway-system.svc.cluster.local:8080/v1/chat/completions",
				ServiceNamespace: "envoy-gateway-system",
				ServiceName:      "envoy-gw",
				ServiceType:      "ClusterIP",
				Port:             8080,
				PortForwardHint:  "kubectl -n envoy-gateway-system port-forward svc/envoy-gw 8080:8080",
			},
			wantContains: []string{
				"in-cluster only",
				"port-forwarding",
			},
		},
		{
			name: "pending LoadBalancer prints pending notice and hint",
			ep: &k8s.GatewayEndpointInfo{
				ServiceNamespace: "envoy-gateway-system",
				ServiceName:      "envoy-gw",
				ServiceType:      "LoadBalancer",
				Port:             8080,
				PortForwardHint:  "kubectl -n envoy-gateway-system port-forward svc/envoy-gw 8080:8080",
			},
			wantContains: []string{
				"pending external address",
				"kubectl -n envoy-gateway-system port-forward svc/envoy-gw 8080:8080",
			},
		},
		{
			name:         "resolve error prints warning",
			err:          errors.New("no service found"),
			wantContains: []string{"could not be resolved automatically", "no service found"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			joined := strings.Join(formatGatewayEndpointSummaryLines(tt.ep, tt.err), "\n")
			for _, sub := range tt.wantContains {
				if !strings.Contains(joined, sub) {
					t.Fatalf("expected output to contain %q, got:\n%s", sub, joined)
				}
			}
			for _, sub := range tt.wantAbsent {
				if strings.Contains(joined, sub) {
					t.Fatalf("expected output NOT to contain %q, got:\n%s", sub, joined)
				}
			}
		})
	}
}

func TestResolveModelTestInferenceURL(t *testing.T) {
	tests := []struct {
		name         string
		ep           *k8s.GatewayEndpointInfo
		fallbackPort int
		want         string
	}{
		{
			name:         "uses resolved inference URL",
			ep:           &k8s.GatewayEndpointInfo{InferenceURL: "http://172.18.0.2:31251/v1/chat/completions"},
			fallbackPort: 8080,
			want:         "http://172.18.0.2:31251/v1/chat/completions",
		},
		{
			name:         "falls back to localhost with provided port when nil",
			ep:           nil,
			fallbackPort: 9080,
			want:         "http://localhost:9080/v1/chat/completions",
		},
		{
			name:         "defaults fallback port to 8080",
			ep:           &k8s.GatewayEndpointInfo{},
			fallbackPort: 0,
			want:         "http://localhost:8080/v1/chat/completions",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveModelTestInferenceURL(tt.ep, tt.fallbackPort); got != tt.want {
				t.Fatalf("resolveModelTestInferenceURL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReorderFlagArgs(t *testing.T) {
	newFS := func() *flag.FlagSet {
		fs := flag.NewFlagSet("model add", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		fs.Bool("force", false, "")
		fs.Bool("verbose", false, "")
		fs.String("namespace", "oscar-svc", "")
		return fs
	}

	tests := []struct {
		name      string
		args      []string
		wantFlags []string
		wantPos   []string
	}{
		{
			name:      "value_flag_after_positional",
			args:      []string{"qwen2-5", "--namespace", "custom-ns"},
			wantFlags: []string{"--namespace", "custom-ns"},
			wantPos:   []string{"qwen2-5"},
		},
		{
			name:      "bool_flag_does_not_consume_positional",
			args:      []string{"--verbose", "qwen2-5", "--force"},
			wantFlags: []string{"--verbose", "--force"},
			wantPos:   []string{"qwen2-5"},
		},
		{
			name:      "double_dash_stops_flag_parsing",
			args:      []string{"--namespace", "custom-ns", "--", "--literal-model", "-other"},
			wantFlags: []string{"--namespace", "custom-ns"},
			wantPos:   []string{"--literal-model", "-other"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotFlags, gotPos := reorderFlagArgs(newFS(), tt.args)
			if strings.Join(gotFlags, "|") != strings.Join(tt.wantFlags, "|") {
				t.Fatalf("flags = %v, want %v", gotFlags, tt.wantFlags)
			}
			if strings.Join(gotPos, "|") != strings.Join(tt.wantPos, "|") {
				t.Fatalf("positional = %v, want %v", gotPos, tt.wantPos)
			}
		})
	}
}
