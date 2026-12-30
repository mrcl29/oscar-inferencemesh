// Package application contains the use-case orchestrators and policies for the
// OSCAR InferenceMesh Endpoint Picker (EPP).
package application

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

var (
	// ErrNoReadyWorkers indicates discovery ran without returning any ready worker before the wait deadline.
	ErrNoReadyWorkers = errors.New("no ready workers before wait deadline")
	// ErrDiscoveryFailed indicates endpoint discovery returned errors throughout the wait window.
	ErrDiscoveryFailed = errors.New("endpoint discovery failed")
)

// WaitForReadyEndpoints polls discovery until at least one ready endpoint appears or the wait expires.
func WaitForReadyEndpoints(ctx context.Context, timeout, interval time.Duration, discover func(context.Context) ([]domain.WorkerEndpoint, error)) ([]domain.WorkerEndpoint, error) {
	if interval <= 0 {
		interval = 50 * time.Millisecond
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Track whether at least one discovery call succeeded so a timeout after empty
	// results reports ErrNoReadyWorkers, whereas persistent errors report ErrDiscoveryFailed.
	var sawSuccess bool
	var lastErr error

	deadlineOutcome := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !sawSuccess && lastErr != nil {
			return fmt.Errorf("%w: %v", ErrDiscoveryFailed, lastErr)
		}
		return ErrNoReadyWorkers
	}

	for {
		if waitCtx.Err() != nil {
			return nil, deadlineOutcome()
		}
		endpoints, err := discover(waitCtx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			sawSuccess = true
			lastErr = nil
		} else if !errors.Is(err, context.Canceled) && (!errors.Is(err, context.DeadlineExceeded) || waitCtx.Err() == nil) {
			lastErr = err
		}
		if waitCtx.Err() != nil {
			return nil, deadlineOutcome()
		}
		if err == nil {
			ready := filterReadyEndpoints(endpoints)
			if len(ready) > 0 {
				return ready, nil
			}
		}
		ticker := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			ticker.Stop()
			return nil, ctx.Err()
		case <-waitCtx.Done():
			ticker.Stop()
			return nil, deadlineOutcome()
		case <-ticker.C:
		}
	}
}

// filterReadyEndpoints returns only endpoints whose Ready flag is true.
func filterReadyEndpoints(endpoints []domain.WorkerEndpoint) []domain.WorkerEndpoint {
	ready := make([]domain.WorkerEndpoint, 0, len(endpoints))
	for _, endpoint := range endpoints {
		if endpoint.Ready {
			ready = append(ready, endpoint)
		}
	}
	return ready
}

// PassThroughSelector implements domain.EndpointSelectorPort as a verifiable no-op.
// It inspects candidate endpoints and metrics snapshots, delegates actual routing
// to the default Kubernetes/Envoy service, and attaches x-oscar-epp-* headers.
type PassThroughSelector struct{}

// NewPassThroughSelector returns a new PassThroughSelector instance.
func NewPassThroughSelector() *PassThroughSelector {
	return &PassThroughSelector{}
}

// SelectEndpoint records candidate state and returns a pass-through routing decision.
func (s *PassThroughSelector) SelectEndpoint(
	reqCtx domain.InferenceRequestContext,
	endpoints []domain.WorkerEndpoint,
	metrics map[string]domain.EndpointMetrics,
) domain.RoutingDecision {
	observedTarget := "envoy-default"
	if len(endpoints) > 0 {
		observedTarget = endpoints[0].SocketAddress()
	}

	headers := map[string]string{
		"x-oscar-epp-mode":            string(domain.RoutingModePassThrough),
		"x-oscar-epp-verified":        "true",
		"x-oscar-epp-request-id":      reqCtx.RequestID,
		"x-oscar-epp-candidates":      strconv.Itoa(len(endpoints)),
		"x-oscar-epp-observed-target": observedTarget,
	}

	return domain.RoutingDecision{
		RequestID:        reqCtx.RequestID,
		Model:            reqCtx.Model,
		Mode:             domain.RoutingModePassThrough,
		SelectedEndpoint: "",
		Reason: fmt.Sprintf(
			"No-op pass-through decision: observed %d candidate(s) and %d metric snapshot(s); delegating routing to default upstream pool.",
			len(endpoints),
			len(metrics),
		),
		CandidateCount:  len(endpoints),
		ResponseHeaders: headers,
		DecidedAt:       time.Now().UTC(),
	}
}

// defaultMaxMetricsAge is used when NewActiveSelectorWithWeights receives a non-positive maxAge.
const defaultMaxMetricsAge = 10 * time.Second

