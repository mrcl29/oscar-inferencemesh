package k8s

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

type stubOscarClient struct {
	cluster domain.OscarClusterStatus
	svc     *domain.OscarServiceSummary
}

func (s stubOscarClient) GetClusterInfo(context.Context) domain.OscarClusterStatus {
	return s.cluster
}

func (s stubOscarClient) GetService(context.Context, string) (*domain.OscarServiceSummary, error) {
	return s.svc, nil
}

func (s stubOscarClient) ApplyScalingDecision(context.Context, domain.ScalingDecision) error {
	return nil
}

type stubDiscovery struct {
	endpoints []domain.WorkerEndpoint
	err       error
}

func (s stubDiscovery) ListEndpoints(context.Context, string) ([]domain.WorkerEndpoint, error) {
	return s.endpoints, s.err
}

func TestMeshInspectorReportsMissingGatewayAndDetectsReadyWorker(t *testing.T) {
	inspector := &MeshInspector{
		RunCommand: func(_ context.Context, name string, args ...string) ([]byte, error) {
			joined := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "config current-context"):
				return []byte("kind-oscar-test-n2r\n"), nil
			case strings.Contains(joined, "cluster-info"):
				return []byte("Kubernetes control plane is running at https://127.0.0.1:41207\n"), nil
			case strings.Contains(joined, "get llminferenceservice"):
				return []byte(`{"spec":{"replicas":1}}`), nil
			case strings.Contains(joined, "get pods -n oscar-svc -l app.kubernetes.io/name=qwen2-5-05b-instruct"):
				return []byte(`{"items":[{"metadata":{"name":"qwen2-5-05b-instruct-kserve-5bfdcbdfc-mfmqh","labels":{"app.kubernetes.io/component":"llminferenceservice-workload"}},"spec":{"nodeName":"oscar-test-n2r-control-plane"},"status":{"phase":"Running","podIP":"10.244.0.62","containerStatuses":[{"name":"main","ready":true},{"name":"modelcar","ready":true}]}}]}`), nil
			case strings.Contains(joined, "get endpointslices"):
				return []byte(`{"items":[{"endpoints":[{"addresses":["10.244.0.62"],"conditions":{"ready":true}}]}]}`), nil
			case strings.Contains(joined, "get deployment envoy-gateway -n envoy-gateway-system"):
				return []byte(`{"spec":{"replicas":1},"status":{"readyReplicas":1}}`), nil
			case strings.Contains(joined, "get deployment ai-gateway-controller -n envoy-ai-gateway-system"):
				return []byte(`{"spec":{"replicas":1},"status":{"readyReplicas":1}}`), nil
			case strings.Contains(joined, "get gateways -A"):
				return []byte(`{"items":[{"metadata":{"name":"traefik-gateway","namespace":"traefik"},"spec":{"gatewayClassName":"traefik"},"status":{"conditions":[{"type":"Programmed","status":"True"}]}}]}`), nil
			case strings.Contains(joined, "get svc -n envoy-gateway-system -l gateway.envoyproxy.io/owning-gateway-name=envoy-ai-gateway"):
				return []byte(`{"items":[]}`), nil
			case strings.Contains(joined, "get aigatewayroutes"):
				return []byte(`{"items":[]}`), nil
			case strings.Contains(joined, "get envoyextensionpolicy"):
				return []byte(`{"spec":{"targetRefs":[{"kind":"Gateway","name":"envoy-ai-gateway"}],"extProc":[{"failOpen":true,"backendRefs":[{"name":"oscar-inferencemesh-epp","port":9002}]}]}}`), nil
			case strings.Contains(joined, "get deployment oscar-inferencemesh-epp"):
				return []byte(`{"spec":{"replicas":1},"status":{"readyReplicas":1}}`), nil
			case strings.Contains(joined, "get pods -n oscar-svc -l app.kubernetes.io/name=oscar-inferencemesh-epp"):
				return []byte(`{"items":[{"metadata":{"name":"oscar-inferencemesh-epp-abc"},"status":{"phase":"Running","podIP":"10.244.0.34"}}]}`), nil
			default:
				return nil, fmt.Errorf("unexpected command: %s", joined)
			}
		},
		OscarClient: stubOscarClient{
			cluster: domain.OscarClusterStatus{
				Connected:       true,
				ClusterID:       "local",
				Endpoint:        "https://localhost.direct",
				AdapterMode:     "oscar-cli",
				RawServiceTable: []string{"NAME IMAGE CPU MEMORY", "qwen2-5-05b-instruct 0.2 256Mi"},
			},
			svc: &domain.OscarServiceSummary{Name: "qwen2-5-05b-instruct"},
		},
		EndpointDiscovery: stubDiscovery{
			endpoints: []domain.WorkerEndpoint{{Name: "qwen2-5-05b-instruct-kserve-5bfdcbdfc-mfmqh", Address: "10.244.0.62", Port: 8000, Ready: true}},
		},
		FetchEPPVerify: func(context.Context, string, string, int, bool) ([]byte, string, error) {
			return []byte(`{"status":"ok","mode":"composite_score","picker":{"total_requests_processed":0},"autoscaler":{"oscar_cluster":{"connected":false,"adapter_mode":"stub-no-cli","error":"oscar-cli binary not found in PATH"},"last_scaling_decision":{"action":"no_op","reason":"observed across 1 endpoint(s)"}}}`), "cluster svc/oscar-inferencemesh-epp", nil
		},
		CheckLocalTCP: func(string) bool { return true },
	}

	report := inspector.Inspect(context.Background(), StatusOptions{})

	if !report.KubeConnected {
		t.Fatalf("expected KubeConnected=true")
	}
	if !report.Oscar.TargetRegistered || len(report.Oscar.RegisteredServices) != 1 {
		t.Fatalf("unexpected OSCAR state: %+v", report.Oscar)
	}
	if report.Workload.ReadyWorkerCount != 1 || len(report.Workload.DiscoveredEndpoints) != 1 {
		t.Fatalf("expected 1 ready worker and 1 discovered endpoint, got ready=%d endpoints=%d",
			report.Workload.ReadyWorkerCount, len(report.Workload.DiscoveredEndpoints))
	}
	if report.Gateway.TargetGatewayExists {
		t.Fatalf("expected TargetGatewayExists=false when only traefik-gateway exists")
	}
	if !report.EPP.VerifyReachable || report.EPP.Verify == nil {
		t.Fatalf("expected EPP verify snapshot to be parsed")
	}

	failedComponents := map[string]bool{}
	for _, f := range report.Findings {
		if f.Severity == SeverityFail {
			failedComponents[f.Component] = true
		}
	}
	for _, want := range []string{"Gateway", "IngressPort", "AIGatewayRoute", "ExtensionPolicy"} {
		if !failedComponents[want] {
			t.Errorf("expected FAIL finding for component %q, findings=%+v", want, report.Findings)
		}
	}
}

