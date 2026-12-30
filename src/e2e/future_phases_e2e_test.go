//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/application"
	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/extproc"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/k8s"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/metrics"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/oscar"
)

// TestE2E_06_ActiveAutoscalingAndCooldown verifies Phase 4.1 (FG-05) active threshold
// autoscaling, cooldown behavior, and reconciliation error surfacing.
func TestE2E_06_ActiveAutoscalingAndCooldown(t *testing.T) {
	t.Run("scale_up_on_high_saturation_triggers_oscar_put", func(t *testing.T) {
		satWorker := newMockVLLMWorker(t, "sat-0", 0.95, 8, 4)
		mockOsc := newMockOscarServer(t, false, "local", map[string]map[string]any{
			"qwen2-5-05b-instruct": {
				"name":       "qwen2-5-05b-instruct",
				"cluster_id": "local",
				"model_serving": map[string]any{
					"llm_inference": map[string]any{"source": "oci://example/qwen", "min_scale": 1, "max_scale": 4},
				},
			},
		})
		settings := config.Settings{
			ModelName:                 "qwen2-5-05b-instruct",
			Namespace:                 "oscar-svc",
			OscarEndpoint:             mockOsc.server.URL,
			OscarClusterID:            "local",
			MetricsScrapeTimeout:      time.Second,
			MetricsMaxAge:             10 * time.Second,
			KVCacheUpscaleThreshold:   0.80,
			WaitingQueueUpscaleThresh: 5,
		}
		disc := &staticDiscovery{endpoints: []domain.WorkerEndpoint{satWorker.endpoint(settings.ModelName)}}
		collector := metrics.NewVllmPrometheusAdapter(settings)
		t.Cleanup(collector.Close)
		policy := application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
			KVCacheUpscaleThreshold:   settings.KVCacheUpscaleThreshold,
			WaitingQueueUpscaleThresh: settings.WaitingQueueUpscaleThresh,
			MetricsMaxAge:             settings.MetricsMaxAge,
		})
		orch := application.NewAutoscalerOrchestrator(
			settings.ModelName,
			disc,
			collector,
			policy,
			oscar.NewControlPlaneAdapter(settings),
		)

		dec := orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionScaleUp || !dec.Applied {
			t.Fatalf("expected applied scale_up on high saturation, got %+v", dec)
		}
		if got := mockOsc.getPutCalls(); got != 1 {
			t.Fatalf("expected 1 OSCAR PUT call on scale_up, got %d", got)
		}
	})

	t.Run("epp_self_check_stdout_json_reports_active_autoscaler", func(t *testing.T) {
		_, epp := buildBinariesOnce(t)
		mockOsc := newMockOscarServer(t, false, "local", map[string]map[string]any{
			"qwen2-5-05b-instruct": {
				"name":       "qwen2-5-05b-instruct",
				"cluster_id": "local",
				"model_serving": map[string]any{
					"llm_inference": map[string]any{"source": "oci://example/qwen", "min_scale": 1, "max_scale": 4},
				},
			},
		})
		tmpDir := t.TempDir()
		env := []string{
			"OSCAR_IM_CONFIG=" + filepath.Join(tmpDir, "config.yaml"),
			"KUBECONFIG=" + filepath.Join(tmpDir, "nonexistent-kubeconfig"),
			"EPP_MODEL_NAME=qwen2-5-05b-instruct",
			"EPP_AUTOSCALER_MODE=active",
			"EPP_KV_CACHE_THRESHOLD=0.80",
			"EPP_QUEUE_THRESHOLD=5",
			"OSCAR_ENDPOINT=" + mockOsc.server.URL,
			"OSCAR_CLUSTER_ID=local",
		}
		stdout, stderr, err := runBinarySplit(t, epp, env, "--self-check")
		if err != nil {
			t.Fatalf("--self-check failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
		}
		var report extproc.VerificationReport
		if err := json.Unmarshal([]byte(stdout), &report); err != nil {
			t.Fatalf("invalid --self-check stdout JSON: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
		}
		if report.LatestReconciliation.Action == domain.ScalingActionNoOp && strings.Contains(report.LatestReconciliation.Reason, "Active scaling disabled") {
			t.Fatalf("EPP still wires NoOpAutoscalerPolicy (%q)", report.LatestReconciliation.Reason)
		}
	})

	t.Run("reconcile_surfaces_discovery_and_apply_errors", func(t *testing.T) {
		mockOsc := newMockOscarServer(t, false, "local", map[string]map[string]any{
			"qwen2-5-05b-instruct": {
				"name":       "qwen2-5-05b-instruct",
				"cluster_id": "local",
				"model_serving": map[string]any{
					"llm_inference": map[string]any{"source": "oci://example/qwen", "min_scale": 1, "max_scale": 4},
				},
			},
		})
		mockOsc.failPut = true
		settings := config.Settings{
			OscarEndpoint:  mockOsc.server.URL,
			OscarClusterID: "local",
		}
		oscAdapter := oscar.NewControlPlaneAdapter(settings)
		collector := metrics.NewVllmPrometheusAdapter(config.Settings{})
		t.Cleanup(collector.Close)

		// 1. Discovery error case.
		discErr := &staticDiscovery{err: errors.New("k8s api 500")}
		orchDisc := application.NewAutoscalerOrchestrator(
			"qwen2-5-05b-instruct",
			discErr,
			collector,
			application.NewNoOpAutoscalerPolicy(),
			oscAdapter,
		)
		dec := orchDisc.ReconcileOnce(context.Background())
		if !strings.Contains(strings.ToLower(dec.Reason), "error") && !strings.Contains(strings.ToLower(dec.Reason), "fail") {
			t.Fatalf("ReconcileOnce swallowed discovery error; got reason=%q", dec.Reason)
		}

		// 2. Apply error case (saturated worker triggers scale_up, OSCAR PUT returns 500).
		satWorker := newMockVLLMWorker(t, "sat-err-0", 0.95, 8, 4)
		discSat := &staticDiscovery{endpoints: []domain.WorkerEndpoint{satWorker.endpoint("qwen2-5-05b-instruct")}}
		orchApply := application.NewAutoscalerOrchestrator(
			"qwen2-5-05b-instruct",
			discSat,
			collector,
			application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
				KVCacheUpscaleThreshold:   0.80,
				WaitingQueueUpscaleThresh: 5,
				MetricsMaxAge:             10 * time.Second,
			}),
			oscAdapter,
		)
		applyDec := orchApply.ReconcileOnce(context.Background())
		if applyDec.Applied {
			t.Fatalf("expected Applied=false when OSCAR PUT fails, got %+v", applyDec)
		}
		if !strings.Contains(strings.ToLower(applyDec.Reason), "error") && !strings.Contains(strings.ToLower(applyDec.Reason), "fail") {
			t.Fatalf("ReconcileOnce swallowed apply error; got decision=%+v", applyDec)
		}
		if mockOsc.getPutCalls() != 1 {
			t.Fatalf("expected 1 failed OSCAR PUT attempt, got %d", mockOsc.getPutCalls())
		}
	})
}