// CompositeWeights configures the linear scoring weights used in composite_score mode.
type CompositeWeights struct {
	KV      float64
	Waiting float64
	Running float64
}

// DefaultCompositeWeights returns the baseline weights for composite_score routing.
func DefaultCompositeWeights() CompositeWeights {
	return CompositeWeights{
		KV:      1.0,
		Waiting: 0.5,
		Running: 0.1,
	}
}

// sanitizeCompositeWeights replaces negative, non-finite, or all-zero weights with defaults.
func sanitizeCompositeWeights(w CompositeWeights) CompositeWeights {
	if math.IsNaN(w.KV) || math.IsInf(w.KV, 0) || w.KV < 0 ||
		math.IsNaN(w.Waiting) || math.IsInf(w.Waiting, 0) || w.Waiting < 0 ||
		math.IsNaN(w.Running) || math.IsInf(w.Running, 0) || w.Running < 0 {
		return DefaultCompositeWeights()
	}
	if w.KV+w.Waiting+w.Running <= 0 {
		return DefaultCompositeWeights()
	}
	return w
}

// ActiveSelector implements domain.EndpointSelectorPort by ranking ready workers
// using fresh telemetry (composite_score, least_kv_cache, least_queue_depth),
// with deterministic tie-breaking and round-robin fallback when telemetry is missing or stale.
type ActiveSelector struct {
	mode          domain.RoutingMode
	maxMetricsAge time.Duration
	weights       CompositeWeights
	now           func() time.Time
	rrCounter     uint64
}

// NewActiveSelector creates an ActiveSelector configured with default composite weights.
func NewActiveSelector(mode domain.RoutingMode, maxMetricsAge time.Duration) *ActiveSelector {
	return NewActiveSelectorWithWeights(mode, maxMetricsAge, DefaultCompositeWeights())
}

// NewActiveSelectorWithWeights creates an ActiveSelector with explicit composite_score weights.
// Invalid (negative, NaN, Inf) or all-zero weights fall back to DefaultCompositeWeights.
func NewActiveSelectorWithWeights(mode domain.RoutingMode, maxMetricsAge time.Duration, weights CompositeWeights) *ActiveSelector {
	switch mode {
	case domain.RoutingModeCompositeScore, domain.RoutingModeLeastKVCache, domain.RoutingModeLeastQueueDepth:
	default:
		mode = domain.RoutingModeCompositeScore
	}
	if maxMetricsAge <= 0 {
		maxMetricsAge = defaultMaxMetricsAge
	}
	return &ActiveSelector{
		mode:          mode,
		maxMetricsAge: maxMetricsAge,
		weights:       sanitizeCompositeWeights(weights),
		now:           func() time.Time { return time.Now().UTC() },
	}
}

// scoredEndpoint pairs a ready worker endpoint with its fresh metrics snapshot and computed score.
type scoredEndpoint struct {
	endpoint domain.WorkerEndpoint
	metrics  domain.EndpointMetrics
	score    float64
}

// lookupEndpointMetrics retrieves metrics for ep using its canonical ClusterID/Namespace/Name key.
// The bare-name fallback is restricted to unclustered endpoints with unkeyed metric entries to
// prevent cross-cluster collisions when distinct clusters share identical pod names.
func lookupEndpointMetrics(metrics map[string]domain.EndpointMetrics, ep domain.WorkerEndpoint) (domain.EndpointMetrics, bool) {
	if m, ok := metrics[ep.Key()]; ok {
		return m, true
	}
	if ep.ClusterID == "" {
		if m, ok := metrics[ep.Name]; ok && m.ClusterID == "" && m.EndpointKey == "" {
			return m, true
		}
	}
	return domain.EndpointMetrics{}, false
}

