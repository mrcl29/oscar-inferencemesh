package metrics

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

func endpointFromURL(t *testing.T, name, rawURL string) domain.WorkerEndpoint {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse server URL %q: %v", rawURL, err)
	}
	host, portStr, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		t.Fatalf("split host:port %q: %v", parsed.Host, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse port %q: %v", portStr, err)
	}
	return domain.WorkerEndpoint{
		Name:      name,
		Address:   host,
		Port:      port,
		Namespace: "oscar-svc",
		ModelName: "test-model",
		Ready:     true,
	}
}

func formatMetrics(kv float64, waiting, running int) string {
	return fmt.Sprintf(`# HELP vllm:kv_cache_usage_perc KV-cache usage percentage
# TYPE vllm:kv_cache_usage_perc gauge
vllm:kv_cache_usage_perc{engine="0"} %v
# HELP vllm:num_requests_waiting Number of waiting requests
# TYPE vllm:num_requests_waiting gauge
vllm:num_requests_waiting{engine="0"} %d
# HELP vllm:num_requests_running Number of running requests
# TYPE vllm:num_requests_running gauge
vllm:num_requests_running{engine="0"} %d
`, kv, waiting, running)
}

func TestParsePrometheusText(t *testing.T) {
	longLine := "# " + strings.Repeat("x", maxScannerLineBytes+64) + "\n" + formatMetrics(0.1, 0, 0)

	tests := []struct {
		name      string
		raw       string
		reachable bool
		kv        float64
		waiting   int
		running   int
	}{
		{
			name:      "valid vLLM v1 gauges",
			raw:       formatMetrics(0.42, 3, 2),
			reachable: true,
			kv:        0.42,
			waiting:   3,
			running:   2,
		},
		{
			name: "valid vLLM v0 gpu and cpu gauges take max",
			raw: `vllm:gpu_cache_usage_perc{model="qwen"} 0.25
vllm:cpu_cache_usage_perc{model="qwen"} 0.65
vllm:num_requests_waiting{model="qwen"} 4
vllm:num_requests_running{model="qwen"} 1
`,
			reachable: true,
			kv:        0.65,
			waiting:   4,
			running:   1,
		},
		{
			name:      "valid idle zero-load payload",
			raw:       formatMetrics(0.0, 0, 0),
			reachable: true,
			kv:        0.0,
			waiting:   0,
			running:   0,
		},
		{
			name: "labeled series with escaped quotes braces spaces and timestamps",
			raw: `vllm:kv_cache_usage_perc{model="qwen \"v2\" {a} b",engine="0"} 0.37 1700000000123
vllm:num_requests_waiting{model="qwen \"v2\" {a} b",engine="0"} 2 1700000000123
vllm:num_requests_running{model="qwen \"v2\" {a} b",engine="0"} 5 1700000000123
`,
			reachable: true,
			kv:        0.37,
			waiting:   2,
			running:   5,
		},
		{
			name: "multiple series for waiting and running are summed",
			raw: `vllm:kv_cache_usage_perc{engine="0"} 0.1
vllm:kv_cache_usage_perc{engine="1"} 0.4
vllm:num_requests_waiting{engine="0"} 2
vllm:num_requests_waiting{engine="1"} 3
vllm:num_requests_running{engine="0"} 1
vllm:num_requests_running{engine="1"} 4
`,
			reachable: true,
			kv:        0.4,
			waiting:   5,
			running:   5,
		},
		{
			name: "unrelated metrics with NaN and Inf are ignored",
			raw: `some_summary{quantile="0.99"} NaN
http_request_duration_bucket{le="+Inf"} 42
` + formatMetrics(0.5, 1, 2),
			reachable: true,
			kv:        0.5,
			waiting:   1,
			running:   2,
		},
		{
			name:      "empty payload is unreachable",
			raw:       "",
			reachable: false,
		},
		{
			name:      "comment-only payload is unreachable",
			raw:       "# HELP vllm:kv_cache_usage_perc help\n# TYPE vllm:kv_cache_usage_perc gauge\n",
			reachable: false,
		},
		{
			name:      "html garbage payload is unreachable",
			raw:       "<html><body>502 Bad Gateway</body></html>",
			reachable: false,
		},
		{
			name: "missing kv cache gauge is unreachable",
			raw: `vllm:num_requests_waiting 1
vllm:num_requests_running 1
`,
			reachable: false,
		},
		{
			name: "missing waiting gauge is unreachable",
			raw: `vllm:kv_cache_usage_perc 0.3
vllm:num_requests_running 1
`,
			reachable: false,
		},
		{
			name: "missing running gauge is unreachable",
			raw: `vllm:kv_cache_usage_perc 0.3
vllm:num_requests_waiting 1
`,
			reachable: false,
		},
		{
			name: "NaN kv cache value is unreachable",
			raw: `vllm:kv_cache_usage_perc NaN
vllm:num_requests_waiting 0
vllm:num_requests_running 0
`,
			reachable: false,
		},
		{
			name: "positive Inf kv cache value is unreachable",
			raw: `vllm:kv_cache_usage_perc +Inf
vllm:num_requests_waiting 0
vllm:num_requests_running 0
`,
			reachable: false,
		},
		{
			name: "negative Inf kv cache value is unreachable",
			raw: `vllm:kv_cache_usage_perc -Inf
vllm:num_requests_waiting 0
vllm:num_requests_running 0
`,
			reachable: false,
		},
		{
			name: "negative kv cache value is unreachable",
			raw: `vllm:kv_cache_usage_perc -0.1
vllm:num_requests_waiting 0
vllm:num_requests_running 0
`,
			reachable: false,
		},
		{
			name: "negative waiting count is unreachable",
			raw: `vllm:kv_cache_usage_perc 0.1
vllm:num_requests_waiting -1
vllm:num_requests_running 0
`,
			reachable: false,
		},
		{
			name: "fractional waiting count is unreachable",
			raw: `vllm:kv_cache_usage_perc 0.1
vllm:num_requests_waiting 1.5
vllm:num_requests_running 0
`,
			reachable: false,
		},
		{
			name: "unparseable value is unreachable",
			raw: `vllm:kv_cache_usage_perc abc
vllm:num_requests_waiting 0
vllm:num_requests_running 0
`,
			reachable: false,
		},
		{
			name: "malformed unclosed brace on target metric is unreachable",
			raw: `vllm:kv_cache_usage_perc{engine="0" 0.2
vllm:num_requests_waiting 0
vllm:num_requests_running 0
`,
			reachable: false,
		},
		{
			name:      "invalid timestamp on target metric is unreachable",
			raw:       "vllm:kv_cache_usage_perc 0.2 not_a_ts\nvllm:num_requests_waiting 0\nvllm:num_requests_running 0\n",
			reachable: false,
		},
		{
			name: "valid OpenMetrics float timestamp is accepted",
			raw: `vllm:kv_cache_usage_perc 0.25 1700000000.123
vllm:num_requests_waiting 1 1700000000.456
vllm:num_requests_running 2 1700000000.789
`,
			reachable: true,
			kv:        0.25,
			waiting:   1,
			running:   2,
		},
		{
			name:      "negative float timestamp is unreachable",
			raw:       "vllm:kv_cache_usage_perc 0.2 -1.5\nvllm:num_requests_waiting 0\nvllm:num_requests_running 0\n",
			reachable: false,
		},
		{
			name:      "NaN float timestamp is unreachable",
			raw:       "vllm:kv_cache_usage_perc 0.2 NaN\nvllm:num_requests_waiting 0\nvllm:num_requests_running 0\n",
			reachable: false,
		},
		{
			name:      "Inf float timestamp is unreachable",
			raw:       "vllm:kv_cache_usage_perc 0.2 +Inf\nvllm:num_requests_waiting 0\nvllm:num_requests_running 0\n",
			reachable: false,
		},
		{
			name:      "scanner error from oversized line is unreachable",
			raw:       longLine,
			reachable: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParsePrometheusText("worker-0", tt.raw)
			if got.EndpointName != "worker-0" {
				t.Fatalf("expected EndpointName worker-0, got %q", got.EndpointName)
			}
			if got.Reachable != tt.reachable {
				t.Fatalf("expected Reachable=%v, got %v (snapshot=%+v)", tt.reachable, got.Reachable, got)
			}
			if tt.reachable {
				if got.KVCacheUsagePerc != tt.kv {
					t.Fatalf("expected kv=%v, got %v", tt.kv, got.KVCacheUsagePerc)
				}
				if got.WaitingRequests != tt.waiting {
					t.Fatalf("expected waiting=%d, got %d", tt.waiting, got.WaitingRequests)
				}
				if got.RunningRequests != tt.running {
					t.Fatalf("expected running=%d, got %d", tt.running, got.RunningRequests)
				}
			}
			if got.ScrapedAt.IsZero() {
				t.Fatalf("expected non-zero ScrapedAt")
			}
		})
	}
}

