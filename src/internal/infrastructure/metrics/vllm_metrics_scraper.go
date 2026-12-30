// Package metrics implements the vLLM Prometheus /metrics scraper adapter for the EPP.
package metrics

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

const (
	// defaultScrapeTimeout bounds a single HTTP /metrics scrape request.
	defaultScrapeTimeout = 1500 * time.Millisecond
	// defaultMaxAge is the maximum age before a cached reachable snapshot requires blocking refresh.
	defaultMaxAge = 10 * time.Second
	// defaultMaxConcurrency limits simultaneous outbound /metrics scrapes.
	defaultMaxConcurrency = 8
	// maxRefreshInterval caps the soft-stale background refresh cadence (and failure TTL).
	maxRefreshInterval = 2 * time.Second
	// minRefreshInterval floors the soft-stale refresh cadence when maxAge permits.
	minRefreshInterval = 100 * time.Millisecond
	// maxScannerLineBytes bounds the buffer allocated for a single Prometheus exposition line.
	maxScannerLineBytes = 1024 * 1024
	// maxResponseBodyBytes caps the amount of /metrics response data read per scrape.
	maxResponseBodyBytes = 2 * 1024 * 1024
	// maxErrorDrainBytes caps bytes drained from non-200 bodies to enable keep-alive reuse.
	maxErrorDrainBytes = 4096
	// pruneCacheThreshold is the map size above which CollectAll sweeps very old cache entries.
	pruneCacheThreshold = 128
)

// cachedMetricEntry wraps a cached EndpointMetrics snapshot for a worker endpoint key.
type cachedMetricEntry struct {
	snapshot domain.EndpointMetrics
}

// scrapeFlight coordinates callers waiting on an in-progress singleflight scrape.
type scrapeFlight struct {
	done   chan struct{}
	result domain.EndpointMetrics
}

// VllmPrometheusAdapter scrapes real-time KV-cache and queue gauges from vLLM workers
// using bounded concurrency, singleflight coalescing, and freshness-aware caching.
type VllmPrometheusAdapter struct {
	settings        config.Settings
	httpClient      *http.Client
	scrapeTimeout   time.Duration
	maxAge          time.Duration
	refreshInterval time.Duration
	failureTTL      time.Duration
	sem             chan struct{}
	baseCtx         context.Context
	cancel          context.CancelFunc
	wg              sync.WaitGroup
	now             func() time.Time

	mu       sync.Mutex
	closed   bool
	cache    map[string]cachedMetricEntry
	inFlight map[string]*scrapeFlight
}

// NewVllmPrometheusAdapter creates a new VllmPrometheusAdapter with bounded concurrency
// and freshness-aware snapshot caching derived from settings.
func NewVllmPrometheusAdapter(settings config.Settings) *VllmPrometheusAdapter {
	scrapeTimeout := settings.MetricsScrapeTimeout
	if scrapeTimeout <= 0 {
		scrapeTimeout = defaultScrapeTimeout
	}
	maxAge := settings.MetricsMaxAge
	if maxAge <= 0 {
		maxAge = defaultMaxAge
	}
	// Derive refreshInterval as maxAge/2, clamped to [minRefreshInterval, maxRefreshInterval]
	// (skipping the lower clamp if maxAge itself is not larger than minRefreshInterval).
	refreshInterval := maxAge / 2
	if refreshInterval > maxRefreshInterval {
		refreshInterval = maxRefreshInterval
	}
	if refreshInterval < minRefreshInterval && maxAge > minRefreshInterval {
		refreshInterval = minRefreshInterval
	}
	maxConcurrency := defaultMaxConcurrency

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = maxConcurrency

	baseCtx, cancel := context.WithCancel(context.Background())

	return &VllmPrometheusAdapter{
		settings: settings,
		httpClient: &http.Client{
			Timeout:   scrapeTimeout,
			Transport: transport,
		},
		scrapeTimeout:   scrapeTimeout,
		maxAge:          maxAge,
		refreshInterval: refreshInterval,
		failureTTL:      refreshInterval,
		sem:             make(chan struct{}, maxConcurrency),
		baseCtx:         baseCtx,
		cancel:          cancel,
		now:             func() time.Time { return time.Now().UTC() },
		cache:           make(map[string]cachedMetricEntry),
		inFlight:        make(map[string]*scrapeFlight),
	}
}