// SelectEndpoint chooses a ready endpoint according to the active routing policy.
func (s *ActiveSelector) SelectEndpoint(
	reqCtx domain.InferenceRequestContext,
	endpoints []domain.WorkerEndpoint,
	metrics map[string]domain.EndpointMetrics,
) domain.RoutingDecision {
	now := s.now().UTC()
	ready := filterReadyEndpoints(endpoints)
	sort.Slice(ready, func(i, j int) bool {
		ki, kj := ready[i].Key(), ready[j].Key()
		if ki != kj {
			return ki < kj
		}
		return ready[i].SocketAddress() < ready[j].SocketAddress()
	})

	if len(ready) == 0 {
		return domain.RoutingDecision{
			RequestID:        reqCtx.RequestID,
			Model:            reqCtx.Model,
			Mode:             s.mode,
			SelectedEndpoint: "",
			Reason:           "no_ready_workers",
			CandidateCount:   0,
			ResponseHeaders: map[string]string{
				"x-oscar-epp-mode":       string(s.mode),
				"x-oscar-epp-verified":   "false",
				"x-oscar-epp-request-id": reqCtx.RequestID,
				"x-oscar-epp-candidates": "0",
			},
			DecidedAt: now,
		}
	}

	// Exclude endpoints with missing, invalid, or stale metrics so fresh telemetry
	// drives selection whenever at least one worker has up-to-date metrics.
	scored := make([]scoredEndpoint, 0, len(ready))
	for _, ep := range ready {
		m, ok := lookupEndpointMetrics(metrics, ep)
		if !ok || !isMetricValidAndFresh(m, now, s.maxMetricsAge) {
			continue
		}
		score := scoreEndpoint(s.mode, m, s.weights)
		if math.IsNaN(score) || math.IsInf(score, 0) {
			continue
		}
		scored = append(scored, scoredEndpoint{
			endpoint: ep,
			metrics:  m,
			score:    score,
		})
	}

	var selected domain.WorkerEndpoint
	var reason string
	telemetryState := "fresh"

	var chosen scoredEndpoint
	var hasChosen bool
	if len(scored) > 0 {
		bestScore := scored[0].score
		for _, item := range scored[1:] {
			if item.score < bestScore {
				bestScore = item.score
			}
		}
		// Treat floating-point scores within 1e-9 as ties and round-robin across them.
		const scoreEpsilon = 1e-9
		tied := make([]scoredEndpoint, 0, len(scored))
		for _, item := range scored {
			if math.Abs(item.score-bestScore) <= scoreEpsilon {
				tied = append(tied, item)
			}
		}
		if len(tied) > 0 {
			idx := int((atomic.AddUint64(&s.rrCounter, 1) - 1) % uint64(len(tied)))
			chosen = tied[idx]
			hasChosen = true
		}
	}

	if hasChosen {
		selected = chosen.endpoint
		clusterLabel := ""
		if selected.ClusterID != "" {
			clusterLabel = " in cluster " + selected.ClusterID
		}
		reason = fmt.Sprintf(
			"Selected %s%s (%s) via %s: score=%.3f (kv=%.3f, waiting=%d, running=%d) across %d/%d telemetry-ready candidates",
			selected.Name,
			clusterLabel,
			selected.SocketAddress(),
			s.mode,
			chosen.score,
			chosen.metrics.KVCacheUsagePerc,
			chosen.metrics.WaitingRequests,
			chosen.metrics.RunningRequests,
			len(scored),
			len(ready),
		)
	} else {
		telemetryState = "fallback_rr"
		idx := int((atomic.AddUint64(&s.rrCounter, 1) - 1) % uint64(len(ready)))
		selected = ready[idx]
		clusterLabel := ""
		if selected.ClusterID != "" {
			clusterLabel = " in cluster " + selected.ClusterID
		}
		reason = fmt.Sprintf(
			"Telemetry unavailable or stale for %d ready candidate(s); fallback round-robin selected %s%s (%s)",
			len(ready),
			selected.Name,
			clusterLabel,
			selected.SocketAddress(),
		)
	}

	headers := map[string]string{
		"x-oscar-epp-mode":              string(s.mode),
		"x-oscar-epp-verified":          "true",
		"x-oscar-epp-request-id":        reqCtx.RequestID,
		"x-oscar-epp-candidates":        strconv.Itoa(len(ready)),
		"x-oscar-epp-selected-worker":   selected.Name,
		"x-oscar-epp-selected-endpoint": selected.SocketAddress(),
		"x-oscar-epp-observed-target":   selected.SocketAddress(),
		"x-oscar-epp-telemetry":         telemetryState,
	}
	if selected.ClusterID != "" {
		headers["x-oscar-epp-selected-cluster"] = selected.ClusterID
	}

	return domain.RoutingDecision{
		RequestID:        reqCtx.RequestID,
		Model:            reqCtx.Model,
		Mode:             s.mode,
		SelectedCluster:  selected.ClusterID,
		SelectedEndpoint: selected.SocketAddress(),
		Reason:           reason,
		CandidateCount:   len(ready),
		ResponseHeaders:  headers,
		DecidedAt:        now,
	}
}