func TestVllmPrometheusAdapter_HTTPResponsesAndErrors(t *testing.T) {
	tests := []struct {
		name      string
		handler   http.HandlerFunc
		reachable bool
		kv        float64
		timeout   time.Duration
		closed    bool
	}{
		{
			name: "HTTP 200 valid metrics",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(formatMetrics(0.33, 2, 1)))
			},
			reachable: true,
			kv:        0.33,
			timeout:   500 * time.Millisecond,
		},
		{
			name: "HTTP 200 empty body",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			},
			reachable: false,
			timeout:   500 * time.Millisecond,
		},
		{
			name: "HTTP 200 malformed body",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("not prometheus"))
			},
			reachable: false,
			timeout:   500 * time.Millisecond,
		},
		{
			name: "HTTP 500",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "boom", http.StatusInternalServerError)
			},
			reachable: false,
			timeout:   500 * time.Millisecond,
		},
		{
			name: "HTTP 404",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				http.NotFound(w, &http.Request{})
			},
			reachable: false,
			timeout:   500 * time.Millisecond,
		},
		{
			name:      "closed unreachable port",
			handler:   func(w http.ResponseWriter, _ *http.Request) {},
			reachable: false,
			timeout:   500 * time.Millisecond,
			closed:    true,
		},
		{
			name: "scrape timeout exceeded",
			handler: func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-time.After(300 * time.Millisecond):
					_, _ = w.Write([]byte(formatMetrics(0.1, 0, 0)))
				case <-r.Context().Done():
				}
			},
			reachable: false,
			timeout:   60 * time.Millisecond,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			ep := endpointFromURL(t, "worker-http", srv.URL)
			if tt.closed {
				srv.Close()
			} else {
				defer srv.Close()
			}

			adapter := NewVllmPrometheusAdapter(config.Settings{
				MetricsScrapeTimeout: tt.timeout,
				MetricsMaxAge:        5 * time.Second,
			})
			defer adapter.Close()

			res := adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
			got := res[ep.Key()]
			if got.Reachable != tt.reachable {
				t.Fatalf("expected Reachable=%v, got %v (snapshot=%+v)", tt.reachable, got.Reachable, got)
			}
			if tt.reachable && got.KVCacheUsagePerc != tt.kv {
				t.Fatalf("expected kv=%v, got %v", tt.kv, got.KVCacheUsagePerc)
			}
		})
	}
}

