// Package metrics implements the vLLM Prometheus /metrics scraper adapter for the EPP.
package metrics

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

const (
	defaultScrapeTimeout  = 1500 * time.Millisecond
	defaultMaxAge         = 10 * time.Second
	defaultMaxConcurrency = 8
	maxRefreshInterval    = 2 * time.Second
	minRefreshInterval    = 100 * time.Millisecond
	maxScannerLineBytes   = 1024 * 1024
	maxResponseBodyBytes  = 2 * 1024 * 1024
	maxErrorDrainBytes    = 4096
	pruneCacheThreshold   = 128
)

type cachedMetricEntry struct {
	snapshot domain.EndpointMetrics
}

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

// Close cancels any in-flight background scrapes and waits for worker goroutines to exit.
func (a *VllmPrometheusAdapter) Close() {
	a.mu.Lock()
	a.closed = true
	a.cancel()
	a.mu.Unlock()
	a.wg.Wait()
}

func endpointCacheKey(ep domain.WorkerEndpoint) string {
	return fmt.Sprintf("%s|%s:%d", ep.Key(), ep.Address, ep.Port)
}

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
			if entry.snapshot.Reachable && age >= 0 && age < a.refreshInterval {
				results[epKey] = entry.snapshot
				continue
			}
			if !entry.snapshot.Reachable && age >= 0 && age < a.failureTTL {
				results[epKey] = entry.snapshot
				continue
			}
			if entry.snapshot.Reachable && age >= a.refreshInterval && age <= a.maxAge {
				results[epKey] = entry.snapshot
				if !a.closed {
					a.getOrStartFlightLocked(key, ep)
				}
				continue
			}
		}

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

func (a *VllmPrometheusAdapter) getOrStartFlightLocked(key string, ep domain.WorkerEndpoint) *scrapeFlight {
	if existing, ok := a.inFlight[key]; ok {
		return existing
	}

	flight := &scrapeFlight{done: make(chan struct{})}
	a.inFlight[key] = flight
	a.wg.Add(1)

	go func() {
		defer a.wg.Done()
		scrapeCtx, cancel := context.WithTimeout(a.baseCtx, a.scrapeTimeout)
		defer cancel()

		var snap domain.EndpointMetrics
		select {
		case a.sem <- struct{}{}:
			snap = a.scrapeEndpoint(scrapeCtx, ep)
			<-a.sem
		case <-scrapeCtx.Done():
			snap = unreachableSnapshotForEndpoint(ep, a.now().UTC())
		}

		a.mu.Lock()
		if !a.closed {
			a.cache[key] = cachedMetricEntry{snapshot: snap}
		}
		delete(a.inFlight, key)
		flight.result = snap
		close(flight.done)
		a.mu.Unlock()
	}()

	return flight
}

func (a *VllmPrometheusAdapter) scrapeEndpoint(
	ctx context.Context,
	ep domain.WorkerEndpoint,
) domain.EndpointMetrics {
	scrapedAt := a.now().UTC()
	url := fmt.Sprintf("http://%s:%d/metrics", ep.Address, ep.Port)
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

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
	if err != nil {
		return unreachableSnapshotForEndpoint(ep, a.now().UTC())
	}

	snap := parsePrometheusTextAt(ep.Name, string(bodyBytes), a.now().UTC())
	snap.ClusterID = ep.ClusterID
	snap.EndpointKey = ep.Key()
	return snap
}

func unreachableSnapshotForEndpoint(ep domain.WorkerEndpoint, scrapedAt time.Time) domain.EndpointMetrics {
	snap := unreachableSnapshotAt(ep.Name, scrapedAt)
	snap.ClusterID = ep.ClusterID
	snap.EndpointKey = ep.Key()
	return snap
}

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
			sawKVCache = true
			if val > kvCache {
				kvCache = val
			}
		case "vllm:num_requests_waiting":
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

func isMetricNameStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == ':'
}

func isMetricNameChar(b byte) bool {
	return isMetricNameStart(b) || (b >= '0' && b <= '9')
}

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

func parseMetricLine(line string) (string, float64, bool) {
	name := extractMetricName(line)
	if name == "" {
		return "", 0, false
	}

	idx := len(name)
	if idx < len(line) && line[idx] == '{' {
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
			return name, 0, false
		}
	}

	val, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return name, 0, false
	}

	return name, val, true
}
