//go:build e2e

package e2e_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/application"
	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/extproc"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/metrics"
)

func TestE2E_03_TelemetryHardeningAndBoundedScraping(t *testing.T) {
	healthy := newMockVLLMWorker(t, "worker-healthy", 0.35, 1, 2)
	malformed := newMockVLLMWorker(t, "worker-bad", 0.0, 0, 0)
	malformed.setMalformed("vllm:kv_cache_usage_perc{engine=\"0\"} NaN\n")
	slow := newMockVLLMWorker(t, "worker-slow", 0.01, 0, 0)
	slow.setDelay(600 * time.Millisecond)

	adapter := metrics.NewVllmPrometheusAdapter(config.Settings{
		MetricsScrapeTimeout: 120 * time.Millisecond,
		MetricsMaxAge:        2 * time.Second,
	})
	t.Cleanup(adapter.Close)

	eps := []domain.WorkerEndpoint{
		healthy.endpoint("qwen2-5-05b-instruct"),
		malformed.endpoint("qwen2-5-05b-instruct"),
		slow.endpoint("qwen2-5-05b-instruct"),
	}

	start := time.Now()
	collected := adapter.CollectAll(context.Background(), eps)
	elapsed := time.Since(start)
	if elapsed > 450*time.Millisecond {
		t.Fatalf("CollectAll blocked on slow worker: elapsed=%v", elapsed)
	}
	if !collected["worker-healthy"].Reachable {
		t.Fatalf("expected healthy worker reachable, got %+v", collected["worker-healthy"])
	}
	if collected["worker-bad"].Reachable {
		t.Fatalf("expected malformed/NaN worker unreachable, got %+v", collected["worker-bad"])
	}
	if collected["worker-slow"].Reachable {
		t.Fatalf("expected slow timed-out worker unreachable, got %+v", collected["worker-slow"])
	}

	// ActiveSelector must choose healthy worker instead of malformed/slow zero-load workers.
	sel := application.NewActiveSelector(domain.RoutingModeCompositeScore, 2*time.Second)
	d := sel.SelectEndpoint(domain.InferenceRequestContext{RequestID: "e2e-03"}, eps, collected)
	if d.SelectedEndpoint != healthy.endpoint("qwen2-5-05b-instruct").SocketAddress() {
		t.Fatalf("expected healthy worker selected, got %s (%s)", d.SelectedEndpoint, d.Reason)
	}
}