func TestVllmPrometheusAdapter_BoundedConcurrency(t *testing.T) {
	var current int32
	var peak int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cur := atomic.AddInt32(&current, 1)
		for {
			prev := atomic.LoadInt32(&peak)
			if cur <= prev || atomic.CompareAndSwapInt32(&peak, prev, cur) {
				break
			}
		}
		time.Sleep(60 * time.Millisecond)
		atomic.AddInt32(&current, -1)
		_, _ = w.Write([]byte(formatMetrics(0.2, 1, 1)))
	}))
	defer srv.Close()

	adapter := NewVllmPrometheusAdapter(config.Settings{
		MetricsScrapeTimeout: 2 * time.Second,
		MetricsMaxAge:        10 * time.Second,
	})
	adapter.sem = make(chan struct{}, 2)
	defer adapter.Close()

	endpoints := make([]domain.WorkerEndpoint, 6)
	for i := range endpoints {
		endpoints[i] = endpointFromURL(t, fmt.Sprintf("worker-%d", i), srv.URL)
	}

	res := adapter.CollectAll(context.Background(), endpoints)

	if len(res) != len(endpoints) {
		t.Fatalf("expected %d results, got %d", len(endpoints), len(res))
	}
	for _, ep := range endpoints {
		if !res[ep.Key()].Reachable {
			t.Fatalf("expected %s to be reachable", ep.Key())
		}
	}
	if gotPeak := atomic.LoadInt32(&peak); gotPeak > 2 {
		t.Fatalf("expected peak concurrency <= 2, got %d", gotPeak)
	}
	// Prove multiple scrapes ran concurrently without brittle wall-clock upper bounds.
	if gotPeak := atomic.LoadInt32(&peak); gotPeak < 2 {
		t.Fatalf("expected peak concurrency == 2 under 6 concurrent workers, got %d", gotPeak)
	}
}