// TestE2E_07_BackgroundControllerAndColdStartCoalescing verifies Phase 4.2 (FG-07) contracts:
// read-only /verify reporting, degraded status when OSCAR is unreachable, autonomous reconciliation,
// and coalescing concurrent cold-start demand into a single provisioning call.
func TestE2E_07_BackgroundControllerAndColdStartCoalescing(t *testing.T) {
	t.Run("verify_endpoint_is_strictly_read_only", func(t *testing.T) {
		worker := newMockVLLMWorker(t, "w-0", 0.2, 0, 1)
		disc := &staticDiscovery{endpoints: []domain.WorkerEndpoint{worker.endpoint("qwen2-5-05b-instruct")}}
		mockOsc := newMockOscarServer(t, false, "local", map[string]map[string]any{
			"qwen2-5-05b-instruct": {
				"name":       "qwen2-5-05b-instruct",
				"cluster_id": "local",
				"model_serving": map[string]any{
					"llm_inference": map[string]any{"source": "oci://example/qwen", "min_scale": 1, "max_scale": 4},
				},
			},
		})
		settings := config.Settings{
			ModelName:      "qwen2-5-05b-instruct",
			Namespace:      "oscar-svc",
			RoutingMode:    "composite_score",
			OscarEndpoint:  mockOsc.server.URL,
			OscarClusterID: "local",
		}
		collector := metrics.NewVllmPrometheusAdapter(settings)
		t.Cleanup(collector.Close)
		picker := application.NewEndpointPickerService(disc, collector, application.NewActiveSelector(domain.RoutingModeCompositeScore, time.Second))
		orch := application.NewAutoscalerOrchestrator(settings.ModelName, disc, collector, application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}), oscar.NewControlPlaneAdapter(settings))
		stack := startRealEPPStack(t, settings, picker, orch)

		readVerify := func() extproc.VerificationReport {
			resp, err := http.Get(stack.httpServer.URL + "/verify")
			if err != nil {
				t.Fatalf("GET /verify failed: %v", err)
			}
			defer resp.Body.Close()
			var rep extproc.VerificationReport
			if err := json.NewDecoder(resp.Body).Decode(&rep); err != nil {
				t.Fatalf("decode /verify failed: %v", err)
			}
			return rep
		}
		r1 := readVerify()
		r2 := readVerify()
		if r2.Autoscaler.TotalEvaluations != r1.Autoscaler.TotalEvaluations {
			t.Fatalf("Phase 4.2 (FG-07) not implemented: GET /verify mutated total_evaluations (%d -> %d)", r1.Autoscaler.TotalEvaluations, r2.Autoscaler.TotalEvaluations)
		}
	})

	t.Run("verify_status_degrades_when_oscar_is_unreachable", func(t *testing.T) {
		disc := &staticDiscovery{}
		mockOsc := newMockOscarServer(t, false, "local", map[string]map[string]any{})
		mockOsc.failGet = true
		settings := config.Settings{
			ModelName:      "qwen2-5-05b-instruct",
			Namespace:      "oscar-svc",
			RoutingMode:    "composite_score",
			OscarEndpoint:  mockOsc.server.URL,
			OscarClusterID: "local",
		}
		collector := metrics.NewVllmPrometheusAdapter(settings)
		t.Cleanup(collector.Close)
		picker := application.NewEndpointPickerService(disc, collector, application.NewActiveSelector(domain.RoutingModeCompositeScore, time.Second))
		orch := application.NewAutoscalerOrchestrator(settings.ModelName, disc, collector, application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}), oscar.NewControlPlaneAdapter(settings))
		stack := startRealEPPStack(t, settings, picker, orch)

		resp, err := http.Get(stack.httpServer.URL + "/verify")
		if err != nil {
			t.Fatalf("GET /verify failed: %v", err)
		}
		defer resp.Body.Close()
		var rep extproc.VerificationReport
		if err := json.NewDecoder(resp.Body).Decode(&rep); err != nil {
			t.Fatalf("decode /verify failed: %v", err)
		}
		if rep.Status == "ok" {
			t.Fatalf("Phase 4.2 (FG-07) not implemented: /verify reported status=%q despite OSCAR HTTP 500", rep.Status)
		}
	})

	t.Run("concurrent_cold_start_coalesces_single_provision", func(t *testing.T) {
		disc := &staticDiscovery{} // 0 ready workers
		mockOsc := newMockOscarServer(t, false, "local", map[string]map[string]any{
			"qwen2-5-05b-instruct": {
				"name":       "qwen2-5-05b-instruct",
				"cluster_id": "local",
				"model_serving": map[string]any{
					"llm_inference": map[string]any{"source": "oci://example/qwen", "min_scale": 0, "max_scale": 4},
				},
			},
		})
		settings := config.Settings{
			ModelName:         "qwen2-5-05b-instruct",
			Namespace:         "oscar-svc",
			RoutingMode:       "composite_score",
			WorkerWaitTimeout: 100 * time.Millisecond,
			OscarEndpoint:     mockOsc.server.URL,
			OscarClusterID:    "local",
		}
		collector := metrics.NewVllmPrometheusAdapter(settings)
		t.Cleanup(collector.Close)
		picker := application.NewEndpointPickerServiceWithWaitTimeout(disc, collector, application.NewActiveSelector(domain.RoutingModeCompositeScore, time.Second), settings.WorkerWaitTimeout)
		orch := application.NewAutoscalerOrchestrator(settings.ModelName, disc, collector, application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}), oscar.NewControlPlaneAdapter(settings))
		stack := startRealEPPStack(t, settings, picker, orch)

		var wg sync.WaitGroup
		errCh := make(chan error, 5)
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, _, _, _, _, err := callExtProcFullDuplexErr(stack.grpcAddr, map[string]string{"x-ai-eg-model": "qwen2-5-05b-instruct"}, []byte(`{}`), []byte(`{}`))
				if err != nil {
					errCh <- err
				}
			}()
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("concurrent ext_proc call failed: %v", err)
		}
		if got := mockOsc.getPutCalls(); got != 1 {
			t.Fatalf("Phase 4.2 (FG-07) not implemented: expected 1 coalesced cold-start PUT to OSCAR, got %d", got)
		}
	})
}