// Close cancels any in-flight background scrapes, waits for worker goroutines to exit,
// and closes idle keep-alive connections held by the underlying HTTP client.
func (a *VllmPrometheusAdapter) Close() {
	a.mu.Lock()
	a.closed = true
	a.cancel()
	a.mu.Unlock()
	a.wg.Wait()
	if a.httpClient != nil {
		a.httpClient.CloseIdleConnections()
	}
}

// endpointCacheKey combines the logical endpoint key with its socket address so pod IP
// or port changes never reuse stale cached metrics.
func endpointCacheKey(ep domain.WorkerEndpoint) string {
	return fmt.Sprintf("%s|%s", ep.Key(), net.JoinHostPort(ep.Address, strconv.Itoa(ep.Port)))
}

// pendingScrape pairs a worker endpoint with the scrapeFlight its caller is awaiting.
type pendingScrape struct {
	ep     domain.WorkerEndpoint
	flight *scrapeFlight
}

// CollectAll returns freshness-aware metrics snapshots for every candidate endpoint.
// Fresh hits return immediately; soft-stale reachable hits return immediately while
// triggering a singleflight background refresh; cold or expired entries are scraped
// concurrently with bounded parallelism.
func (a *VllmPrometheusAdapter) CollectAll(
	ctx context.Context,
	endpoints []domain.WorkerEndpoint,
) map[string]domain.EndpointMetrics {
	results := make(map[string]domain.EndpointMetrics, len(endpoints))
	if len(endpoints) == 0 {
		return results
	}

	now := a.now().UTC()
	if ctx.Err() != nil {
		for _, ep := range endpoints {
			results[ep.Key()] = unreachableSnapshotForEndpoint(ep, now)
		}
		return results
	}

	var pending []pendingScrape

	a.mu.Lock()
	// Opportunistically evict entries older than maxAge*10 once the cache grows past
	// pruneCacheThreshold so churned pods do not leak memory indefinitely.
	if len(a.cache) > pruneCacheThreshold {
		cutoff := now.Add(-a.maxAge * 10)
		for k, entry := range a.cache {
			if entry.snapshot.ScrapedAt.Before(cutoff) {
				delete(a.cache, k)
			}
		}
	}

	for _, ep := range endpoints {
		key := endpointCacheKey(ep)
		epKey := ep.Key()
		entry, ok := a.cache[key]
		if ok {
			age := now.Sub(entry.snapshot.ScrapedAt)
			// Tier 1a: fresh reachable snapshot — serve directly from cache.
			if entry.snapshot.Reachable && age >= 0 && age < a.refreshInterval {
				results[epKey] = entry.snapshot
				continue
			}
			// Tier 1b: recently failed scrape — negative-cache for failureTTL to avoid hammering dead pods.
			if !entry.snapshot.Reachable && age >= 0 && age < a.failureTTL {
				results[epKey] = entry.snapshot
				continue
			}
			// Tier 2: soft-stale reachable snapshot (refreshInterval <= age <= maxAge) — serve
			// immediately while kicking off a non-blocking singleflight background refresh.
			if entry.snapshot.Reachable && age >= a.refreshInterval && age <= a.maxAge {
				results[epKey] = entry.snapshot
				if !a.closed {
					a.getOrStartFlightLocked(key, ep)
				}
				continue
			}
		}

		// Tier 3: cold or hard-expired entry — join or start a scrape and wait for its result.
		if a.closed {
			results[epKey] = unreachableSnapshotForEndpoint(ep, now)
			continue
		}
		flight := a.getOrStartFlightLocked(key, ep)
		pending = append(pending, pendingScrape{ep: ep, flight: flight})
	}
	a.mu.Unlock()

	for _, p := range pending {
		epKey := p.ep.Key()
		select {
		case <-p.flight.done:
			results[epKey] = p.flight.result
		case <-ctx.Done():
			select {
			case <-p.flight.done:
				results[epKey] = p.flight.result
			default:
				results[epKey] = unreachableSnapshotForEndpoint(p.ep, a.now().UTC())
			}
		}
	}

	return results
}