func TestMeshInspectorReportsHealthyFullStack(t *testing.T) {
	inspector := &MeshInspector{
		RunCommand: func(_ context.Context, name string, args ...string) ([]byte, error) {
			joined := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "config current-context"):
				return []byte("kind-oscar-test-n2r\n"), nil
			case strings.Contains(joined, "cluster-info"):
				return []byte("Kubernetes control plane is running\n"), nil
			case strings.Contains(joined, "get llminferenceservice"):
				return []byte(`{"spec":{"replicas":1}}`), nil
			case strings.Contains(joined, "get pods -n oscar-svc -l app.kubernetes.io/name=qwen2-5-05b-instruct"):
				return []byte(`{"items":[{"metadata":{"name":"qwen-pod-1","labels":{"app.kubernetes.io/component":"llminferenceservice-workload"}},"status":{"phase":"Running","podIP":"10.244.0.62","containerStatuses":[{"name":"main","ready":true}]}}]}`), nil
			case strings.Contains(joined, "get endpointslices"):
				return []byte(`{"items":[{"endpoints":[{"addresses":["10.244.0.62"],"conditions":{"ready":true}}]}]}`), nil
			case strings.Contains(joined, "get deployment envoy-gateway"), strings.Contains(joined, "get deployment ai-gateway-controller"), strings.Contains(joined, "get deployment oscar-inferencemesh-epp"):
				return []byte(`{"spec":{"replicas":1},"status":{"readyReplicas":1}}`), nil
			case strings.Contains(joined, "get gateways -A"):
				return []byte(`{"items":[{"metadata":{"name":"envoy-ai-gateway","namespace":"oscar-svc"},"spec":{"gatewayClassName":"eg"},"status":{"conditions":[{"type":"Programmed","status":"True"}]}}]}`), nil
			case strings.Contains(joined, "get svc -n envoy-gateway-system -l gateway.envoyproxy.io/owning-gateway-name=envoy-ai-gateway"):
				return []byte(`{"items":[{"metadata":{"name":"envoy-oscar-svc-envoy-ai-gateway","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"NodePort","ports":[{"port":8080,"nodePort":31452}]}}]}`), nil
			case strings.Contains(joined, "get aigatewayroutes"):
				return []byte(`{"items":[{"metadata":{"name":"qwen-route","namespace":"oscar-svc"},"spec":{"parentRefs":[{"name":"envoy-ai-gateway"}],"rules":[{"matches":[{"headers":[{"name":"x-ai-eg-model","value":"qwen2-5-05b-instruct"}]}],"backendRefs":[{"name":"qwen2-5-05b-instruct-backend"}]}]},"status":{"conditions":[{"type":"Accepted","status":"True"}]}}]}`), nil
			case strings.Contains(joined, "get backends "):
				return []byte(`{"items":[{"metadata":{"name":"qwen2-5-05b-instruct-eg-backend"},"spec":{"endpoints":[{"fqdn":{"hostname":"qwen2-5-05b-instruct-kserve-workload-svc.oscar-svc.svc.cluster.local","port":8000}}]}}]}`), nil
			case strings.Contains(joined, "get aiservicebackends "):
				return []byte(`{"items":[{"metadata":{"name":"qwen2-5-05b-instruct-backend"},"spec":{"backendRef":{"name":"qwen2-5-05b-instruct-eg-backend"}}}]}`), nil
			case strings.Contains(joined, "get deployment -n envoy-gateway-system"):
				return []byte(`{"items":[{"spec":{"replicas":1},"status":{"readyReplicas":1}}]}`), nil
			case strings.Contains(joined, "get llminferenceservices "):
				return []byte(`{"items":[{"metadata":{"name":"qwen2-5-05b-instruct"}}]}`), nil
			case strings.Contains(joined, "get envoyextensionpolicy"):
				return []byte(`{"spec":{"targetRefs":[{"kind":"Gateway","name":"envoy-ai-gateway"}],"extProc":[{"failOpen":true,"backendRefs":[{"name":"oscar-inferencemesh-epp","port":9002}]}]},"status":{"ancestors":[{"conditions":[{"type":"Accepted","status":"True"}]}]}}`), nil
			case strings.Contains(joined, "get pods -n oscar-svc -l app.kubernetes.io/name=oscar-inferencemesh-epp"):
				return []byte(`{"items":[{"metadata":{"name":"epp-pod"},"status":{"phase":"Running","podIP":"10.244.0.34"}}]}`), nil
			default:
				return []byte(`{}`), nil
			}
		},
		OscarClient: stubOscarClient{
			cluster: domain.OscarClusterStatus{
				Connected:       true,
				ClusterID:       "local",
				AdapterMode:     "oscar-cli",
				RawServiceTable: []string{"qwen2-5-05b-instruct 0.2 256Mi"},
			},
			svc: &domain.OscarServiceSummary{Name: "qwen2-5-05b-instruct"},
		},
		EndpointDiscovery: stubDiscovery{
			endpoints: []domain.WorkerEndpoint{{Name: "qwen-pod-1", Address: "10.244.0.62", Port: 8000, Ready: true}},
		},
		FetchEPPVerify: func(context.Context, string, string, int, bool) ([]byte, string, error) {
			return []byte(`{"status":"ok","mode":"composite_score","picker":{"total_requests_processed":2},"autoscaler":{"oscar_cluster":{"connected":true,"adapter_mode":"oscar-cli"},"last_scaling_decision":{"action":"no_op","reason":"ok"}}}`), "local (127.0.0.1:9091)", nil
		},
		CheckLocalTCP: func(string) bool { return true },
	}

	report := inspector.Inspect(context.Background(), StatusOptions{})
	if len(report.ConnectedModels) != 1 {
		t.Fatalf("expected 1 connected model, got %d", len(report.ConnectedModels))
	}
	cm := report.ConnectedModels[0]
	if cm.ModelName != "qwen2-5-05b-instruct" || cm.ReadyWorkers != 1 || cm.BackendTarget != "qwen2-5-05b-instruct-kserve-workload-svc.oscar-svc.svc.cluster.local:8000" {
		t.Fatalf("unexpected connected model summary: %+v", cm)
	}
	for _, f := range report.Findings {
		if f.Severity == SeverityFail || f.Severity == SeverityWarn {
			t.Errorf("expected no FAIL/WARN findings for healthy stack, got %+v", f)
		}
	}
}