// TestE2E_08_MultiClusterDiscoveryAndFederation verifies Phase 5.1 (FG-08) contracts.
func TestE2E_08_MultiClusterDiscoveryAndFederation(t *testing.T) {
	writeCA := func(t *testing.T, srv *httptest.Server, name string) string {
		t.Helper()
		caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		path := filepath.Join(t.TempDir(), name+"-ca.crt")
		if err := os.WriteFile(path, caPEM, 0600); err != nil {
			t.Fatalf("write CA: %v", err)
		}
		return path
	}

	t.Run("worker_endpoint_has_cluster_id_and_collision_safe_metrics", func(t *testing.T) {
		typ := reflect.TypeOf(domain.WorkerEndpoint{})
		if _, ok := typ.FieldByName("ClusterID"); !ok {
			t.Fatalf("Phase 5.1 (FG-08) not implemented: domain.WorkerEndpoint lacks ClusterID field")
		}

		clusterA := newMockVLLMWorker(t, "worker-0", 0.95, 8, 4) // saturated
		clusterB := newMockVLLMWorker(t, "worker-0", 0.05, 0, 0) // idle, SAME pod name!
		adapter := metrics.NewVllmPrometheusAdapter(config.Settings{
			MetricsScrapeTimeout: time.Second,
			MetricsMaxAge:        5 * time.Second,
		})
		t.Cleanup(adapter.Close)
		epA := clusterA.endpointInCluster("cluster-a", "qwen2-5-05b-instruct")
		epB := clusterB.endpointInCluster("cluster-b", "qwen2-5-05b-instruct")
		eps := []domain.WorkerEndpoint{epA, epB}
		collected := adapter.CollectAll(context.Background(), eps)
		if len(collected) != 2 {
			t.Fatalf("identical pod names collided in metrics map (len=%d, want 2)", len(collected))
		}
		sel := application.NewActiveSelector(domain.RoutingModeCompositeScore, 5*time.Second)
		dec := sel.SelectEndpoint(domain.InferenceRequestContext{RequestID: "e2e-08-collision", Model: "qwen2-5-05b-instruct"}, eps, collected)
		if dec.SelectedCluster != "cluster-b" || dec.ResponseHeaders["x-oscar-epp-selected-cluster"] != "cluster-b" {
			t.Fatalf("expected cluster-b selected, got %+v", dec)
		}
	})

	t.Run("federated_discovery_partial_outage_degrades_gracefully_and_pauses_scaling", func(t *testing.T) {
		workerA := newMockVLLMWorker(t, "worker-0", 0.95, 9, 4)
		k8sA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok-a-secret" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = fmt.Fprintf(w, `{"items":[{"metadata":{"name":"worker-0","labels":{"app.kubernetes.io/name":"qwen2-5-05b-instruct","kserve.io/component":"workload"}},"status":{"phase":"Running","podIP":%q,"conditions":[{"type":"Ready","status":"True"}]}}]}`, workerA.host)
		}))
		defer k8sA.Close()
		k8sB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "cluster-b down", http.StatusInternalServerError)
		}))
		defer k8sB.Close()

		mockOsc := newMockOscarServer(t, false, "local", map[string]map[string]any{
			"qwen2-5-05b-instruct": {
				"name":       "qwen2-5-05b-instruct",
				"cluster_id": "local",
				"model_serving": map[string]any{
					"llm_inference": map[string]any{"source": "oci://example/qwen", "min_scale": 1, "max_scale": 4},
				},
			},
		})
		settings := config.Settings{
			ModelName:            "qwen2-5-05b-instruct",
			Namespace:            "oscar-svc",
			DefaultBackendPort:   workerA.port,
			RoutingMode:          "composite_score",
			MetricsScrapeTimeout: time.Second,
			MetricsMaxAge:        5 * time.Second,
			OscarEndpoint:        mockOsc.server.URL,
			OscarClusterID:       "local",
			FederatedClusters: []config.FederatedClusterConfig{
				{ClusterID: "cluster-a", Namespace: "oscar-svc", KubeAPIServer: k8sA.URL, KubeToken: "tok-a-secret", KubeCAFile: writeCA(t, k8sA, "a"), RoutableAddress: workerA.host, RoutablePort: workerA.port},
				{ClusterID: "cluster-b", Namespace: "oscar-svc", KubeAPIServer: k8sB.URL, KubeToken: "tok-b-secret", KubeCAFile: writeCA(t, k8sB, "b"), RoutableAddress: "203.0.113.20", RoutablePort: 8000},
			},
		}
		fedDisc := k8s.NewMultiClusterDiscoveryAdapter(settings, settings.FederatedClusters)
		collector := metrics.NewVllmPrometheusAdapter(settings)
		t.Cleanup(collector.Close)
		picker := application.NewEndpointPickerService(fedDisc, collector, application.NewActiveSelector(domain.RoutingModeCompositeScore, 5*time.Second))
		orch := application.NewAutoscalerOrchestrator(
			settings.ModelName,
			fedDisc,
			collector,
			application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{KVCacheUpscaleThreshold: 0.80}),
			oscar.NewControlPlaneAdapter(settings),
		)

		// Picker still routes to healthy cluster-a.
		dec := picker.ProcessRequest(context.Background(), domain.InferenceRequestContext{RequestID: "e2e-08-partial", Model: settings.ModelName})
		if dec.SelectedCluster != "cluster-a" || dec.SelectedEndpoint != workerA.endpointInCluster("cluster-a", settings.ModelName).SocketAddress() {
			t.Fatalf("expected healthy cluster-a routed during partial outage, got %+v", dec)
		}

		// Autoscaler pauses scaling instead of mutating OSCAR during partial outage.
		sc := orch.ReconcileOnce(context.Background())
		if sc.Action != domain.ScalingActionNoOp || !strings.Contains(sc.Reason, "partial_discovery_error") {
			t.Fatalf("expected paused no_op on partial outage, got %+v", sc)
		}
		if got := mockOsc.getPutCalls(); got != 0 {
			t.Fatalf("expected 0 OSCAR PUTs during partial outage, got %d", got)
		}

		// /verify reports degraded status, cluster statuses, and never leaks kube tokens.
		stack := startRealEPPStack(t, settings, picker, orch)
		resp, err := http.Get(stack.httpServer.URL + "/verify")
		if err != nil {
			t.Fatalf("GET /verify failed: %v", err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(resp.Body); err != nil {
			t.Fatalf("read /verify body: %v", err)
		}
		raw := buf.String()
		if strings.Contains(raw, "tok-a-secret") || strings.Contains(raw, "tok-b-secret") {
			t.Fatalf("/verify leaked federated kube token: %s", raw)
		}
		var rep extproc.VerificationReport
		if err := json.Unmarshal(buf.Bytes(), &rep); err != nil {
			t.Fatalf("decode /verify failed: %v", err)
		}
		if rep.Status != "degraded" || len(rep.Autoscaler.ClusterDiscovery) != 2 {
			t.Fatalf("expected degraded /verify with 2 cluster statuses, got status=%q clusters=%+v", rep.Status, rep.Autoscaler.ClusterDiscovery)
		}
	})

	t.Run("gateway_reachability_to_remote_cluster_worker_end_to_end", func(t *testing.T) {
		workerA := newMockVLLMWorker(t, "worker-0", 0.95, 8, 4)
		workerB := newMockVLLMWorker(t, "worker-0", 0.05, 0, 0)
		k8sA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"items":[{"metadata":{"name":"worker-0","labels":{"app.kubernetes.io/name":"qwen2-5-05b-instruct","kserve.io/component":"workload"}},"status":{"phase":"Running","podIP":%q,"conditions":[{"type":"Ready","status":"True"}]}}]}`, workerA.host)
		}))
		defer k8sA.Close()
		k8sB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"items":[{"metadata":{"name":"worker-0","labels":{"app.kubernetes.io/name":"qwen2-5-05b-instruct","kserve.io/component":"workload"}},"status":{"phase":"Running","podIP":%q,"conditions":[{"type":"Ready","status":"True"}]}}]}`, workerB.host)
		}))
		defer k8sB.Close()

		settings := config.Settings{
			ModelName:            "qwen2-5-05b-instruct",
			Namespace:            "oscar-svc",
			DefaultBackendPort:   8000,
			RoutingMode:          "composite_score",
			MetricsScrapeTimeout: time.Second,
			MetricsMaxAge:        5 * time.Second,
			FederatedClusters: []config.FederatedClusterConfig{
				{ClusterID: "cluster-a", Namespace: "oscar-svc", KubeAPIServer: k8sA.URL, KubeToken: "ta", KubeCAFile: writeCA(t, k8sA, "a"), RoutableAddress: workerA.host, RoutablePort: workerA.port},
				{ClusterID: "cluster-b", Namespace: "oscar-svc", KubeAPIServer: k8sB.URL, KubeToken: "tb", KubeCAFile: writeCA(t, k8sB, "b"), RoutableAddress: workerB.host, RoutablePort: workerB.port},
			},
		}
		fedDisc := k8s.NewMultiClusterDiscoveryAdapter(settings, settings.FederatedClusters)
		eps, err := fedDisc.ListEndpoints(context.Background(), settings.ModelName)
		if err != nil {
			t.Fatalf("ListEndpoints failed: %v", err)
		}
		reach := k8s.VerifyEndpointReachability(context.Background(), eps, time.Second)
		for key, rErr := range reach {
			if rErr != nil {
				t.Fatalf("expected endpoint %s reachable, got %v", key, rErr)
			}
		}

		collector := metrics.NewVllmPrometheusAdapter(settings)
		t.Cleanup(collector.Close)
		picker := application.NewEndpointPickerService(fedDisc, collector, application.NewActiveSelector(domain.RoutingModeCompositeScore, 5*time.Second))
		stack := startRealEPPStack(t, settings, picker, nil)

		reqMut, _, respMut, status, _, _ := callExtProcFullDuplex(
			t,
			stack.grpcAddr,
			map[string]string{"x-ai-eg-model": settings.ModelName},
			[]byte(`{}`),
			[]byte(`{}`),
		)
		if status != 0 {
			t.Fatalf("unexpected immediate status %d", status)
		}
		dest := reqMut[extproc.DestinationEndpointHeader]
		wantDest := workerB.endpointInCluster("cluster-b", settings.ModelName).SocketAddress()
		if dest != wantDest || respMut["x-oscar-epp-selected-cluster"] != "cluster-b" {
			t.Fatalf("expected ext_proc to route to remote cluster-b %s, got dest=%q resp=%+v", wantDest, dest, respMut)
		}

		httpResp, err := http.Post("http://"+dest+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"qwen2-5-05b-instruct"}`))
		if err != nil {
			t.Fatalf("gateway reachability POST to %s failed: %v", dest, err)
		}
		defer httpResp.Body.Close()
		if httpResp.StatusCode != http.StatusOK {
			t.Fatalf("expected HTTP 200 from remote worker, got %d", httpResp.StatusCode)
		}
		if workerB.hits.Load() != 1 || workerA.hits.Load() != 0 {
			t.Fatalf("expected remote workerB hits=1 workerA hits=0, got B=%d A=%d", workerB.hits.Load(), workerA.hits.Load())
		}
	})
}

// TestE2E_09_StreamingTTFTBenchmarkHarness verifies Phase 6.1 (FG-09 / EA1) contracts.
func TestE2E_09_StreamingTTFTBenchmarkHarness(t *testing.T) {
	harnessPath := filepath.Join(repoRootDir(t), "benchmarks", "streaming_ttft.py")
	if _, err := os.Stat(harnessPath); err != nil {
		t.Fatalf("benchmark harness not found at %s", harnessPath)
	}

	var reqCount atomic.Int32
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := reqCount.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("x-oscar-epp-selected-worker", "bench-worker-0")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		// Role-only metadata chunk (must NOT count as first generated token for TTFT).
		_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n")
		flusher.Flush()
		time.Sleep(120 * time.Millisecond)
		if n == 2 {
			// Truncated stream error must be counted, not dropped.
			return
		}
		_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}\n\n")
		flusher.Flush()
		_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\" world\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer sseSrv.Close()

	tmpDir := t.TempDir()
	outFile := filepath.Join(tmpDir, "results.json")
	csvFile := filepath.Join(tmpDir, "results.csv")
	cmd := exec.Command(
		"python3", harnessPath,
		"--url", sseSrv.URL+"/v1/chat/completions",
		"--model", "qwen2-5-05b-instruct",
		"--output", outFile,
		"--csv-output", csvFile,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("benchmark harness failed: %v\n%s", err, string(out))
	}

	rawJSON, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("expected raw results artifact at %s: %v", outFile, err)
	}
	var report struct {
		Metadata struct {
			Workload struct {
				PromptSHA256 string `json:"prompt_sha256"`
			} `json:"workload"`
		} `json:"metadata"`
		Summary struct {
			TotalRequests      int            `json:"total_requests"`
			SuccessfulRequests int            `json:"successful_requests"`
			FailedRequests     int            `json:"failed_requests"`
			ErrorCounts        map[string]int `json:"error_counts"`
			TTFTMS             struct {
				Min float64 `json:"min"`
			} `json:"ttft_ms"`
			SelectedWorkers map[string]int `json:"selected_workers"`
		} `json:"summary"`
		Samples []map[string]any `json:"samples"`
	}
	if err := json.Unmarshal(rawJSON, &report); err != nil {
		t.Fatalf("invalid results.json: %v", err)
	}
	if report.Summary.TotalRequests != 3 || report.Summary.SuccessfulRequests != 2 || report.Summary.FailedRequests != 1 {
		t.Fatalf("unexpected request counts: %+v", report.Summary)
	}
	if report.Summary.ErrorCounts["truncated_stream"] != 1 {
		t.Fatalf("expected truncated_stream=1, got %+v", report.Summary.ErrorCounts)
	}
	if report.Summary.TTFTMS.Min < 100.0 {
		t.Fatalf("expected TTFT min >= 100ms (ignoring role-only delta), got %.2fms", report.Summary.TTFTMS.Min)
	}
	if report.Summary.SelectedWorkers["bench-worker-0"] < 2 {
		t.Fatalf("expected bench-worker-0 evidence, got %+v", report.Summary.SelectedWorkers)
	}
	if report.Metadata.Workload.PromptSHA256 == "" || len(report.Samples) != 3 {
		t.Fatalf("expected prompt_sha256 and 3 raw samples, got sha=%q len=%d", report.Metadata.Workload.PromptSHA256, len(report.Samples))
	}

	rawCSV, err := os.ReadFile(csvFile)
	if err != nil {
		t.Fatalf("expected CSV artifact at %s: %v", csvFile, err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawCSV)), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 CSV lines (header + 3 samples), got %d", len(lines))
	}
}

type e2eMultiModelDiscovery struct {
	mu        sync.Mutex
	endpoints map[string][]domain.WorkerEndpoint
	connected []string
}

func (d *e2eMultiModelDiscovery) ListEndpoints(_ context.Context, modelName string) ([]domain.WorkerEndpoint, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	eps := d.endpoints[modelName]
	out := make([]domain.WorkerEndpoint, len(eps))
	copy(out, eps)
	return out, nil
}

func (d *e2eMultiModelDiscovery) ListConnectedModels(context.Context) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, len(d.connected))
	copy(out, d.connected)
	return out, nil
}

func (d *e2eMultiModelDiscovery) setConnected(models []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.connected = models
}

func TestE2E_MultiModelDynamicGatewayAutoscaling(t *testing.T) {
	qwenWorker := newMockVLLMWorker(t, "qwen-w0", 0.95, 6, 1)
	mistralWorker := newMockVLLMWorker(t, "mistral-w0", 0.92, 7, 1)

	disc := &e2eMultiModelDiscovery{
		endpoints: map[string][]domain.WorkerEndpoint{
			"qwen2-5-05b-instruct": {qwenWorker.endpoint("qwen2-5-05b-instruct")},
			"mistral-7b":           {mistralWorker.endpoint("mistral-7b")},
		},
		connected: []string{"qwen2-5-05b-instruct"},
	}

	mockOsc := newMockOscarServer(t, false, "local", map[string]map[string]any{
		"qwen2-5-05b-instruct": {
			"name":       "qwen2-5-05b-instruct",
			"cluster_id": "local",
			"kserve":     map[string]any{"type": "llm_inference", "min_scale": 1, "max_scale": 3},
		},
		"mistral-7b": {
			"name":       "mistral-7b",
			"cluster_id": "local",
			"kserve":     map[string]any{"type": "llm_inference", "min_scale": 1, "max_scale": 3},
		},
	})

	settings := config.Settings{
		Namespace:      "oscar-svc",
		RoutingMode:    "composite_score",
		OscarEndpoint:  mockOsc.server.URL,
		OscarClusterID: "local",
	}
	collector := metrics.NewVllmPrometheusAdapter(settings)
	t.Cleanup(collector.Close)
	picker := application.NewEndpointPickerService(disc, collector, application.NewActiveSelector(domain.RoutingModeCompositeScore, 10*time.Second))
	policy := application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
		KVCacheUpscaleThreshold:   0.80,
		KVCacheDownscaleThreshold: 0.30,
		WaitingQueueUpscaleThresh: 5,
		ScaleUpCooldown:           5 * time.Minute,
		ScaleDownCooldown:         5 * time.Minute,
		MetricsMaxAge:             10 * time.Second,
	})
	orch := application.NewAutoscalerOrchestrator("", disc, collector, policy, oscar.NewControlPlaneAdapter(settings))
	orch.SetConnectedModelDiscovery(disc)
	stack := startRealEPPStack(t, settings, picker, orch)

	readVerify := func() extproc.VerificationReport {
		resp, err := http.Get(stack.httpServer.URL + "/verify")
		if err != nil {
			t.Fatalf("GET /verify failed: %v", err)
		}
		defer resp.Body.Close()
		var rep extproc.VerificationReport
		if err := json.NewDecoder(resp.Body).Decode(&rep); err != nil {
			t.Fatalf("decode /verify failed: %v", err)
		}
		return rep
	}

	// Cycle 1: only qwen connected -> scales qwen 1->2.
	orch.ReconcileOnce(context.Background())
	rep := readVerify()
	if !rep.Autoscaler.DynamicModelDiscovery || len(rep.Autoscaler.ConnectedModels) != 1 || rep.Autoscaler.ConnectedModels[0] != "qwen2-5-05b-instruct" {
		t.Fatalf("unexpected verify connected models after cycle 1: %+v", rep.Autoscaler)
	}
	if got := len(rep.Autoscaler.Models); got != 1 {
		t.Fatalf("expected 1 model entry, got %d", got)
	}

	// Cycle 2: add mistral-7b dynamically while qwen is in cooldown -> mistral scales 1->2 independently.
	disc.setConnected([]string{"mistral-7b", "qwen2-5-05b-instruct"})
	orch.ReconcileOnce(context.Background())
	rep = readVerify()
	if len(rep.Autoscaler.ConnectedModels) != 2 || len(rep.Autoscaler.Models) != 2 {
		t.Fatalf("expected 2 connected models after adding mistral-7b, got %+v", rep.Autoscaler)
	}
	if mockOsc.getPutCalls() != 2 {
		t.Fatalf("expected 2 OSCAR PUT calls (1 qwen + 1 mistral), got %d", mockOsc.getPutCalls())
	}

	// Cycle 3: remove qwen2-5-05b-instruct -> pruned from /verify immediately.
	disc.setConnected([]string{"mistral-7b"})
	orch.ReconcileOnce(context.Background())
	rep = readVerify()
	if len(rep.Autoscaler.ConnectedModels) != 1 || rep.Autoscaler.ConnectedModels[0] != "mistral-7b" {
		t.Fatalf("expected qwen pruned after removal, got %+v", rep.Autoscaler.ConnectedModels)
	}
}

type e2eRecordingWorkloadScaler struct {
	mu    sync.Mutex
	calls []struct {
		service string
		desired int
	}
}

func (s *e2eRecordingWorkloadScaler) ScaleWorkload(_ context.Context, serviceName string, desiredReplicas int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, struct {
		service string
		desired int
	}{service: serviceName, desired: desiredReplicas})
	return nil
}

func (s *e2eRecordingWorkloadScaler) snapshot() []struct {
	service string
	desired int
} {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]struct {
		service string
		desired int
	}, len(s.calls))
	copy(out, s.calls)
	return out
}

func TestE2E_KServeWorkloadScalerScaleToZeroAndColdStart(t *testing.T) {
	idleWorker := newMockVLLMWorker(t, "qwen-w0", 0.02, 0, 0)
	disc := &e2eMultiModelDiscovery{
		endpoints: map[string][]domain.WorkerEndpoint{
			"qwen2-5-05b-instruct": {idleWorker.endpoint("qwen2-5-05b-instruct")},
		},
		connected: []string{"qwen2-5-05b-instruct"},
	}

	mockOsc := newMockOscarServer(t, false, "local", map[string]map[string]any{
		"qwen2-5-05b-instruct": {
			"name":       "qwen2-5-05b-instruct",
			"cluster_id": "local",
			"model_serving": map[string]any{
				"llm_inference": map[string]any{
					"source":    "oci://example/qwen",
					"min_scale": 0,
					"max_scale": 2,
				},
			},
		},
	})

	settings := config.Settings{
		Namespace:      "oscar-svc",
		RoutingMode:    "composite_score",
		OscarEndpoint:  mockOsc.server.URL,
		OscarClusterID: "local",
	}
	collector := metrics.NewVllmPrometheusAdapter(settings)
	t.Cleanup(collector.Close)
	picker := application.NewEndpointPickerService(disc, collector, application.NewActiveSelector(domain.RoutingModeCompositeScore, 10*time.Second))
	policy := application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
		KVCacheUpscaleThreshold:   0.80,
		KVCacheDownscaleThreshold: 0.30,
		WaitingQueueUpscaleThresh: 5,
		ScaleUpCooldown:           0,
		ScaleDownCooldown:         0,
		MetricsMaxAge:             10 * time.Second,
	})
	scaler := &e2eRecordingWorkloadScaler{}
	orch := application.NewAutoscalerOrchestrator("", disc, collector, policy, oscar.NewControlPlaneAdapter(settings))
	orch.SetConnectedModelDiscovery(disc)
	orch.SetWorkloadScaler(scaler)
	orch.SetColdStartCoordinator(application.NewColdStartCoordinator(30*time.Second, 3))
	stack := startRealEPPStack(t, settings, picker, orch)
	_ = stack

	// 1. Idle worker scales down 1 -> 0 via WorkloadScaler with 0 OSCAR PUTs.
	dec := orch.ReconcileOnce(context.Background())
	if dec.Action != domain.ScalingActionScaleDown || dec.DesiredReplicas != 0 || !dec.Applied {
		t.Fatalf("expected applied scale_down 1->0, got %+v", dec)
	}

	// 2. Pool now has 0 ready endpoints; concurrent cold-start demand coalesces into 1 call 0 -> 1.
	disc.mu.Lock()
	disc.endpoints["qwen2-5-05b-instruct"] = nil
	disc.mu.Unlock()

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = orch.RequestColdStart(context.Background(), "qwen2-5-05b-instruct")
		}()
	}
	wg.Wait()

	calls := scaler.snapshot()
	if len(calls) != 2 || calls[0].desired != 0 || calls[1].desired != 1 {
		t.Fatalf("expected [0, 1] workload scaler calls, got %+v", calls)
	}
	if mockOsc.getPutCalls() != 0 {
		t.Fatalf("expected 0 OSCAR PUT calls (OSCAR read-only policy), got %d", mockOsc.getPutCalls())
	}

	// 3. Verify OSCAR's min_scale remained untouched (0).
	svc, err := oscar.NewControlPlaneAdapter(settings).GetService(context.Background(), "qwen2-5-05b-instruct")
	if err != nil || svc == nil || svc.MinReplicas != 0 || svc.MaxReplicas != 2 {
		t.Fatalf("expected OSCAR bounds untouched [0,2], got svc=%+v err=%v", svc, err)
	}
}