func TestVllmPrometheusAdapter_ContextCancellation(t *testing.T) {
	t.Run("pre-canceled context makes zero requests", func(t *testing.T) {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			atomic.AddInt32(&calls, 1)
			_, _ = w.Write([]byte(formatMetrics(0.1, 0, 0)))
		}))
		defer srv.Close()

		adapter := NewVllmPrometheusAdapter(config.Settings{
			MetricsScrapeTimeout: 1 * time.Second,
			MetricsMaxAge:        5 * time.Second,
		})
		defer adapter.Close()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		ep := endpointFromURL(t, "worker-0", srv.URL)
		res := adapter.CollectAll(ctx, []domain.WorkerEndpoint{ep})
		if res[ep.Key()].Reachable {
			t.Fatalf("expected unreachable snapshot on canceled context")
		}
		if gotCalls := atomic.LoadInt32(&calls); gotCalls != 0 {
			t.Fatalf("expected 0 HTTP requests, got %d", gotCalls)
		}
	})

	t.Run("mid-scrape cancellation keeps fast endpoint result", func(t *testing.T) {
		fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(formatMetrics(0.25, 0, 1)))
		}))
		defer fastSrv.Close()

		releaseSlow := make(chan struct{})
		slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-releaseSlow:
				_, _ = w.Write([]byte(formatMetrics(0.9, 5, 2)))
			case <-r.Context().Done():
			}
		}))
		defer func() {
			close(releaseSlow)
			slowSrv.Close()
		}()

		adapter := NewVllmPrometheusAdapter(config.Settings{
			MetricsScrapeTimeout: 2 * time.Second,
			MetricsMaxAge:        10 * time.Second,
		})
		defer adapter.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancel()

		fastEp := endpointFromURL(t, "fast-worker", fastSrv.URL)
		slowEp := endpointFromURL(t, "slow-worker", slowSrv.URL)

		res := adapter.CollectAll(ctx, []domain.WorkerEndpoint{fastEp, slowEp})
		if !res[fastEp.Key()].Reachable || res[fastEp.Key()].KVCacheUsagePerc != 0.25 {
			t.Fatalf("expected fast worker valid metric to be preserved, got %+v", res[fastEp.Key()])
		}
		if res[slowEp.Key()].Reachable {
			t.Fatalf("expected slow worker to be unreachable on deadline exceeded, got %+v", res[slowEp.Key()])
		}
	})
}