// isMetricValidAndFresh reports whether m is reachable, within maxAge, and contains valid non-negative values.
func isMetricValidAndFresh(m domain.EndpointMetrics, now time.Time, maxAge time.Duration) bool {
	if !m.Reachable || m.ScrapedAt.IsZero() {
		return false
	}
	age := now.Sub(m.ScrapedAt)
	// Allow up to 5 seconds of negative age to tolerate minor clock skew across nodes/scrapers.
	if age < -5*time.Second || age > maxAge {
		return false
	}
	if math.IsNaN(m.KVCacheUsagePerc) || math.IsInf(m.KVCacheUsagePerc, 0) || m.KVCacheUsagePerc < 0 {
		return false
	}
	if m.WaitingRequests < 0 || m.RunningRequests < 0 {
		return false
	}
	return true
}

// scoreEndpoint computes a lower-is-better saturation score according to mode and weights.
func scoreEndpoint(mode domain.RoutingMode, m domain.EndpointMetrics, w CompositeWeights) float64 {
	switch mode {
	case domain.RoutingModeLeastKVCache:
		return m.KVCacheUsagePerc
	case domain.RoutingModeLeastQueueDepth:
		return float64(m.WaitingRequests)
	default:
		return m.KVCacheUsagePerc*w.KV + float64(m.WaitingRequests)*w.Waiting + float64(m.RunningRequests)*w.Running
	}
}

// PickerVerificationState exposes diagnostic telemetry for the picker pipeline.
type PickerVerificationState struct {
	TotalRequestsProcessed  int                     `json:"total_requests_processed"`
	RecentDecisionsBuffered int                     `json:"recent_decisions_buffered"`
	LastDecision            *domain.RoutingDecision `json:"last_decision,omitempty"`
}

// EndpointPickerService orchestrates endpoint discovery, metrics scraping, and replica selection.
type EndpointPickerService struct {
	discovery   domain.EndpointDiscoveryPort
	metrics     domain.MetricsCollectorPort
	selector    domain.EndpointSelectorPort
	maxHistory  int
	waitTimeout time.Duration

	mu               sync.RWMutex
	coldStartTrigger func(context.Context, string) error
	activityRecorder func(string)
	totalProcessed   int
	history          []domain.RoutingDecision
}

// SetColdStartTrigger registers a coalesced cold-start callback invoked when 0 ready workers exist.
func (s *EndpointPickerService) SetColdStartTrigger(fn func(context.Context, string) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.coldStartTrigger = fn
}