// getOrStartFlightLocked returns an existing in-flight scrape for key or launches a new
// bounded-concurrency scrape goroutine. Caller must hold a.mu.
func (a *VllmPrometheusAdapter) getOrStartFlightLocked(key string, ep domain.WorkerEndpoint) *scrapeFlight {
	if existing, ok := a.inFlight[key]; ok {
		return existing
	}

	flight := &scrapeFlight{done: make(chan struct{})}
	a.inFlight[key] = flight
	a.wg.Add(1)

	go func() {
		defer a.wg.Done()
		// Acquire the concurrency slot before starting scrapeTimeout so semaphore queueing
		// never consumes a worker's HTTP deadline or negative-caches a healthy worker.
		select {
		case a.sem <- struct{}{}:
		case <-a.baseCtx.Done():
			a.finishFlight(key, flight, unreachableSnapshotForEndpoint(ep, a.now().UTC()), false)
			return
		}

		// Derive the timeout from a.baseCtx (not a single caller's ctx) so one cancelled
		// request never aborts a coalesced singleflight scrape shared by other callers.
		scrapeCtx, cancel := context.WithTimeout(a.baseCtx, a.scrapeTimeout)
		snap := a.scrapeEndpoint(scrapeCtx, ep)
		cancel()
		<-a.sem

		a.finishFlight(key, flight, snap, true)
	}()

	return flight
}

// finishFlight records snap in the cache when cacheable (i.e. an actual scrape ran),
// clears inFlight[key], and releases all waiters on flight.done.
func (a *VllmPrometheusAdapter) finishFlight(key string, flight *scrapeFlight, snap domain.EndpointMetrics, cacheable bool) {
	a.mu.Lock()
	if cacheable && !a.closed {
		a.cache[key] = cachedMetricEntry{snapshot: snap}
	}
	delete(a.inFlight, key)
	flight.result = snap
	close(flight.done)
	a.mu.Unlock()
}

// scrapeEndpoint fetches and parses http://<addr>:<port>/metrics for a single worker,
// returning an unreachable snapshot on any HTTP, transport, or parse error.
func (a *VllmPrometheusAdapter) scrapeEndpoint(
	ctx context.Context,
	ep domain.WorkerEndpoint,
) domain.EndpointMetrics {
	scrapedAt := a.now().UTC()
	url := fmt.Sprintf("http://%s/metrics", net.JoinHostPort(ep.Address, strconv.Itoa(ep.Port)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return unreachableSnapshotForEndpoint(ep, scrapedAt)
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return unreachableSnapshotForEndpoint(ep, a.now().UTC())
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorDrainBytes))
		return unreachableSnapshotForEndpoint(ep, a.now().UTC())
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes+1))
	if err != nil || len(bodyBytes) > maxResponseBodyBytes {
		return unreachableSnapshotForEndpoint(ep, a.now().UTC())
	}

	snap := parsePrometheusTextAt(ep.Name, string(bodyBytes), a.now().UTC())
	snap.ClusterID = ep.ClusterID
	snap.EndpointKey = ep.Key()
	return snap
}

// unreachableSnapshotForEndpoint returns an unreachable EndpointMetrics populated with
// ep's identity fields (Name, ClusterID, EndpointKey).
func unreachableSnapshotForEndpoint(ep domain.WorkerEndpoint, scrapedAt time.Time) domain.EndpointMetrics {
	snap := unreachableSnapshotAt(ep.Name, scrapedAt)
	snap.ClusterID = ep.ClusterID
	snap.EndpointKey = ep.Key()
	return snap
}

// unreachableSnapshotAt constructs a zero-valued unreachable EndpointMetrics snapshot.
func unreachableSnapshotAt(endpointName string, scrapedAt time.Time) domain.EndpointMetrics {
	return domain.EndpointMetrics{
		EndpointName:     endpointName,
		KVCacheUsagePerc: 0.0,
		WaitingRequests:  0,
		RunningRequests:  0,
		Reachable:        false,
		ScrapedAt:        scrapedAt,
	}
}

// isTargetMetric reports whether name is one of the vLLM Prometheus metrics consumed by routing.
func isTargetMetric(name string) bool {
	switch name {
	case "vllm:gpu_cache_usage_perc",
		"vllm:cpu_cache_usage_perc",
		"vllm:kv_cache_usage_perc",
		"vllm:num_requests_waiting",
		"vllm:num_requests_running":
		return true
	default:
		return false
	}
}

// ParsePrometheusText parses raw Prometheus exposition text into domain.EndpointMetrics.
// All three vLLM signal groups (KV-cache usage, waiting requests, running requests) must
// be present with finite non-negative values; malformed or incomplete payloads return
// Reachable=false. WaitingRequests counts queued requests (vllm:num_requests_waiting),
// not queued tokens.
func ParsePrometheusText(endpointName, rawText string) domain.EndpointMetrics {
	return parsePrometheusTextAt(endpointName, rawText, time.Now().UTC())
}