func TestMeshInspectorResolvesInferencePoolBackendTarget(t *testing.T) {
	inspector := &MeshInspector{
		RunCommand: func(_ context.Context, name string, args ...string) ([]byte, error) {
			joined := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "get backends "):
				return []byte(`{"items":[]}`), nil
			case strings.Contains(joined, "get aiservicebackends "):
				return []byte(`{"items":[]}`), nil
			case strings.Contains(joined, "get inferencepools "):
				return []byte(`{"items":[{"metadata":{"name":"qwen2-5-05b-instruct-pool"},"spec":{"targetPorts":[{"number":8000}],"endpointPickerRef":{"name":"oscar-inferencemesh-epp","port":{"number":9002}}}}]}`), nil
			default:
				return []byte(`{}`), nil
			}
		},
	}

	targets := inspector.resolveBackendTargets(context.Background(), "oscar-svc", nil)
	got := targets["qwen2-5-05b-instruct-pool"]
	want := "InferencePool/qwen2-5-05b-instruct-pool (port=8000, epp=oscar-inferencemesh-epp:9002)"
	if got != want {
		t.Fatalf("got InferencePool target %q, want %q", got, want)
	}

	report := &MeshStatusReport{
		KubeConnected: true,
		Oscar:         OscarStatusSection{Connected: true, TargetRegistered: true, RegisteredServices: []string{"qwen2-5-05b-instruct"}},
		Workload: ModelWorkloadStatus{
			LLMServiceExists:    true,
			ReadyWorkerCount:    1,
			TotalWorkerCount:    1,
			DiscoveredEndpoints: []domain.WorkerEndpoint{{Name: "w1", Address: "10.244.0.62", Port: 8000, Ready: true}},
		},
		Gateway: GatewayStatusSection{
			EnvoyControllerStatus:     "Available (1/1)",
			AIGatewayControllerStatus: "Available (1/1)",
			DataPlaneStatus:           "Available (1/1)",
			TargetGatewayExists:       true,
			GatewayService:            "envoy-gateway-system/envoy-oscar-svc (NodePort, port 8080 -> nodePort 31452)",
			LocalGatewayPortOpen:      true,
			AIGatewayRoutes:           []RouteSummary{{Name: "qwen-ai-route", Accepted: "True"}},
			ExtensionPolicy:           ExtensionPolicySummary{Exists: false, Name: "envoy-ai-gateway-epp-ext-proc"},
		},
		ConnectedModels: []ConnectedModelSummary{
			{ModelName: "qwen2-5-05b-instruct", RouteName: "qwen-ai-route", BackendTarget: want},
		},
		EPP: EPPStatusSection{
			ReadyReplicas: 1, DesiredReplicas: 1, VerifyReachable: true,
			Verify: func() *EPPVerifySnapshot {
				v := &EPPVerifySnapshot{Mode: "composite_score"}
				v.Autoscaler.OscarCluster.Connected = true
				return v
			}(),
		},
	}
	for _, f := range buildDiagnosticFindings(StatusOptions{Namespace: "oscar-svc", GatewayPort: 8080, ExtensionPolicyName: "envoy-ai-gateway-epp-ext-proc"}, report) {
		if f.Severity == SeverityFail || f.Severity == SeverityWarn {
			t.Errorf("expected no FAIL/WARN findings for InferencePool without ExtensionPolicy, got %+v", f)
		}
	}
}