// SetActivityRecorder registers a callback invoked whenever a request is routed to a model.
func (s *EndpointPickerService) SetActivityRecorder(fn func(string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activityRecorder = fn
}

// recordActivity invokes the registered activity callback for modelName outside s.mu.
func (s *EndpointPickerService) recordActivity(modelName string) {
	s.mu.RLock()
	fn := s.activityRecorder
	s.mu.RUnlock()
	if fn != nil {
		fn(modelName)
	}
}

// triggerColdStart invokes the registered cold-start callback for modelName outside s.mu.
func (s *EndpointPickerService) triggerColdStart(ctx context.Context, modelName string) {
	s.mu.RLock()
	fn := s.coldStartTrigger
	s.mu.RUnlock()
	if fn == nil {
		return
	}
	log.Printf("[EPP-ColdStart] Triggering cold start for model %q (0 ready workers)", modelName)
	if err := fn(ctx, modelName); err != nil {
		log.Printf("[EPP-ColdStart] Cold start failed for model %q: %v", modelName, err)
	}
}

// NewEndpointPickerServiceWithWaitTimeout configures bounded waiting for ready workers.
func NewEndpointPickerServiceWithWaitTimeout(discovery domain.EndpointDiscoveryPort, metrics domain.MetricsCollectorPort, selector domain.EndpointSelectorPort, timeout time.Duration) *EndpointPickerService {
	s := NewEndpointPickerService(discovery, metrics, selector)
	s.waitTimeout = timeout
	return s
}

// NewEndpointPickerService wires the EndpointPickerService use case with its ports.
func NewEndpointPickerService(
	discovery domain.EndpointDiscoveryPort,
	metrics domain.MetricsCollectorPort,
	selector domain.EndpointSelectorPort,
) *EndpointPickerService {
	return &EndpointPickerService{
		discovery:  discovery,
		metrics:    metrics,
		selector:   selector,
		maxHistory: 50,
		history:    make([]domain.RoutingDecision, 0, 50),
	}
}

// ProcessRequest executes the full discovery -> metrics -> selection pipeline.
func (s *EndpointPickerService) ProcessRequest(
	ctx context.Context,
	reqCtx domain.InferenceRequestContext,
) domain.RoutingDecision {
	if strings.TrimSpace(reqCtx.Model) == "" {
		return domain.RoutingDecision{
			RequestID: reqCtx.RequestID,
			Model:     reqCtx.Model,
			Reason:    "invalid_model: model name must not be empty",
			ResponseHeaders: map[string]string{
				"x-oscar-epp-verified":   "false",
				"x-oscar-epp-request-id": reqCtx.RequestID,
			},
			DecidedAt: time.Now().UTC(),
		}
	}
	var endpoints []domain.WorkerEndpoint
	if s.waitTimeout > 0 {
		var err error
		// Guard with triggeredColdStart so each waiting request fires at most one cold-start
		// trigger even across multiple polling iterations before workers become ready.
		var triggeredColdStart bool
		endpoints, err = WaitForReadyEndpoints(ctx, s.waitTimeout, 250*time.Millisecond, func(ctx context.Context) ([]domain.WorkerEndpoint, error) {
			discovered, listErr := s.discovery.ListEndpoints(ctx, reqCtx.Model)
			if listErr == nil && len(filterReadyEndpoints(discovered)) == 0 && !triggeredColdStart {
				triggeredColdStart = true
				s.triggerColdStart(ctx, reqCtx.Model)
			}
			return discovered, listErr
		})
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return domain.RoutingDecision{RequestID: reqCtx.RequestID, Model: reqCtx.Model, Reason: err.Error(), DecidedAt: time.Now().UTC()}
			}
			if errors.Is(err, ErrDiscoveryFailed) {
				return domain.RoutingDecision{
					RequestID: reqCtx.RequestID,
					Model:     reqCtx.Model,
					Reason:    fmt.Sprintf("discovery_error: %v", err),
					ResponseHeaders: map[string]string{
						"x-oscar-epp-verified":   "false",
						"x-oscar-epp-request-id": reqCtx.RequestID,
					},
					DecidedAt: time.Now().UTC(),
				}
			}
			return domain.RoutingDecision{
				RequestID: reqCtx.RequestID,
				Model:     reqCtx.Model,
				Reason:    "no_ready_workers",
				ResponseHeaders: map[string]string{
					"x-oscar-epp-verified":   "false",
					"x-oscar-epp-request-id": reqCtx.RequestID,
				},
				DecidedAt: time.Now().UTC(),
			}
		}
	} else {
		discovered, err := s.discovery.ListEndpoints(ctx, reqCtx.Model)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return domain.RoutingDecision{RequestID: reqCtx.RequestID, Model: reqCtx.Model, Reason: err.Error(), DecidedAt: time.Now().UTC()}
			}
			return domain.RoutingDecision{
				RequestID: reqCtx.RequestID,
				Model:     reqCtx.Model,
				Reason:    fmt.Sprintf("discovery_error: %v", err),
				ResponseHeaders: map[string]string{
					"x-oscar-epp-verified":   "false",
					"x-oscar-epp-request-id": reqCtx.RequestID,
				},
				DecidedAt: time.Now().UTC(),
			}
		}
		endpoints = filterReadyEndpoints(discovered)
		if len(endpoints) == 0 {
			s.triggerColdStart(ctx, reqCtx.Model)
			return domain.RoutingDecision{
				RequestID: reqCtx.RequestID,
				Model:     reqCtx.Model,
				Reason:    "no_ready_workers",
				ResponseHeaders: map[string]string{
					"x-oscar-epp-verified":   "false",
					"x-oscar-epp-request-id": reqCtx.RequestID,
				},
				DecidedAt: time.Now().UTC(),
			}
		}
	}
	metricsMap := s.metrics.CollectAll(ctx, endpoints)
	decision := s.selector.SelectEndpoint(reqCtx, endpoints, metricsMap)
	s.recordActivity(reqCtx.Model)

	s.mu.Lock()
	s.totalProcessed++
	if len(s.history) >= s.maxHistory {
		s.history = s.history[1:]
	}
	s.history = append(s.history, decision)
	s.mu.Unlock()

	return decision
}

// GetVerificationState returns diagnostic evidence that the picker pipeline is wired.
func (s *EndpointPickerService) GetVerificationState() PickerVerificationState {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var last *domain.RoutingDecision
	if len(s.history) > 0 {
		copyLast := s.history[len(s.history)-1]
		if copyLast.ResponseHeaders != nil {
			headersCopy := make(map[string]string, len(copyLast.ResponseHeaders))
			for k, v := range copyLast.ResponseHeaders {
				headersCopy[k] = v
			}
			copyLast.ResponseHeaders = headersCopy
		}
		last = &copyLast
	}

	return PickerVerificationState{
		TotalRequestsProcessed:  s.totalProcessed,
		RecentDecisionsBuffered: len(s.history),
		LastDecision:            last,
	}
}