func TestE2E_04_DataPlaneRoutingModesSpoofAndFailures(t *testing.T) {
	workerA := newMockVLLMWorker(t, "worker-a", 0.90, 6, 3)
	workerB := newMockVLLMWorker(t, "worker-b", 0.10, 0, 1)
	disc := &staticDiscovery{
		endpoints: []domain.WorkerEndpoint{
			workerA.endpoint("qwen2-5-05b-instruct"),
			workerB.endpoint("qwen2-5-05b-instruct"),
		},
	}

	newStack := func(mode domain.RoutingMode, w application.CompositeWeights) *liveEPPStack {
		settings := config.Settings{
			ModelName:            "qwen2-5-05b-instruct",
			Namespace:            "oscar-svc",
			RoutingMode:          string(mode),
			MetricsScrapeTimeout: time.Second,
			MetricsMaxAge:        500 * time.Millisecond,
			WorkerWaitTimeout:    100 * time.Millisecond,
		}
		collector := metrics.NewVllmPrometheusAdapter(settings)
		t.Cleanup(collector.Close)
		var sel domain.EndpointSelectorPort = application.NewPassThroughSelector()
		if mode != domain.RoutingModePassThrough {
			sel = application.NewActiveSelectorWithWeights(mode, settings.MetricsMaxAge, w)
		}
		picker := application.NewEndpointPickerServiceWithWaitTimeout(disc, collector, sel, settings.WorkerWaitTimeout)
		return startRealEPPStack(t, settings, picker, nil)
	}

	// 1. Active composite_score steers to idle worker-b, overrides spoofed header, and echoes ResponseHeaders.
	stack := newStack(domain.RoutingModeCompositeScore, application.DefaultCompositeWeights())
	reqMut, _, respMut, status, _, dynDest := callExtProcFullDuplex(
		t,
		stack.grpcAddr,
		map[string]string{
			"x-ai-eg-model":                   "qwen2-5-05b-instruct",
			"x-request-id":                    "e2e-04-spoof",
			extproc.DestinationEndpointHeader: workerA.endpoint("qwen2-5-05b-instruct").SocketAddress(),
		},
		[]byte(`{"model":"qwen2-5-05b-instruct"}`),
		[]byte(`{"id":"chatcmpl-ok"}`),
	)
	if status != 0 {
		t.Fatalf("unexpected immediate status %d", status)
	}
	wantB := workerB.endpoint("qwen2-5-05b-instruct").SocketAddress()
	if reqMut[extproc.DestinationEndpointHeader] != wantB || dynDest != wantB {
		t.Fatalf("expected spoofed header overridden to %s (header=%q, dyn=%q)", wantB, reqMut[extproc.DestinationEndpointHeader], dynDest)
	}
	if respMut["x-oscar-epp-selected-worker"] != "worker-b" || respMut["x-oscar-epp-telemetry"] != "fresh" {
		t.Fatalf("unexpected ResponseHeaders echo: %+v", respMut)
	}
	if _, leaked := respMut[extproc.DestinationEndpointHeader]; leaked {
		t.Fatalf("ResponseHeaders must not echo %s", extproc.DestinationEndpointHeader)
	}

	// 2. Load flip after cache expiration steers to worker-a.
	workerA.setMetrics(0.05, 0, 0)
	workerB.setMetrics(0.95, 8, 4)
	time.Sleep(600 * time.Millisecond)
	reqMut, _, respMut, _, _, _ = callExtProcFullDuplex(
		t,
		stack.grpcAddr,
		map[string]string{"x-ai-eg-model": "qwen2-5-05b-instruct"},
		[]byte(`{}`),
		[]byte(`{}`),
	)
	wantA := workerA.endpoint("qwen2-5-05b-instruct").SocketAddress()
	if reqMut[extproc.DestinationEndpointHeader] != wantA || respMut["x-oscar-epp-selected-worker"] != "worker-a" {
		t.Fatalf("expected load flip to %s, got header=%q resp=%+v", wantA, reqMut[extproc.DestinationEndpointHeader], respMut)
	}

	// 3. least_kv_cache vs least_queue_depth pick different workers.
	workerA.setMetrics(0.10, 9, 1)
	workerB.setMetrics(0.85, 0, 1)
	kvStack := newStack(domain.RoutingModeLeastKVCache, application.DefaultCompositeWeights())
	_, _, kvResp, _, _, _ := callExtProcFullDuplex(t, kvStack.grpcAddr, map[string]string{"x-ai-eg-model": "qwen2-5-05b-instruct"}, []byte(`{}`), []byte(`{}`))
	if kvResp["x-oscar-epp-selected-worker"] != "worker-a" {
		t.Fatalf("least_kv_cache expected worker-a, got %+v", kvResp)
	}
	qStack := newStack(domain.RoutingModeLeastQueueDepth, application.DefaultCompositeWeights())
	_, _, qResp, _, _, _ := callExtProcFullDuplex(t, qStack.grpcAddr, map[string]string{"x-ai-eg-model": "qwen2-5-05b-instruct"}, []byte(`{}`), []byte(`{}`))
	if qResp["x-oscar-epp-selected-worker"] != "worker-b" {
		t.Fatalf("least_queue_depth expected worker-b, got %+v", qResp)
	}

	// 4. 0 ready workers -> ImmediateResponse 503.
	disc.set(nil, nil)
	_, _, _, immStatus, immBody, _ := callExtProcFullDuplex(t, stack.grpcAddr, map[string]string{"x-ai-eg-model": "qwen2-5-05b-instruct"}, []byte(`{}`), []byte(`{}`))
	if immStatus != 503 || immBody != "no ready inference workers available" {
		t.Fatalf("expected 503 no ready workers, got %d %q", immStatus, immBody)
	}

	// 5. Discovery error -> ImmediateResponse 503.
	disc.set(nil, errors.New("k8s api unreachable"))
	_, _, _, immStatus, immBody, _ = callExtProcFullDuplex(t, stack.grpcAddr, map[string]string{"x-ai-eg-model": "qwen2-5-05b-instruct"}, []byte(`{}`), []byte(`{}`))
	if immStatus != 503 || immBody != "inference endpoint discovery failed" {
		t.Fatalf("expected 503 discovery failure, got %d %q", immStatus, immBody)
	}
}