func TestMeshInspectorReportsMissingAIGatewayCRDs(t *testing.T) {
	inspector := &MeshInspector{
		RunCommand: func(_ context.Context, name string, args ...string) ([]byte, error) {
			joined := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "config current-context"):
				return []byte("kind-oscar-test-n2r\n"), nil
			case strings.Contains(joined, "cluster-info"):
				return []byte("Kubernetes control plane is running\n"), nil
			case strings.Contains(joined, "get aigatewayroutes"):
				return []byte(`Error from server (NotFound): the server could not find the requested resource (get aigatewayroutes.aigateway.envoyproxy.io)`), fmt.Errorf("exit status 1")
			case strings.Contains(joined, "get aiservicebackends "):
				return []byte(`Error from server (NotFound): the server could not find the requested resource (get aiservicebackends.aigateway.envoyproxy.io)`), fmt.Errorf("exit status 1")
			case strings.Contains(joined, "get deployment envoy-gateway"), strings.Contains(joined, "get deployment ai-gateway-controller"), strings.Contains(joined, "get deployment oscar-inferencemesh-epp"):
				return []byte(`{"spec":{"replicas":1},"status":{"readyReplicas":1}}`), nil
			case strings.Contains(joined, "get gateways -A"):
				return []byte(`{"items":[{"metadata":{"name":"envoy-ai-gateway","namespace":"oscar-svc"}}]}`), nil
			default:
				return []byte(`{}`), nil
			}
		},
		CheckLocalTCP: func(string) bool { return true },
	}

	report := inspector.Inspect(context.Background(), StatusOptions{})
	if !report.Gateway.AIGatewayCRDsMissing {
		t.Fatal("expected AIGatewayCRDsMissing=true")
	}

	var foundCRDFAIL bool
	for _, f := range report.Findings {
		if f.Component == "AIGatewayCRDs" && f.Severity == SeverityFail {
			foundCRDFAIL = true
		}
	}
	if !foundCRDFAIL {
		t.Fatalf("expected FAIL finding for AIGatewayCRDs, got %+v", report.Findings)
	}
}