func TestVllmPrometheusAdapter_CacheFreshnessAndBackgroundRefresh(t *testing.T) {
	var mu sync.Mutex
	currentTime := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return currentTime
	}
	advance := func(d time.Duration) {
		mu.Lock()
		currentTime = currentTime.Add(d)
		mu.Unlock()
	}

	var calls int32
	var respKV atomic.Value
	respKV.Store(0.20)
	var returnError atomic.Bool
	var gate chan struct{}
	var gateMu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		gateMu.Lock()
		g := gate
		gateMu.Unlock()
		if g != nil {
			select {
			case <-g:
			case <-r.Context().Done():
				return
			}
		}
		if returnError.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		kv := respKV.Load().(float64)
		_, _ = w.Write([]byte(formatMetrics(kv, 1, 1)))
	}))
	defer srv.Close()

	adapter := NewVllmPrometheusAdapter(config.Settings{
		MetricsScrapeTimeout: 1 * time.Second,
		MetricsMaxAge:        10 * time.Second,
	})
	adapter.now = getNow
	defer adapter.Close()

	ep := endpointFromURL(t, "worker-cache", srv.URL)
	epKey := ep.Key()

	// 1. Cold miss -> scrapes once.
	res := adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
	if !res[epKey].Reachable || res[epKey].KVCacheUsagePerc != 0.20 {
		t.Fatalf("cold miss failed: %+v", res[epKey])
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("expected 1 call after cold miss, got %d", got)
	}

	// 2. Fresh hit within refreshInterval (2s) -> 0 extra scrapes.
	respKV.Store(0.50)
	advance(1 * time.Second)
	res = adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
	if res[epKey].KVCacheUsagePerc != 0.20 {
		t.Fatalf("expected cached value 0.20, got %v", res[epKey].KVCacheUsagePerc)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("expected still 1 call on fresh hit, got %d", got)
	}

	// 3. Soft-stale window (refreshInterval=2s <= age <= maxAge=10s):
	//    returns previous snapshot immediately without blocking on gate, triggers 1 background refresh.
	refreshGate := make(chan struct{})
	gateMu.Lock()
	gate = refreshGate
	gateMu.Unlock()

	advance(2 * time.Second) // age = 3s
	start := time.Now()
	res = adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("soft-stale hit blocked request path for %v", elapsed)
	}
	if res[epKey].KVCacheUsagePerc != 0.20 {
		t.Fatalf("expected soft-stale cached value 0.20, got %v", res[epKey].KVCacheUsagePerc)
	}

	// Second call while background refresh is in flight should still not start another scrape.
	res = adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
	if res[epKey].KVCacheUsagePerc != 0.20 {
		t.Fatalf("expected soft-stale value during in-flight refresh, got %v", res[epKey].KVCacheUsagePerc)
	}

	// Release background refresh and wait briefly for cache update.
	close(refreshGate)
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		res = adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
		if res[epKey].KVCacheUsagePerc == 0.50 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if res[epKey].KVCacheUsagePerc != 0.50 {
		t.Fatalf("expected updated value 0.50 after background refresh, got %v", res[epKey].KVCacheUsagePerc)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("expected exactly 2 calls after singleflight background refresh, got %d", got)
	}

	gateMu.Lock()
	gate = nil
	gateMu.Unlock()

	// 4. Hard-expired (> maxAge=10s) -> synchronous re-scrape.
	respKV.Store(0.75)
	advance(11 * time.Second)
	res = adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
	if res[epKey].KVCacheUsagePerc != 0.75 {
		t.Fatalf("expected synchronous refresh value 0.75, got %v", res[epKey].KVCacheUsagePerc)
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Fatalf("expected 3 calls after hard expiry, got %d", got)
	}

	// 5. Negative cache backoff on failure.
	returnError.Store(true)
	advance(11 * time.Second)
	res = adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
	if res[epKey].Reachable {
		t.Fatalf("expected unreachable snapshot on HTTP 503")
	}
	if got := atomic.LoadInt32(&calls); got != 4 {
		t.Fatalf("expected 4 calls after failure, got %d", got)
	}
	advance(1 * time.Second) // < failureTTL (2s)
	res = adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
	if res[epKey].Reachable {
		t.Fatalf("expected cached unreachable snapshot within failureTTL")
	}
	if got := atomic.LoadInt32(&calls); got != 4 {
		t.Fatalf("expected no re-scrape within failureTTL, got %d calls", got)
	}

	// Recovery after failureTTL.
	returnError.Store(false)
	respKV.Store(0.15)
	advance(2 * time.Second)
	res = adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
	if !res[epKey].Reachable || res[epKey].KVCacheUsagePerc != 0.15 {
		t.Fatalf("expected recovery after failureTTL, got %+v", res[epKey])
	}
	if got := atomic.LoadInt32(&calls); got != 5 {
		t.Fatalf("expected 5 calls after recovery, got %d", got)
	}

	// 6. Pod IP change for same pod name invalidates cache (distinct cache key).
	altSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(formatMetrics(0.88, 7, 3)))
	}))
	defer altSrv.Close()
	epSameNameNewAddr := endpointFromURL(t, ep.Name, altSrv.URL)
	res = adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{epSameNameNewAddr})
	if !res[epKey].Reachable || res[epKey].KVCacheUsagePerc != 0.88 {
		t.Fatalf("expected new cache key for updated endpoint address, got %+v", res[epKey])
	}
}

