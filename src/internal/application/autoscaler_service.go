// Package application contains the OSCAR Elastic Autoscaler Orchestrator and
// scaling policies (both no-op baseline and active threshold-based policy).
package application

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

// NoOpAutoscalerPolicy aggregates vLLM saturation telemetry and returns a NO_OP decision.
type NoOpAutoscalerPolicy struct{}

// NewNoOpAutoscalerPolicy returns a new NoOpAutoscalerPolicy instance.
func NewNoOpAutoscalerPolicy() *NoOpAutoscalerPolicy {
	return &NoOpAutoscalerPolicy{}
}

// Evaluate inspects pool metrics and emits a verifiable NO_OP scaling decision.
func (p *NoOpAutoscalerPolicy) Evaluate(
	serviceName string,
	endpoints []domain.WorkerEndpoint,
	metrics map[string]domain.EndpointMetrics,
	_ domain.ScaleBounds,
) domain.ScalingDecision {
	var sumKV float64
	var reachableCount int
	var totalWaiting int

	for _, m := range metrics {
		if m.Reachable {
			sumKV += m.KVCacheUsagePerc
			totalWaiting += m.WaitingRequests
			reachableCount++
		}
	}

	avgKV := 0.0
	if reachableCount > 0 {
		avgKV = sumKV / float64(reachableCount)
	}

	currentReplicas := len(endpoints)
	return domain.ScalingDecision{
		ServiceName:          serviceName,
		Action:               domain.ScalingActionNoOp,
		CurrentReplicas:      currentReplicas,
		DesiredReplicas:      currentReplicas,
		AvgKVCachePerc:       avgKV,
		TotalWaitingRequests: totalWaiting,
		Reason: fmt.Sprintf(
			"No-op autoscaler baseline: observed avg_kv_cache=%.2f%%, waiting_queue=%d across %d endpoint(s). Active scaling disabled.",
			avgKV*100.0,
			totalWaiting,
			currentReplicas,
		),
		EvaluatedAt: time.Now().UTC(),
	}
}

// ActiveAutoscalerConfig configures threshold, hysteresis, and cooldowns.
// Replica min/max bounds are read live from OSCAR on every evaluation.
type ActiveAutoscalerConfig struct {
	KVCacheUpscaleThreshold     float64
	KVCacheDownscaleThreshold   float64
	WaitingQueueUpscaleThresh   int
	WaitingQueueDownscaleThresh int
	ScaleUpCooldown             time.Duration
	ScaleDownCooldown           time.Duration
	MetricsMaxAge               time.Duration
}

// ActiveAutoscalerPolicy evaluates real-time saturation telemetry with hysteresis and cooldowns.
type ActiveAutoscalerPolicy struct {
	cfg ActiveAutoscalerConfig
	now func() time.Time

	mu              sync.Mutex
	lastScaleUpAt   time.Time
	lastScaleDownAt time.Time
}

// NewActiveAutoscalerPolicy creates an ActiveAutoscalerPolicy with safe defaults for zeroed fields.
func NewActiveAutoscalerPolicy(cfg ActiveAutoscalerConfig) *ActiveAutoscalerPolicy {
	if cfg.MetricsMaxAge <= 0 {
		cfg.MetricsMaxAge = defaultMaxMetricsAge
	}
	return &ActiveAutoscalerPolicy{
		cfg: cfg,
		now: func() time.Time { return time.Now().UTC() },
	}
}

// RecordApplied records a successfully applied scaling mutation for cooldown tracking.
func (p *ActiveAutoscalerPolicy) RecordApplied(action domain.ScalingAction, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if at.IsZero() {
		at = p.now().UTC()
	}
	switch action {
	case domain.ScalingActionScaleUp:
		p.lastScaleUpAt = at.UTC()
	case domain.ScalingActionScaleDown:
		p.lastScaleDownAt = at.UTC()
	}
}