func TestMeshInspectorGatewayServiceDiscovery(t *testing.T) {
	tests := []struct {
		name           string
		svcJSON        string
		wantService    string
		wantIngressErr bool
	}{
		{
			name:           "auto-assigned NodePort",
			svcJSON:        `{"items":[{"metadata":{"name":"envoy-gw-svc","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"NodePort","ports":[{"port":8080,"nodePort":31452}]}}]}`,
			wantService:    "envoy-gateway-system/envoy-gw-svc (NodePort, port 8080 -> nodePort 31452)",
			wantIngressErr: false,
		},
		{
			name:           "LoadBalancer with external IP",
			svcJSON:        `{"items":[{"metadata":{"name":"envoy-gw-svc","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"LoadBalancer","ports":[{"port":8080}]},"status":{"loadBalancer":{"ingress":[{"ip":"203.0.113.10"}]}}}]}`,
			wantService:    "envoy-gateway-system/envoy-gw-svc (LoadBalancer, 203.0.113.10:8080)",
			wantIngressErr: false,
		},
		{
			name:           "LoadBalancer pending external IP",
			svcJSON:        `{"items":[{"metadata":{"name":"envoy-gw-svc","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"LoadBalancer","ports":[{"port":8080}]}}]}`,
			wantService:    "envoy-gateway-system/envoy-gw-svc (LoadBalancer, external=pending, port 8080)",
			wantIngressErr: false,
		},
		{
			name:           "ClusterIP service",
			svcJSON:        `{"items":[{"metadata":{"name":"envoy-gw-svc","namespace":"envoy-gateway-system","labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"type":"ClusterIP","clusterIP":"10.96.0.42","ports":[{"port":8080}]}}]}`,
			wantService:    "envoy-gateway-system/envoy-gw-svc (ClusterIP, 10.96.0.42:8080)",
			wantIngressErr: false,
		},
		{
			name:           "missing service",
			svcJSON:        `{"items":[]}`,
			wantService:    "",
			wantIngressErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inspector := &MeshInspector{
				RunCommand: func(_ context.Context, name string, args ...string) ([]byte, error) {
					joined := name + " " + strings.Join(args, " ")
					switch {
					case strings.Contains(joined, "get svc -n envoy-gateway-system -l gateway.envoyproxy.io/owning-gateway-name=envoy-ai-gateway"):
						return []byte(tt.svcJSON), nil
					case strings.Contains(joined, "get gateways -A"):
						return []byte(`{"items":[{"metadata":{"name":"envoy-ai-gateway","namespace":"oscar-svc"},"spec":{"gatewayClassName":"eg"},"status":{"conditions":[{"type":"Programmed","status":"True"}]}}]}`), nil
					default:
						return []byte(`{}`), nil
					}
				},
				CheckLocalTCP: func(string) bool { return true },
			}

			report := inspector.Inspect(context.Background(), StatusOptions{
				Namespace:   "oscar-svc",
				GatewayName: "envoy-ai-gateway",
				GatewayPort: 8080,
			})
			if report.Gateway.GatewayService != tt.wantService {
				t.Fatalf("GatewayService = %q, want %q", report.Gateway.GatewayService, tt.wantService)
			}

			var hasIngressFail bool
			for _, f := range report.Findings {
				if f.Component == "IngressPort" && f.Severity == SeverityFail {
					hasIngressFail = true
				}
			}
			if hasIngressFail != tt.wantIngressErr {
				t.Fatalf("IngressPort FAIL = %v, want %v (findings=%+v)", hasIngressFail, tt.wantIngressErr, report.Findings)
			}
		})
	}
}