func TestVllmPrometheusAdapter_SingleflightCoalescing(t *testing.T) {
	var calls int32
	gate := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		select {
		case <-gate:
			_, _ = w.Write([]byte(formatMetrics(0.44, 2, 1)))
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	adapter := NewVllmPrometheusAdapter(config.Settings{
		MetricsScrapeTimeout: 2 * time.Second,
		MetricsMaxAge:        10 * time.Second,
	})
	defer adapter.Close()

	ep := endpointFromURL(t, "worker-sf", srv.URL)

	const callers = 8
	var wg sync.WaitGroup
	wg.Add(callers)
	results := make([]domain.EndpointMetrics, callers)

	for i := 0; i < callers; i++ {
		go func(idx int) {
			defer wg.Done()
			res := adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
			results[idx] = res[ep.Key()]
		}(i)
	}

	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()

	if gotCalls := atomic.LoadInt32(&calls); gotCalls != 1 {
		t.Fatalf("expected exactly 1 coalesced HTTP request, got %d", gotCalls)
	}
	for i, got := range results {
		if !got.Reachable || got.KVCacheUsagePerc != 0.44 {
			t.Fatalf("caller %d expected valid coalesced snapshot, got %+v", i, got)
		}
	}
}

func TestVllmPrometheusAdapter_CollisionSafeAcrossClusters(t *testing.T) {
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(formatMetrics(0.95, 8, 4)))
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(formatMetrics(0.05, 0, 0)))
	}))
	defer srvB.Close()

	epA := endpointFromURL(t, "worker-0", srvA.URL)
	epA.ClusterID = "cluster-a"
	epB := endpointFromURL(t, "worker-0", srvB.URL)
	epB.ClusterID = "cluster-b"

	adapter := NewVllmPrometheusAdapter(config.Settings{
		MetricsScrapeTimeout: time.Second,
		MetricsMaxAge:        5 * time.Second,
	})
	defer adapter.Close()

	res := adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{epA, epB})
	if len(res) != 2 {
		t.Fatalf("expected 2 distinct metrics entries for equal pod names across clusters, got %d: %+v", len(res), res)
	}
	gotA, okA := res[epA.Key()]
	gotB, okB := res[epB.Key()]
	if !okA || !okB {
		t.Fatalf("missing cluster-scoped keys %q / %q in %+v", epA.Key(), epB.Key(), res)
	}
	if gotA.ClusterID != "cluster-a" || gotA.EndpointKey != epA.Key() || gotA.KVCacheUsagePerc != 0.95 || gotA.WaitingRequests != 8 {
		t.Fatalf("unexpected cluster-a snapshot: %+v", gotA)
	}
	if gotB.ClusterID != "cluster-b" || gotB.EndpointKey != epB.Key() || gotB.KVCacheUsagePerc != 0.05 || gotB.WaitingRequests != 0 {
		t.Fatalf("unexpected cluster-b snapshot: %+v", gotB)
	}
}