// Evaluate computes a scale_up, scale_down, or no_op decision bounded by OSCAR's live [MinReplicas, MaxReplicas].
func (p *ActiveAutoscalerPolicy) Evaluate(
	serviceName string,
	endpoints []domain.WorkerEndpoint,
	metrics map[string]domain.EndpointMetrics,
	bounds domain.ScaleBounds,
) domain.ScalingDecision {
	minReplicas := bounds.MinReplicas
	if minReplicas < 0 {
		minReplicas = 0
	}
	maxReplicas := bounds.MaxReplicas
	if maxReplicas < minReplicas {
		maxReplicas = minReplicas
	}

	now := p.now().UTC()
	ready := filterReadyEndpoints(endpoints)
	current := len(ready)

	var sumKV float64
	var totalWaiting int
	var totalRunning int
	var freshCount int
	for _, ep := range ready {
		m, ok := lookupEndpointMetrics(metrics, ep)
		if !ok || !isMetricValidAndFresh(m, now, p.cfg.MetricsMaxAge) {
			continue
		}
		sumKV += m.KVCacheUsagePerc
		totalWaiting += m.WaitingRequests
		totalRunning += m.RunningRequests
		freshCount++
	}
	avgKV := 0.0
	if freshCount > 0 {
		avgKV = sumKV / float64(freshCount)
	}

	p.mu.Lock()
	lastUp := p.lastScaleUpAt
	lastDown := p.lastScaleDownAt
	p.mu.Unlock()

	base := domain.ScalingDecision{
		ServiceName:          serviceName,
		Action:               domain.ScalingActionNoOp,
		CurrentReplicas:      current,
		DesiredReplicas:      current,
		AvgKVCachePerc:       avgKV,
		TotalWaitingRequests: totalWaiting,
		EvaluatedAt:          now,
	}

	// 1. Floor guard: scale up to MinReplicas when below OSCAR's configured minimum.
	if current < minReplicas && minReplicas > 0 {
		target := minReplicas
		if target > maxReplicas {
			target = maxReplicas
		}
		if !lastUp.IsZero() && p.cfg.ScaleUpCooldown > 0 && now.Sub(lastUp) < p.cfg.ScaleUpCooldown {
			base.Reason = fmt.Sprintf("scale_up to min_replicas=%d suppressed by cooldown (%s remaining)", target, (p.cfg.ScaleUpCooldown - now.Sub(lastUp)).Round(time.Second))
			return base
		}
		base.Action = domain.ScalingActionScaleUp
		base.DesiredReplicas = target
		base.Reason = fmt.Sprintf("below min_replicas (%d < %d): scaling up to %d", current, minReplicas, target)
		return base
	}

	// 2. Ceiling guard: scale down to MaxReplicas when OSCAR's max_scale was lowered below current replicas.
	if current > maxReplicas {
		if !lastDown.IsZero() && p.cfg.ScaleDownCooldown > 0 && now.Sub(lastDown) < p.cfg.ScaleDownCooldown {
			base.Reason = fmt.Sprintf("scale_down to max_replicas=%d suppressed by cooldown (%s remaining)", maxReplicas, (p.cfg.ScaleDownCooldown - now.Sub(lastDown)).Round(time.Second))
			return base
		}
		base.Action = domain.ScalingActionScaleDown
		base.DesiredReplicas = maxReplicas
		base.Reason = fmt.Sprintf("above max_replicas (%d > %d): scaling down to %d", current, maxReplicas, maxReplicas)
		return base
	}

	// 3. Saturation-driven scale-up.
	if current < maxReplicas && freshCount > 0 {
		if avgKV >= p.cfg.KVCacheUpscaleThreshold || totalWaiting >= p.cfg.WaitingQueueUpscaleThresh {
			if !lastUp.IsZero() && p.cfg.ScaleUpCooldown > 0 && now.Sub(lastUp) < p.cfg.ScaleUpCooldown {
				base.Reason = fmt.Sprintf("scale_up suppressed by cooldown (%s remaining)", (p.cfg.ScaleUpCooldown - now.Sub(lastUp)).Round(time.Second))
				return base
			}
			base.Action = domain.ScalingActionScaleUp
			base.DesiredReplicas = current + 1
			base.Reason = fmt.Sprintf("saturation above upscale threshold (avg_kv=%.2f%%, waiting=%d): scaling up %d->%d", avgKV*100, totalWaiting, current, current+1)
			return base
		}
	}

	// 4. Hysteresis-guarded scale-down (blocked whenever telemetry is missing or stale).
	if current > minReplicas {
		if freshCount < current || freshCount == 0 {
			base.Reason = fmt.Sprintf("scale_down blocked: missing or stale telemetry (%d/%d fresh)", freshCount, current)
			return base
		}
		if avgKV <= p.cfg.KVCacheDownscaleThreshold && totalWaiting <= p.cfg.WaitingQueueDownscaleThresh && totalRunning == 0 {
			if !lastDown.IsZero() && p.cfg.ScaleDownCooldown > 0 && now.Sub(lastDown) < p.cfg.ScaleDownCooldown {
				base.Reason = fmt.Sprintf("scale_down suppressed by cooldown (%s remaining)", (p.cfg.ScaleDownCooldown - now.Sub(lastDown)).Round(time.Second))
				return base
			}
			if !lastUp.IsZero() && p.cfg.ScaleDownCooldown > 0 && now.Sub(lastUp) < p.cfg.ScaleDownCooldown {
				base.Reason = fmt.Sprintf("scale_down suppressed after recent scale_up (%s remaining)", (p.cfg.ScaleDownCooldown - now.Sub(lastUp)).Round(time.Second))
				return base
			}
			base.Action = domain.ScalingActionScaleDown
			base.DesiredReplicas = current - 1
			base.Reason = fmt.Sprintf("idle pool below downscale threshold (avg_kv=%.2f%%, waiting=%d, running=%d): scaling down %d->%d", avgKV*100, totalWaiting, totalRunning, current, current-1)
			return base
		}
	}

	base.Reason = fmt.Sprintf("steady state (avg_kv=%.2f%%, waiting=%d, running=%d, replicas=%d, bounds=[%d,%d])", avgKV*100, totalWaiting, totalRunning, current, minReplicas, maxReplicas)
	return base
}