func TestMeshInspectorResolvesActiveGatewayModelAndMultiModelEPPTargets(t *testing.T) {
	inspector := &MeshInspector{
		RunCommand: func(_ context.Context, name string, args ...string) ([]byte, error) {
			joined := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "config current-context"):
				return []byte("kind-oscar-test\n"), nil
			case strings.Contains(joined, "cluster-info"):
				return []byte("Kubernetes control plane is running\n"), nil
			case strings.Contains(joined, "get aigatewayroutes"):
				return []byte(`{"items":[
					{"metadata":{"name":"qwen-ai-route","namespace":"oscar-svc"},"spec":{"parentRefs":[{"name":"envoy-ai-gateway"}],"rules":[{"matches":[{"headers":[{"name":"x-ai-eg-model","value":"qwen2-5-05b-instruct"}]}],"backendRefs":[{"name":"qwen2-5-05b-instruct-pool"}]}]},"status":{"conditions":[{"type":"Accepted","status":"True"}]}},
					{"metadata":{"name":"mistral-ai-route","namespace":"oscar-svc"},"spec":{"parentRefs":[{"name":"envoy-ai-gateway"}],"rules":[{"matches":[{"headers":[{"name":"x-ai-eg-model","value":"mistral-7b"}]}],"backendRefs":[{"name":"mistral-7b-pool"}]}]},"status":{"conditions":[{"type":"Accepted","status":"True"}]}}
				]}`), nil
			case strings.Contains(joined, "get deployment envoy-gateway"), strings.Contains(joined, "get deployment ai-gateway-controller"), strings.Contains(joined, "get deployment oscar-inferencemesh-epp"):
				return []byte(`{"spec":{"replicas":1},"status":{"readyReplicas":1}}`), nil
			case strings.Contains(joined, "get gateways -A"):
				return []byte(`{"items":[{"metadata":{"name":"envoy-ai-gateway","namespace":"oscar-svc"},"spec":{"gatewayClassName":"eg"},"status":{"conditions":[{"type":"Programmed","status":"True"}]}}]}`), nil
			case strings.Contains(joined, "get pods -n oscar-svc -l app.kubernetes.io/name=qwen2-5-05b-instruct"):
				return []byte(`{"items":[{"metadata":{"name":"qwen-pod-1","labels":{"app.kubernetes.io/component":"llminferenceservice-workload"}},"status":{"phase":"Running","podIP":"10.244.0.62","containerStatuses":[{"name":"main","ready":true}]}}]}`), nil
			case strings.Contains(joined, "get pods -n oscar-svc -l app.kubernetes.io/name=mistral-7b"):
				return []byte(`{"items":[{"metadata":{"name":"mistral-pod-1","labels":{"app.kubernetes.io/component":"llminferenceservice-workload"}},"status":{"phase":"Running","podIP":"10.244.0.63","containerStatuses":[{"name":"main","ready":true}]}}]}`), nil
			case strings.Contains(joined, "get llminferenceservice qwen2-5-05b-instruct"):
				return []byte(`{"spec":{"replicas":1}}`), nil
			case strings.Contains(joined, "get llminferenceservice mistral-7b"):
				return []byte(`{"spec":{"replicas":1}}`), nil
			case strings.Contains(joined, "get pods -n oscar-svc -l app.kubernetes.io/name=oscar-inferencemesh-epp"):
				return []byte(`{"items":[{"metadata":{"name":"epp-pod"},"status":{"phase":"Running","podIP":"10.244.0.34"}}]}`), nil
			default:
				return []byte(`{"items":[]}`), nil
			}
		},
		OscarClient: stubOscarClient{
			cluster: domain.OscarClusterStatus{
				Connected:       true,
				ClusterID:       "local",
				AdapterMode:     "oscar-rest",
				RawServiceTable: []string{"qwen2-5-05b-instruct", "mistral-7b"},
			},
			svc: &domain.OscarServiceSummary{Name: "qwen2-5-05b-instruct", MinReplicas: 0, MaxReplicas: 2, ScaleBoundsConfigured: true, ScaleSource: "kserve"},
		},
		EndpointDiscovery: stubDiscovery{
			endpoints: []domain.WorkerEndpoint{{Name: "qwen-pod-1", Address: "10.244.0.62", Port: 8000, Ready: true}},
		},
		FetchEPPVerify: func(context.Context, string, string, int, bool) ([]byte, string, error) {
			return []byte(`{"status":"ok","mode":"least_kv_cache","autoscaler":{"dynamic_model_discovery":true,"connected_models":["mistral-7b","qwen2-5-05b-instruct"],"oscar_cluster":{"connected":true,"adapter_mode":"oscar-rest"},"last_scaling_decision":{"action":"no_op","reason":"steady"}}}`), "cluster", nil
		},
		CheckLocalTCP: func(string) bool { return true },
	}

	report := inspector.Inspect(context.Background(), StatusOptions{
		Namespace:     "oscar-svc",
		ModelName:     "llama-3-8b",
		ExplicitModel: false,
	})
	if report.ModelName != "qwen2-5-05b-instruct" {
		t.Fatalf("expected stale non-explicit model 'llama-3-8b' to resolve to 'qwen2-5-05b-instruct', got %q", report.ModelName)
	}
	if len(report.ConnectedModels) != 2 {
		t.Fatalf("expected 2 connected models, got %d", len(report.ConnectedModels))
	}
	for _, cm := range report.ConnectedModels {
		if !cm.IsEPPDefaultTarget {
			t.Fatalf("expected multi-model dynamic EPP to mark %q as EPP target, got %+v", cm.ModelName, cm)
		}
	}
}