func TestVllmPrometheusAdapter_SemaphoreStarvationDoesNotNegativeCache(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(formatMetrics(0.12, 0, 1)))
	}))
	defer srv.Close()

	adapter := NewVllmPrometheusAdapter(config.Settings{
		MetricsScrapeTimeout: 100 * time.Millisecond,
		MetricsMaxAge:        10 * time.Second,
	})
	adapter.sem = make(chan struct{}, 1)
	defer adapter.Close()

	// Saturate the semaphore so the first CollectAll waits without starting its HTTP scrape.
	adapter.sem <- struct{}{}
	ep := endpointFromURL(t, "healthy-worker", srv.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	first := adapter.CollectAll(ctx, []domain.WorkerEndpoint{ep})
	if first[ep.Key()].Reachable {
		t.Fatalf("expected unreachable result when caller timed out waiting for semaphore")
	}

	adapter.mu.Lock()
	_, negativeCached := adapter.cache[endpointCacheKey(ep)]
	adapter.mu.Unlock()
	if negativeCached {
		t.Fatal("expected semaphore wait not to negative-cache worker before an HTTP scrape ran")
	}

	// Release semaphore; the queued flight now runs immediately and succeeds.
	<-adapter.sem
	second := adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
	if !second[ep.Key()].Reachable || second[ep.Key()].KVCacheUsagePerc != 0.12 {
		t.Fatalf("expected healthy worker reachable after semaphore release, got %+v", second[ep.Key()])
	}
}

func TestVllmPrometheusAdapter_IPv6Endpoint(t *testing.T) {
	lis, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(formatMetrics(0.31, 1, 2)))
	}))
	srv.Listener = lis
	srv.Start()
	defer srv.Close()

	ep := endpointFromURL(t, "ipv6-worker", srv.URL)
	if ep.Address != "::1" {
		t.Fatalf("expected IPv6 literal ::1, got %q", ep.Address)
	}

	adapter := NewVllmPrometheusAdapter(config.Settings{
		MetricsScrapeTimeout: time.Second,
		MetricsMaxAge:        5 * time.Second,
	})
	defer adapter.Close()

	res := adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
	got := res[ep.Key()]
	if !got.Reachable || got.KVCacheUsagePerc != 0.31 || got.WaitingRequests != 1 || got.RunningRequests != 2 {
		t.Fatalf("expected reachable IPv6 worker snapshot, got %+v", got)
	}
}

func TestVllmPrometheusAdapter_OversizedBodyRejected(t *testing.T) {
	prefix := formatMetrics(0.25, 0, 1)
	padding := strings.Repeat("# pad\n", (maxResponseBodyBytes/6)+10)
	oversized := prefix + padding
	if len(oversized) <= maxResponseBodyBytes {
		t.Fatalf("test setup error: payload size %d <= %d", len(oversized), maxResponseBodyBytes)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(oversized))
	}))
	defer srv.Close()

	adapter := NewVllmPrometheusAdapter(config.Settings{
		MetricsScrapeTimeout: 2 * time.Second,
		MetricsMaxAge:        5 * time.Second,
	})
	defer adapter.Close()

	ep := endpointFromURL(t, "oversized-worker", srv.URL)
	res := adapter.CollectAll(context.Background(), []domain.WorkerEndpoint{ep})
	if res[ep.Key()].Reachable {
		t.Fatalf("expected oversized /metrics body (> %d bytes) to fail closed as unreachable", maxResponseBodyBytes)
	}
}