type appliedDecisionRecorder interface {
	RecordApplied(action domain.ScalingAction, at time.Time)
}

// AutoscalerVerificationState exposes diagnostic telemetry for the OSCAR control loop.
type AutoscalerVerificationState struct {
	ServiceName            string                          `json:"service_name"`
	TotalEvaluations       int                             `json:"total_evaluations"`
	OscarCluster           domain.OscarClusterStatus       `json:"oscar_cluster"`
	OscarServiceRegistered bool                            `json:"oscar_service_registered"`
	OscarServiceSummary    *domain.OscarServiceSummary     `json:"oscar_service_summary,omitempty"`
	OscarScaleBounds       *domain.ScaleBounds             `json:"oscar_scale_bounds,omitempty"`
	LastScalingDecision    *domain.ScalingDecision         `json:"last_scaling_decision,omitempty"`
	LastError              string                          `json:"last_error,omitempty"`
	Lifecycle              *domain.WorkerLifecycleSnapshot `json:"lifecycle,omitempty"`
	PendingColdStart       bool                            `json:"pending_cold_start,omitempty"`
	ControllerRunning      bool                            `json:"controller_running,omitempty"`
	LeaderElectionEnabled  bool                            `json:"leader_election_enabled,omitempty"`
	IsLeader               bool                            `json:"is_leader"`
	LeaderIdentity         string                          `json:"leader_identity,omitempty"`
	ClusterDiscovery       []domain.ClusterDiscoveryStatus `json:"cluster_discovery,omitempty"`
}

// AutoscalerOrchestrator connects vLLM saturation telemetry with the OSCAR control plane.
type AutoscalerOrchestrator struct {
	serviceName string
	discovery   domain.EndpointDiscoveryPort
	metrics     domain.MetricsCollectorPort
	policy      domain.AutoscalerPolicyPort
	oscarClient domain.OscarClientPort
	coldStart   *ColdStartCoordinator
	maxHistory  int

	mu                    sync.RWMutex
	controllerRunning     bool
	leaderElectionEnabled bool
	isLeader              bool
	leaderIdentity        string
	lastError             string
	lastLifecycle         *domain.WorkerLifecycleSnapshot
	lastClusterStatuses   []domain.ClusterDiscoveryStatus
	totalEvaluations      int
	history               []domain.ScalingDecision
}

// NewAutoscalerOrchestrator wires the AutoscalerOrchestrator with its ports.
func NewAutoscalerOrchestrator(
	serviceName string,
	discovery domain.EndpointDiscoveryPort,
	metrics domain.MetricsCollectorPort,
	policy domain.AutoscalerPolicyPort,
	oscarClient domain.OscarClientPort,
) *AutoscalerOrchestrator {
	return &AutoscalerOrchestrator{
		serviceName: serviceName,
		discovery:   discovery,
		metrics:     metrics,
		policy:      policy,
		oscarClient: oscarClient,
		coldStart:   NewColdStartCoordinator(defaultColdStartCooldown, defaultColdStartMaxRetries),
		isLeader:    true,
		maxHistory:  50,
		history:     make([]domain.ScalingDecision, 0, 50),
	}
}