// parsePrometheusTextAt parses Prometheus exposition text using the caller-supplied
// scrapedAt timestamp.
func parsePrometheusTextAt(endpointName, rawText string, scrapedAt time.Time) domain.EndpointMetrics {
	var (
		kvCache    float64
		waiting    int
		running    int
		sawKVCache bool
		sawWaiting bool
		sawRunning bool
	)

	scanner := bufio.NewScanner(strings.NewReader(rawText))
	scanner.Buffer(make([]byte, 0, 64*1024), maxScannerLineBytes)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		rawName := extractMetricName(line)
		if !isTargetMetric(rawName) {
			continue
		}

		name, val, ok := parseMetricLine(line)
		if !ok || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
			return unreachableSnapshotAt(endpointName, scrapedAt)
		}

		switch name {
		case "vllm:gpu_cache_usage_perc", "vllm:cpu_cache_usage_perc", "vllm:kv_cache_usage_perc":
			// Take the maximum utilization across KV-cache gauge variants/label sets.
			sawKVCache = true
			if val > kvCache {
				kvCache = val
			}
		case "vllm:num_requests_waiting":
			// Sum integer queue counts across label sets while guarding against int32 overflow.
			if val > float64(math.MaxInt32) || math.Trunc(val) != val {
				return unreachableSnapshotAt(endpointName, scrapedAt)
			}
			n := int(val)
			if waiting > math.MaxInt32-n {
				return unreachableSnapshotAt(endpointName, scrapedAt)
			}
			waiting += n
			sawWaiting = true
		case "vllm:num_requests_running":
			// Sum integer running counts across label sets while guarding against int32 overflow.
			if val > float64(math.MaxInt32) || math.Trunc(val) != val {
				return unreachableSnapshotAt(endpointName, scrapedAt)
			}
			n := int(val)
			if running > math.MaxInt32-n {
				return unreachableSnapshotAt(endpointName, scrapedAt)
			}
			running += n
			sawRunning = true
		}
	}

	if err := scanner.Err(); err != nil {
		return unreachableSnapshotAt(endpointName, scrapedAt)
	}
	if !sawKVCache || !sawWaiting || !sawRunning {
		return unreachableSnapshotAt(endpointName, scrapedAt)
	}

	return domain.EndpointMetrics{
		EndpointName:     endpointName,
		KVCacheUsagePerc: kvCache,
		WaitingRequests:  waiting,
		RunningRequests:  running,
		Reachable:        true,
		ScrapedAt:        scrapedAt,
	}
}

// isMetricNameStart reports whether b is a valid leading byte for a Prometheus metric name.
func isMetricNameStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == ':'
}

// isMetricNameChar reports whether b is a valid continuation byte for a Prometheus metric name.
func isMetricNameChar(b byte) bool {
	return isMetricNameStart(b) || (b >= '0' && b <= '9')
}

// extractMetricName returns the leading Prometheus metric name token from line, or "".
func extractMetricName(line string) string {
	if len(line) == 0 || !isMetricNameStart(line[0]) {
		return ""
	}
	i := 1
	for i < len(line) && isMetricNameChar(line[i]) {
		i++
	}
	return line[:i]
}

// parseMetricLine parses a single Prometheus sample line (with optional labels and
// integer timestamp) into its metric name and float64 value.
func parseMetricLine(line string) (string, float64, bool) {
	name := extractMetricName(line)
	if name == "" {
		return "", 0, false
	}

	idx := len(name)
	if idx < len(line) && line[idx] == '{' {
		// Track quote and backslash-escape state so "}" or "\"" inside label values
		// does not prematurely terminate the label block.
		idx++
		inQuotes := false
		escaped := false
		closed := false
		for idx < len(line) {
			ch := line[idx]
			if inQuotes {
				if escaped {
					escaped = false
				} else if ch == '\\' {
					escaped = true
				} else if ch == '"' {
					inQuotes = false
				}
			} else {
				if ch == '"' {
					inQuotes = true
				} else if ch == '}' {
					idx++
					closed = true
					break
				}
			}
			idx++
		}
		if !closed {
			return name, 0, false
		}
	}

	if idx >= len(line) || (line[idx] != ' ' && line[idx] != '\t') {
		return name, 0, false
	}

	fields := strings.Fields(line[idx:])
	if len(fields) < 1 || len(fields) > 2 {
		return name, 0, false
	}
	if len(fields) == 2 {
		if _, err := strconv.ParseInt(fields[1], 10, 64); err != nil {
			ts, floatErr := strconv.ParseFloat(fields[1], 64)
			if floatErr != nil || math.IsNaN(ts) || math.IsInf(ts, 0) || ts < 0 {
				return name, 0, false
			}
		}
	}

	val, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return name, 0, false
	}

	return name, val, true
}
