//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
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
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/metrics"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/oscar"
)

// TestE2E_06_ActiveAutoscalingAndCooldown verifies target Phase 4.1 (FG-05) contracts.
// Expected to FAIL until active threshold autoscaling, cooldown, and error surfacing are implemented.
func TestE2E_06_ActiveAutoscalingAndCooldown(t *testing.T) {
	t.Run("scale_up_on_high_saturation_triggers_oscar_put", func(t *testing.T) {
		_, epp := buildBinariesOnce(t)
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
		tmpCfg := filepath.Join(t.TempDir(), "config.yaml")
		env := []string{
			"OSCAR_IM_CONFIG=" + tmpCfg,
			"EPP_MODEL_NAME=qwen2-5-05b-instruct",
			"EPP_AUTOSCALER_MODE=active",
			"EPP_KV_CACHE_THRESHOLD=0.80",
			"EPP_QUEUE_THRESHOLD=5",
			"EPP_MIN_REPLICAS=1",
			"EPP_MAX_REPLICAS=4",
			"OSCAR_ENDPOINT=" + mockOsc.server.URL,
			"OSCAR_CLUSTER_ID=local",
		}
		_ = satWorker
		out, err := runBinary(t, epp, env, "--self-check")
		if err != nil {
			t.Fatalf("--self-check failed: %v\n%s", err, out)
		}
		var report extproc.VerificationReport
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatalf("invalid --self-check JSON: %v", err)
		}
		if report.LatestReconciliation.Action == domain.ScalingActionNoOp && strings.Contains(report.LatestReconciliation.Reason, "Active scaling disabled") {
			t.Fatalf("Phase 4.1 (FG-05) not implemented: EPP still wires NoOpAutoscalerPolicy (%q)", report.LatestReconciliation.Reason)
		}
	})

	t.Run("reconcile_surfaces_discovery_and_apply_errors", func(t *testing.T) {
		disc := &staticDiscovery{err: errors.New("k8s api 500")}
		mockOsc := newMockOscarServer(t, false, "local", map[string]map[string]any{
			"qwen2-5-05b-instruct": {"name": "qwen2-5-05b-instruct", "cluster_id": "local"},
		})
		mockOsc.failPut = true
		oscAdapter := oscar.NewControlPlaneAdapter(config.Settings{
			OscarEndpoint:  mockOsc.server.URL,
			OscarClusterID: "local",
		})
		orch := application.NewAutoscalerOrchestrator(
			"qwen2-5-05b-instruct",
			disc,
			metrics.NewVllmPrometheusAdapter(config.Settings{}),
			application.NewNoOpAutoscalerPolicy(),
			oscAdapter,
		)
		dec := orch.ReconcileOnce(context.Background())
		if !strings.Contains(strings.ToLower(dec.Reason), "error") && !strings.Contains(strings.ToLower(dec.Reason), "fail") {
			t.Fatalf("Phase 4.1 (FG-05) not implemented: ReconcileOnce swallowed discovery error; got reason=%q", dec.Reason)
		}
	})
}

// TestE2E_07_BackgroundControllerAndColdStartCoalescing verifies target Phase 4.2 (FG-07) contracts.
// Expected to FAIL until /verify is read-only, status is dynamic, reconciliation runs autonomously,
// and concurrent cold-start demand coalesces into one provisioning call.
func TestE2E_07_BackgroundControllerAndColdStartCoalescing(t *testing.T) {
	t.Run("verify_endpoint_is_strictly_read_only", func(t *testing.T) {
		worker := newMockVLLMWorker(t, "w-0", 0.2, 0, 1)
		disc := &staticDiscovery{endpoints: []domain.WorkerEndpoint{worker.endpoint("qwen2-5-05b-instruct")}}
		mockOsc := newMockOscarServer(t, false, "local", map[string]map[string]any{
			"qwen2-5-05b-instruct": {"name": "qwen2-5-05b-instruct", "cluster_id": "local"},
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
		orch := application.NewAutoscalerOrchestrator(settings.ModelName, disc, collector, application.NewNoOpAutoscalerPolicy(), oscar.NewControlPlaneAdapter(settings))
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
		orch := application.NewAutoscalerOrchestrator(settings.ModelName, disc, collector, application.NewNoOpAutoscalerPolicy(), oscar.NewControlPlaneAdapter(settings))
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
		orch := application.NewAutoscalerOrchestrator(settings.ModelName, disc, collector, application.NewNoOpAutoscalerPolicy(), oscar.NewControlPlaneAdapter(settings))
		stack := startRealEPPStack(t, settings, picker, orch)

		var wg sync.WaitGroup
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, _, _, _, _ = callExtProcFullDuplex(t, stack.grpcAddr, map[string]string{"x-ai-eg-model": "qwen2-5-05b-instruct"}, []byte(`{}`), []byte(`{}`))
			}()
		}
		wg.Wait()
		if got := mockOsc.getPutCalls(); got != 1 {
			t.Fatalf("Phase 4.2 (FG-07) not implemented: expected 1 coalesced cold-start PUT to OSCAR, got %d", got)
		}
	})
}

// TestE2E_08_MultiClusterDiscoveryAndFederation verifies target Phase 5.1 (FG-08) contracts.
// Expected to FAIL until WorkerEndpoint carries ClusterID and metric keys are collision-safe.
func TestE2E_08_MultiClusterDiscoveryAndFederation(t *testing.T) {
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
		eps := []domain.WorkerEndpoint{
			clusterA.endpoint("qwen2-5-05b-instruct"),
			clusterB.endpoint("qwen2-5-05b-instruct"),
		}
		collected := adapter.CollectAll(context.Background(), eps)
		if len(collected) != 2 {
			t.Fatalf("Phase 5.1 (FG-08) not implemented: identical pod names collided in metrics map (len=%d, want 2)", len(collected))
		}
	})
}

// TestE2E_09_StreamingTTFTBenchmarkHarness verifies target Phase 6.1 (FG-09 / EA1) contracts.
// Expected to FAIL until a streaming SSE TTFT benchmark harness exists under benchmarks/.
func TestE2E_09_StreamingTTFTBenchmarkHarness(t *testing.T) {
	harnessPath := filepath.Join(repoRootDir(t), "benchmarks", "streaming_ttft.py")
	if _, err := os.Stat(harnessPath); err != nil {
		t.Fatalf("Phase 6.1 (FG-09) not implemented: benchmark harness not found at %s", harnessPath)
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

	outFile := filepath.Join(t.TempDir(), "results.json")
	cmd := exec.Command("python3", harnessPath, "--url", sseSrv.URL+"/v1/chat/completions", "--model", "qwen2-5-05b-instruct", "--output", outFile)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("benchmark harness failed: %v\n%s", err, string(out))
	}
	if _, err := os.Stat(outFile); err != nil {
		t.Fatalf("expected raw results artifact at %s: %v", outFile, err)
	}
}