// SetLeadershipState records the current leader election status for /verify diagnostics.
func (o *AutoscalerOrchestrator) SetLeadershipState(enabled, isLeader bool, identity string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.leaderElectionEnabled = enabled
	o.isLeader = isLeader
	o.leaderIdentity = identity
}

// SetControllerRunning marks whether the autonomous background reconciliation loop is active.
func (o *AutoscalerOrchestrator) SetControllerRunning(running bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.controllerRunning = running
}

// SetColdStartCoordinator allows tests to inject a coordinator with custom clock/cooldown.
func (o *AutoscalerOrchestrator) SetColdStartCoordinator(c *ColdStartCoordinator) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if c != nil {
		o.coldStart = c
	}
}

// ReconcileOnce runs a single autoscaling evaluation and OSCAR synchronization cycle,
// surfacing discovery, lifecycle, and apply failures explicitly.
func (o *AutoscalerOrchestrator) ReconcileOnce(ctx context.Context) domain.ScalingDecision {
	now := time.Now().UTC()

	var lifecycle domain.WorkerLifecycleSnapshot
	var hasLifecycle bool
	if obs, ok := o.discovery.(domain.WorkerLifecycleObserverPort); ok {
		snap, err := obs.ObserveLifecycle(ctx, o.serviceName)
		if err == nil {
			lifecycle = snap
			hasLifecycle = true
			o.mu.Lock()
			copySnap := snap
			o.lastLifecycle = &copySnap
			o.mu.Unlock()
			if snap.ReadyCount > 0 {
				o.coldStart.MarkReady()
			}
		}
	}

	var endpoints []domain.WorkerEndpoint
	if fed, ok := o.discovery.(domain.FederatedDiscoveryPort); ok {
		fedRes, err := fed.DiscoverFederated(ctx, o.serviceName)
		o.mu.Lock()
		if len(fedRes.Clusters) > 0 {
			copied := make([]domain.ClusterDiscoveryStatus, len(fedRes.Clusters))
			copy(copied, fedRes.Clusters)
			o.lastClusterStatuses = copied
		}
		o.mu.Unlock()
		if err != nil || fedRes.AllFailed() {
			errMsg := ""
			if err != nil {
				errMsg = err.Error()
			} else {
				errMsg = fedRes.FailedClusterSummary()
			}
			decision := domain.ScalingDecision{
				ServiceName: o.serviceName,
				Action:      domain.ScalingActionNoOp,
				Reason:      fmt.Sprintf("discovery_error: %s", errMsg),
				Error:       errMsg,
				EvaluatedAt: now,
			}
			o.recordDecision(decision, errMsg)
			return decision
		}
		if fedRes.HasPartialFailure() {
			summary := fedRes.FailedClusterSummary()
			readyCount := len(filterReadyEndpoints(fedRes.Endpoints))
			decision := domain.ScalingDecision{
				ServiceName:     o.serviceName,
				Action:          domain.ScalingActionNoOp,
				CurrentReplicas: readyCount,
				DesiredReplicas: readyCount,
				Reason:          fmt.Sprintf("partial_discovery_error: %s (scaling paused)", summary),
				Error:           summary,
				EvaluatedAt:     now,
			}
			o.recordDecision(decision, summary)
			return decision
		}
		endpoints = fedRes.Endpoints
	} else {
		var err error
		endpoints, err = o.discovery.ListEndpoints(ctx, o.serviceName)
		if err != nil {
			decision := domain.ScalingDecision{
				ServiceName: o.serviceName,
				Action:      domain.ScalingActionNoOp,
				Reason:      fmt.Sprintf("discovery_error: %v", err),
				Error:       err.Error(),
				EvaluatedAt: now,
			}
			o.recordDecision(decision, err.Error())
			return decision
		}
	}
	if len(filterReadyEndpoints(endpoints)) > 0 {
		o.coldStart.MarkReady()
	}

	metricsMap := o.metrics.CollectAll(ctx, endpoints)

	var bounds domain.ScaleBounds
	svc, svcErr := o.oscarClient.GetService(ctx, o.serviceName)
	if _, isNoOp := o.policy.(*NoOpAutoscalerPolicy); !isNoOp {
		readyCount := len(filterReadyEndpoints(endpoints))
		if svcErr != nil {
			decision := domain.ScalingDecision{
				ServiceName:     o.serviceName,
				Action:          domain.ScalingActionNoOp,
				CurrentReplicas: readyCount,
				DesiredReplicas: readyCount,
				Reason:          fmt.Sprintf("oscar_bounds_error: %v (scaling paused)", svcErr),
				Error:           svcErr.Error(),
				EvaluatedAt:     now,
			}
			o.recordDecision(decision, svcErr.Error())
			return decision
		}
		if svc == nil {
			errMsg := fmt.Sprintf("service %q not found in OSCAR", o.serviceName)
			decision := domain.ScalingDecision{
				ServiceName:     o.serviceName,
				Action:          domain.ScalingActionNoOp,
				CurrentReplicas: readyCount,
				DesiredReplicas: readyCount,
				Reason:          fmt.Sprintf("oscar_service_not_found: service %q not registered in OSCAR (scaling paused)", o.serviceName),
				Error:           errMsg,
				EvaluatedAt:     now,
			}
			o.recordDecision(decision, errMsg)
			return decision
		}
		if !svc.ScaleBoundsConfigured {
			errMsg := fmt.Sprintf("service %q has no scale bounds configured in OSCAR", o.serviceName)
			decision := domain.ScalingDecision{
				ServiceName:     o.serviceName,
				Action:          domain.ScalingActionNoOp,
				CurrentReplicas: readyCount,
				DesiredReplicas: readyCount,
				Reason:          fmt.Sprintf("oscar_scale_bounds_missing: service %q has no min_scale/max_scale configured in OSCAR (scaling paused)", o.serviceName),
				Error:           errMsg,
				EvaluatedAt:     now,
			}
			o.recordDecision(decision, errMsg)
			return decision
		}
		bounds = svc.ScaleBounds()
	} else if svc != nil && svcErr == nil {
		bounds = svc.ScaleBounds()
	}

	decision := o.policy.Evaluate(o.serviceName, endpoints, metricsMap, bounds)
	if decision.EvaluatedAt.IsZero() {
		decision.EvaluatedAt = now
	}

	// Suppress duplicate scale-up while capacity is already provisioning or model_loading.
	if decision.Action == domain.ScalingActionScaleUp && hasLifecycle && lifecycle.HasPendingCapacity() {
		decision.Action = domain.ScalingActionNoOp
		decision.DesiredReplicas = decision.CurrentReplicas
		decision.Reason = fmt.Sprintf("scale_up suppressed: capacity already %s (provisioning=%d, model_loading=%d)", lifecycle.State, lifecycle.ProvisioningCount, lifecycle.ModelLoadingCount)
		o.recordDecision(decision, "")
		return decision
	}

	if decision.Action != domain.ScalingActionNoOp {
		if applyErr := o.oscarClient.ApplyScalingDecision(ctx, decision); applyErr != nil {
			decision.Applied = false
			decision.Error = applyErr.Error()
			decision.Reason = fmt.Sprintf("apply_error: %v (%s)", applyErr, decision.Reason)
			o.recordDecision(decision, applyErr.Error())
			return decision
		}
		decision.Applied = true
		if rec, ok := o.policy.(appliedDecisionRecorder); ok {
			rec.RecordApplied(decision.Action, decision.EvaluatedAt)
		}
	}

	o.recordDecision(decision, "")
	return decision
}

