package k8s

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestParseDockerPortHostAddr(t *testing.T) {
	tests := []struct {
		name     string
		out      string
		wantHost string
		wantPort string
		wantOK   bool
	}{
		{
			name:     "loopback IPv4",
			out:      "127.0.0.1:8080\n",
			wantHost: "127.0.0.1",
			wantPort: "8080",
			wantOK:   true,
		},
		{
			name:     "wildcard IPv4 normalizes to loopback",
			out:      "0.0.0.0:9080\n",
			wantHost: "127.0.0.1",
			wantPort: "9080",
			wantOK:   true,
		},
		{
			name:     "prefers IPv4 over IPv6 on multi-line output",
			out:      "[::]:8080\n127.0.0.1:8080\n",
			wantHost: "127.0.0.1",
			wantPort: "8080",
			wantOK:   true,
		},
		{
			name:     "wildcard IPv6 normalizes to loopback",
			out:      "[::]:8080\n",
			wantHost: "127.0.0.1",
			wantPort: "8080",
			wantOK:   true,
		},
		{
			name:   "empty output",
			out:    "\n  \n",
			wantOK: false,
		},
		{
			name:   "invalid line",
			out:    "not-a-host-port\n",
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, p, ok := parseDockerPortHostAddr(tt.out)
			if ok != tt.wantOK || h != tt.wantHost || p != tt.wantPort {
				t.Fatalf("parseDockerPortHostAddr(%q) = (%q, %q, %v), want (%q, %q, %v)",
					tt.out, h, p, ok, tt.wantHost, tt.wantPort, tt.wantOK)
			}
		})
	}
}