func TestMeshInspector_HeaderFilterTargetResetRouterLabelAndNamespaceMatch(t *testing.T) {
	inspector := &MeshInspector{
		RunCommand: func(_ context.Context, name string, args ...string) ([]byte, error) {
			joined := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "config current-context"):
				return []byte("kind-test\n"), nil
			case strings.Contains(joined, "cluster-info"):
				return []byte("ok\n"), nil
			case strings.Contains(joined, "get gateways -A"):
				return []byte(`{"items":[{"metadata":{"name":"envoy-ai-gateway","namespace":"oscar-svc"}}]}`), nil
			case strings.Contains(joined, "get deployment -n envoy-gateway-system"):
				return []byte(`{"items":[
					{"metadata":{"labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"other-ns"}},"spec":{"replicas":1},"status":{"readyReplicas":0}},
					{"metadata":{"labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"oscar-svc"}},"spec":{"replicas":1},"status":{"readyReplicas":1}}
				]}`), nil
			case strings.Contains(joined, "get aigatewayroutes"):
				return []byte(`{"items":[{"metadata":{"name":"r1","namespace":"oscar-svc"},"spec":{"rules":[{"matches":[{"headers":[
					{"name":"x-tenant-id","value":"not-a-model"},
					{"name":" X-Ai-Eg-Model ","value":"qwen2-5-05b-instruct"}
				]}],"backendRefs":[{"name":"qwen-pool"}]}]}}]} `), nil
			case strings.Contains(joined, "get envoyextensionpolicy"):
				// Default gateway envoy-ai-gateway exists, but this policy points to missing-gw.
				return []byte(`{"spec":{"targetRefs":[{"kind":"Gateway","name":"missing-gw"}]}}`), nil
			case strings.Contains(joined, "get pods -n oscar-svc -l app.kubernetes.io/name=qwen2-5-05b-instruct"):
				return []byte(`{"items":[{"metadata":{"name":"sched-pod","labels":{"kserve.io/component":"router-scheduler"}},"status":{"phase":"Running","containerStatuses":[{"name":"router","ready":true}]}}]}`), nil
			default:
				return []byte(`{"items":[]}`), nil
			}
		},
		CheckLocalTCP: func(string) bool { return true },
	}

	report := inspector.Inspect(context.Background(), StatusOptions{
		Namespace:   "oscar-svc",
		GatewayName: "envoy-ai-gateway",
	})

	if report.Gateway.DataPlaneStatus != "Available (1/1)" {
		t.Fatalf("expected matching namespace deployment Available (1/1), got %q", report.Gateway.DataPlaneStatus)
	}
	if len(report.Gateway.AIGatewayRoutes) != 1 || len(report.Gateway.AIGatewayRoutes[0].Models) != 1 || report.Gateway.AIGatewayRoutes[0].Models[0] != "qwen2-5-05b-instruct" {
		t.Fatalf("expected only x-ai-eg-model header matched, got %+v", report.Gateway.AIGatewayRoutes)
	}
	if report.Gateway.ExtensionPolicy.TargetExists {
		t.Fatalf("expected TargetExists=false when ExtensionPolicy targets missing-gw, got %+v", report.Gateway.ExtensionPolicy)
	}
	if report.Workload.RouterScheduler == nil || report.Workload.RouterScheduler.Name != "sched-pod" {
		t.Fatalf("expected kserve.io/component=router-scheduler detected, got %+v", report.Workload.RouterScheduler)
	}
}

func TestMeshInspector_DeploymentReadySummaryFallbackUnlabeled(t *testing.T) {
	inspector := &MeshInspector{
		RunCommand: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			return []byte(`{"items":[
				{"metadata":{"labels":{"gateway.envoyproxy.io/owning-gateway-namespace":"other-ns"}},"spec":{"replicas":1},"status":{"readyReplicas":0}},
				{"metadata":{},"spec":{"replicas":2},"status":{"readyReplicas":2}}
			]}`), nil
		},
	}
	got := inspector.deploymentReadySummaryByLabel(context.Background(), "envoy-gateway-system", "app=envoy", "oscar-svc")
	if got != "Available (2/2)" {
		t.Fatalf("expected unlabeled fallback Available (2/2), got %q", got)
	}
}

func TestHTTPGetWithTimeout_RejectsOversizedBody(t *testing.T) {
	oversized := strings.Repeat("x", maxVerifyResponseBytes+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(oversized))
	}))
	defer srv.Close()

	if _, err := httpGetWithTimeout(context.Background(), srv.URL, 2*time.Second); err == nil {
		t.Fatalf("expected error for response body exceeding %d bytes", maxVerifyResponseBytes)
	}
}