func (o *AutoscalerOrchestrator) recordDecision(decision domain.ScalingDecision, errMsg string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.totalEvaluations++
	o.lastError = errMsg
	if len(o.history) >= o.maxHistory {
		o.history = o.history[1:]
	}
	o.history = append(o.history, decision)
}

// RequestColdStart coalesces concurrent cold-start demand at 0 ready workers into a single
// OSCAR scale_up mutation.
func (o *AutoscalerOrchestrator) RequestColdStart(ctx context.Context, modelName string) error {
	targetService := modelName
	if targetService == "" {
		targetService = o.serviceName
	}

	o.mu.RLock()
	coord := o.coldStart
	o.mu.RUnlock()

	svc, svcErr := o.oscarClient.GetService(ctx, targetService)
	if svcErr != nil {
		return fmt.Errorf("failed to fetch OSCAR scale bounds for cold-start of %q: %w", targetService, svcErr)
	}
	if svc == nil {
		return fmt.Errorf("cannot cold-start %q: service not registered in OSCAR", targetService)
	}
	if !svc.ScaleBoundsConfigured {
		return fmt.Errorf("cannot cold-start %q: service has no min_scale/max_scale configured in OSCAR", targetService)
	}
	if svc.MaxReplicas < 1 {
		return fmt.Errorf("cannot cold-start %q: OSCAR max_scale is %d", targetService, svc.MaxReplicas)
	}
	desired := svc.MinReplicas
	if desired < 1 {
		desired = 1
	}
	if desired > svc.MaxReplicas {
		desired = svc.MaxReplicas
	}

	var lifecycle domain.WorkerLifecycleSnapshot
	if obs, ok := o.discovery.(domain.WorkerLifecycleObserverPort); ok {
		if snap, err := obs.ObserveLifecycle(ctx, targetService); err == nil {
			lifecycle = snap
			o.mu.Lock()
			copySnap := snap
			o.lastLifecycle = &copySnap
			o.mu.Unlock()
		}
	}

	triggered, err := coord.Trigger(ctx, targetService, desired, lifecycle, func(callCtx context.Context, dec domain.ScalingDecision) error {
		applyErr := o.oscarClient.ApplyScalingDecision(callCtx, dec)
		if applyErr != nil {
			dec.Error = applyErr.Error()
			dec.Reason = fmt.Sprintf("cold_start apply_error: %v", applyErr)
			o.recordDecision(dec, applyErr.Error())
			return applyErr
		}
		dec.Applied = true
		if rec, ok := o.policy.(appliedDecisionRecorder); ok {
			rec.RecordApplied(dec.Action, dec.EvaluatedAt)
		}
		o.recordDecision(dec, "")
		return nil
	})
	if err != nil && triggered {
		return err
	}
	return err
}