func TestResolveGatewayEndpoint(t *testing.T) {
	tests := []struct {
		name               string
		runner             func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
		dialErr            error
		wantErr            bool
		wantURL            string
		wantInferenceURL   string
		wantKindHostMapped bool
		wantReachTested    bool
		wantReachable      bool
		wantPortForward    string
	}{
		{
			name: "Kind NodePort with Docker host mapping",
			runner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				cmd := name + " " + strings.Join(args, " ")
				switch {
				case strings.Contains(cmd, "get svc -n envoy-gateway-system"):
					return []byte(`{"items":[{"metadata":{"name":"envoy-oscar-svc-gw","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"NodePort","ports":[{"port":8080,"nodePort":30880}]}}]}`), nil
				case cmd == "kubectl config current-context":
					return []byte("kind-oscar-dev\n"), nil
				case cmd == "kind get clusters":
					return []byte("oscar-dev\n"), nil
				case cmd == "kind get nodes --name oscar-dev":
					return []byte("oscar-dev-control-plane\n"), nil
				case cmd == "docker port oscar-dev-control-plane 30880/tcp":
					return []byte("127.0.0.1:8080\n"), nil
				}
				return nil, errors.New("unexpected command: " + cmd)
			},
			wantURL:            "http://127.0.0.1:8080",
			wantInferenceURL:   "http://127.0.0.1:8080/v1/chat/completions",
			wantKindHostMapped: true,
			wantReachTested:    true,
			wantReachable:      true,
			wantPortForward:    "kubectl -n envoy-gateway-system port-forward svc/envoy-oscar-svc-gw 8080:8080",
		},
		{
			name: "Kind NodePort without Docker host mapping falls back to Gateway status address",
			runner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				cmd := name + " " + strings.Join(args, " ")
				switch {
				case strings.Contains(cmd, "get svc -n envoy-gateway-system"):
					return []byte(`{"items":[{"metadata":{"name":"envoy-oscar-svc-gw","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"NodePort","ports":[{"port":8080,"nodePort":31251}]}}]}`), nil
				case cmd == "kubectl config current-context":
					return []byte("kind-oscar-dev\n"), nil
				case cmd == "kind get clusters":
					return []byte("oscar-dev\n"), nil
				case cmd == "kind get nodes --name oscar-dev":
					return []byte("oscar-dev-control-plane\n"), nil
				case cmd == "docker port oscar-dev-control-plane 31251/tcp":
					return nil, errors.New("no public port")
				case strings.Contains(cmd, "get gateway envoy-ai-gateway -n oscar-svc"):
					return []byte(`{"status":{"addresses":[{"value":"172.18.0.2"}]}}`), nil
				}
				return nil, errors.New("unexpected command: " + cmd)
			},
			wantURL:            "http://172.18.0.2:31251",
			wantInferenceURL:   "http://172.18.0.2:31251/v1/chat/completions",
			wantKindHostMapped: false,
			wantReachTested:    true,
			wantReachable:      true,
			wantPortForward:    "kubectl -n envoy-gateway-system port-forward svc/envoy-oscar-svc-gw 8080:8080",
		},
		{
			name: "non-Kind NodePort with empty Gateway status falls back to Ready node ExternalIP",
			runner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				cmd := name + " " + strings.Join(args, " ")
				switch {
				case strings.Contains(cmd, "get svc -n envoy-gateway-system"):
					return []byte(`{"items":[{"metadata":{"name":"envoy-oscar-svc-gw","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"NodePort","ports":[{"port":8080,"nodePort":31500}]}}]}`), nil
				case cmd == "kubectl config current-context":
					return []byte("prod-cluster\n"), nil
				case strings.Contains(cmd, "get gateway envoy-ai-gateway -n oscar-svc"):
					return []byte(`{"status":{}}`), nil
				case cmd == "kubectl get nodes -o json":
					return []byte(`{"items":[{"status":{"conditions":[{"type":"Ready","status":"True"}],"addresses":[{"type":"InternalIP","address":"10.0.0.5"},{"type":"ExternalIP","address":"203.0.113.42"}]}}]}`), nil
				}
				return nil, errors.New("unexpected command: " + cmd)
			},
			wantURL:          "http://203.0.113.42:31500",
			wantInferenceURL: "http://203.0.113.42:31500/v1/chat/completions",
			wantReachTested:  true,
			wantReachable:    true,
			wantPortForward:  "kubectl -n envoy-gateway-system port-forward svc/envoy-oscar-svc-gw 8080:8080",
		},
		{
			name: "LoadBalancer with ingress IP",
			runner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				cmd := name + " " + strings.Join(args, " ")
				if strings.Contains(cmd, "get svc -n envoy-gateway-system") {
					return []byte(`{"items":[{"metadata":{"name":"envoy-oscar-svc-gw","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"LoadBalancer","ports":[{"port":8080}]},"status":{"loadBalancer":{"ingress":[{"ip":"203.0.113.10"}]}}}]}`), nil
				}
				return nil, errors.New("unexpected command: " + cmd)
			},
			wantURL:          "http://203.0.113.10:8080",
			wantInferenceURL: "http://203.0.113.10:8080/v1/chat/completions",
			wantReachTested:  true,
			wantReachable:    true,
			wantPortForward:  "kubectl -n envoy-gateway-system port-forward svc/envoy-oscar-svc-gw 8080:8080",
		},
		{
			name: "LoadBalancer pending ingress returns empty URL with port-forward hint",
			runner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				cmd := name + " " + strings.Join(args, " ")
				switch {
				case strings.Contains(cmd, "get svc -n envoy-gateway-system"):
					return []byte(`{"items":[{"metadata":{"name":"envoy-oscar-svc-gw","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"LoadBalancer","ports":[{"port":8080}]},"status":{"loadBalancer":{}}}]}`), nil
				case strings.Contains(cmd, "get gateway envoy-ai-gateway -n oscar-svc"):
					return []byte(`{"status":{}}`), nil
				}
				return nil, errors.New("unexpected command: " + cmd)
			},
			wantURL:          "",
			wantInferenceURL: "",
			wantReachTested:  false,
			wantPortForward:  "kubectl -n envoy-gateway-system port-forward svc/envoy-oscar-svc-gw 8080:8080",
		},
		{
			name: "ClusterIP returns in-cluster DNS and port-forward hint without TCP probe",
			runner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				cmd := name + " " + strings.Join(args, " ")
				if strings.Contains(cmd, "get svc -n envoy-gateway-system") {
					return []byte(`{"items":[{"metadata":{"name":"envoy-oscar-svc-gw","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"ClusterIP","clusterIP":"10.96.1.2","ports":[{"port":8080}]}}]}`), nil
				}
				return nil, errors.New("unexpected command: " + cmd)
			},
			dialErr:          errors.New("must not be called for ClusterIP"),
			wantURL:          "http://envoy-oscar-svc-gw.envoy-gateway-system.svc.cluster.local:8080",
			wantInferenceURL: "http://envoy-oscar-svc-gw.envoy-gateway-system.svc.cluster.local:8080/v1/chat/completions",
			wantReachTested:  false,
			wantPortForward:  "kubectl -n envoy-gateway-system port-forward svc/envoy-oscar-svc-gw 8080:8080",
		},
		{
			name: "unreachable TCP dial marks Reachable false and keeps port-forward hint",
			runner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				cmd := name + " " + strings.Join(args, " ")
				if strings.Contains(cmd, "get svc -n envoy-gateway-system") {
					return []byte(`{"items":[{"metadata":{"name":"envoy-oscar-svc-gw","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"LoadBalancer","ports":[{"port":8080}]},"status":{"loadBalancer":{"ingress":[{"ip":"198.51.100.7"}]}}}]}`), nil
				}
				return nil, errors.New("unexpected command: " + cmd)
			},
			dialErr:          errors.New("connection refused"),
			wantURL:          "http://198.51.100.7:8080",
			wantInferenceURL: "http://198.51.100.7:8080/v1/chat/completions",
			wantReachTested:  true,
			wantReachable:    false,
			wantPortForward:  "kubectl -n envoy-gateway-system port-forward svc/envoy-oscar-svc-gw 8080:8080",
		},
		{
			name: "missing Envoy Service returns error",
			runner: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				return []byte(`{"items":[]}`), nil
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := &DefaultKubeDeployer{
				CommandRunner: tt.runner,
				DialTCP: func(ctx context.Context, address string) error {
					return tt.dialErr
				},
			}
			got, err := d.ResolveGatewayEndpoint(context.Background(), GatewayDataPlaneOptions{
				GatewayName:      "envoy-ai-gateway",
				GatewayNamespace: "oscar-svc",
				GatewayPort:      8080,
			})
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.URL != tt.wantURL {
				t.Fatalf("URL = %q, want %q", got.URL, tt.wantURL)
			}
			if got.InferenceURL != tt.wantInferenceURL {
				t.Fatalf("InferenceURL = %q, want %q", got.InferenceURL, tt.wantInferenceURL)
			}
			if got.KindHostMapped != tt.wantKindHostMapped {
				t.Fatalf("KindHostMapped = %v, want %v", got.KindHostMapped, tt.wantKindHostMapped)
			}
			if got.ReachabilityTested != tt.wantReachTested {
				t.Fatalf("ReachabilityTested = %v, want %v", got.ReachabilityTested, tt.wantReachTested)
			}
			if got.Reachable != tt.wantReachable {
				t.Fatalf("Reachable = %v, want %v", got.Reachable, tt.wantReachable)
			}
			if got.PortForwardHint != tt.wantPortForward {
				t.Fatalf("PortForwardHint = %q, want %q", got.PortForwardHint, tt.wantPortForward)
			}
		})
	}
}