// GetVerificationState returns read-only diagnostic evidence for the autoscaler loop and OSCAR connection.
func (o *AutoscalerOrchestrator) GetVerificationState(ctx context.Context) AutoscalerVerificationState {
	clusterInfo := o.oscarClient.GetClusterInfo(ctx)
	svcSummary, svcErr := o.oscarClient.GetService(ctx, o.serviceName)

	o.mu.RLock()
	defer o.mu.RUnlock()

	var last *domain.ScalingDecision
	if len(o.history) > 0 {
		copyLast := o.history[len(o.history)-1]
		last = &copyLast
	}
	var lc *domain.WorkerLifecycleSnapshot
	if o.lastLifecycle != nil {
		copyLC := *o.lastLifecycle
		lc = &copyLC
	}
	lastErr := o.lastError
	if lastErr == "" && svcErr != nil {
		lastErr = svcErr.Error()
	}

	var clusters []domain.ClusterDiscoveryStatus
	if len(o.lastClusterStatuses) > 0 {
		clusters = make([]domain.ClusterDiscoveryStatus, len(o.lastClusterStatuses))
		copy(clusters, o.lastClusterStatuses)
	}

	var scaleBounds *domain.ScaleBounds
	if svcSummary != nil && svcSummary.ScaleBoundsConfigured {
		b := svcSummary.ScaleBounds()
		scaleBounds = &b
	}

	return AutoscalerVerificationState{
		ServiceName:            o.serviceName,
		TotalEvaluations:       o.totalEvaluations,
		OscarCluster:           clusterInfo,
		OscarServiceRegistered: svcSummary != nil,
		OscarServiceSummary:    svcSummary,
		OscarScaleBounds:       scaleBounds,
		LastScalingDecision:    last,
		LastError:              lastErr,
		Lifecycle:              lc,
		PendingColdStart:       o.coldStart.IsPending(),
		ControllerRunning:      o.controllerRunning,
		LeaderElectionEnabled:  o.leaderElectionEnabled,
		IsLeader:               o.isLeader,
		LeaderIdentity:         o.leaderIdentity,
		ClusterDiscovery:       clusters,
	}
}
