// Package application contains the OSCAR Elastic Autoscaler Orchestrator and
// scaling policies (both no-op baseline and active threshold-based policy).
package application

import (
	"context"
	"fmt"
	"log"
	"math"
	"strings"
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
	ready := filterReadyEndpoints(endpoints)
	var sumKV float64
	var reachableCount int
	var totalWaiting int

	for _, ep := range ready {
		m, ok := lookupEndpointMetrics(metrics, ep)
		if !ok || !m.Reachable {
			continue
		}
		if math.IsNaN(m.KVCacheUsagePerc) || math.IsInf(m.KVCacheUsagePerc, 0) || m.KVCacheUsagePerc < 0 {
			continue
		}
		if m.WaitingRequests < 0 {
			continue
		}
		sumKV += m.KVCacheUsagePerc
		totalWaiting += m.WaitingRequests
		reachableCount++
	}

	avgKV := 0.0
	if reachableCount > 0 {
		avgKV = sumKV / float64(reachableCount)
	}

	currentReplicas := len(ready)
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

// serviceCooldownState tracks per-service timestamps used to enforce scale-up cooldown
// and scale-down cooldown/idle-grace periods.
type serviceCooldownState struct {
	lastScaleUpAt   time.Time
	lastScaleDownAt time.Time
	lastActiveAt    time.Time
}

// ActiveAutoscalerPolicy evaluates real-time saturation telemetry with hysteresis and cooldowns.
type ActiveAutoscalerPolicy struct {
	cfg ActiveAutoscalerConfig
	now func() time.Time

	mu                   sync.Mutex
	cooldowns            map[string]serviceCooldownState
	lastEvaluatedService string
}

// NewActiveAutoscalerPolicy creates an ActiveAutoscalerPolicy with safe defaults for zeroed fields.
func NewActiveAutoscalerPolicy(cfg ActiveAutoscalerConfig) *ActiveAutoscalerPolicy {
	if cfg.MetricsMaxAge <= 0 {
		cfg.MetricsMaxAge = defaultMaxMetricsAge
	}
	return &ActiveAutoscalerPolicy{
		cfg:       cfg,
		now:       func() time.Time { return time.Now().UTC() },
		cooldowns: make(map[string]serviceCooldownState),
	}
}

// RecordApplied records a successfully applied scaling mutation for the most recently evaluated service.
func (p *ActiveAutoscalerPolicy) RecordApplied(action domain.ScalingAction, at time.Time) {
	p.mu.Lock()
	serviceName := p.lastEvaluatedService
	p.mu.Unlock()
	p.RecordServiceApplied(serviceName, action, at)
}

// SetClock overrides the time source used by Evaluate and RecordService* helpers.
func (p *ActiveAutoscalerPolicy) SetClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	p.mu.Lock()
	p.now = fn
	p.mu.Unlock()
}

// currentTime returns the current UTC timestamp from the policy clock.
func (p *ActiveAutoscalerPolicy) currentTime() time.Time {
	p.mu.Lock()
	nowFn := p.now
	p.mu.Unlock()
	if nowFn == nil {
		return time.Now().UTC()
	}
	return nowFn().UTC()
}

// RecordServiceApplied records a successfully applied scaling mutation for serviceName's cooldown tracking.
func (p *ActiveAutoscalerPolicy) RecordServiceApplied(serviceName string, action domain.ScalingAction, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if at.IsZero() {
		if p.now != nil {
			at = p.now().UTC()
		} else {
			at = time.Now().UTC()
		}
	}
	if p.cooldowns == nil {
		p.cooldowns = make(map[string]serviceCooldownState)
	}
	st := p.cooldowns[serviceName]
	switch action {
	case domain.ScalingActionScaleUp:
		st.lastScaleUpAt = at.UTC()
	case domain.ScalingActionScaleDown:
		st.lastScaleDownAt = at.UTC()
	}
	p.cooldowns[serviceName] = st
}

// RecordServiceActivity updates the last readiness or request activity timestamp for
// serviceName so scale_down waits a full ScaleDownCooldown idle grace period.
func (p *ActiveAutoscalerPolicy) RecordServiceActivity(serviceName string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if at.IsZero() {
		if p.now != nil {
			at = p.now().UTC()
		} else {
			at = time.Now().UTC()
		}
	}
	if p.cooldowns == nil {
		p.cooldowns = make(map[string]serviceCooldownState)
	}
	st := p.cooldowns[serviceName]
	if at.UTC().After(st.lastActiveAt) {
		st.lastActiveAt = at.UTC()
	}
	p.cooldowns[serviceName] = st
}

// PruneServices removes cooldown tracking entries for services no longer connected.
func (p *ActiveAutoscalerPolicy) PruneServices(active map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for name := range p.cooldowns {
		if !active[name] {
			delete(p.cooldowns, name)
		}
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

	now := p.currentTime()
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
	p.lastEvaluatedService = serviceName
	st := p.cooldowns[serviceName]
	lastUp := st.lastScaleUpAt
	lastDown := st.lastScaleDownAt
	lastActive := st.lastActiveAt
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
		kvSaturated := p.cfg.KVCacheUpscaleThreshold > 0 && avgKV >= p.cfg.KVCacheUpscaleThreshold
		queueSaturated := p.cfg.WaitingQueueUpscaleThresh > 0 && totalWaiting >= p.cfg.WaitingQueueUpscaleThresh
		if kvSaturated || queueSaturated {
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
			// Enforce ScaleDownCooldown against three distinct timers so a pool only scales down
			// after staying idle for a full cooldown window following the last scale-down,
			// scale-up, or readiness/traffic activity event.
			if !lastDown.IsZero() && p.cfg.ScaleDownCooldown > 0 && now.Sub(lastDown) < p.cfg.ScaleDownCooldown {
				base.Reason = fmt.Sprintf("scale_down suppressed by cooldown (%s remaining)", (p.cfg.ScaleDownCooldown - now.Sub(lastDown)).Round(time.Second))
				return base
			}
			if !lastUp.IsZero() && p.cfg.ScaleDownCooldown > 0 && now.Sub(lastUp) < p.cfg.ScaleDownCooldown {
				base.Reason = fmt.Sprintf("scale_down suppressed after recent scale_up (%s remaining)", (p.cfg.ScaleDownCooldown - now.Sub(lastUp)).Round(time.Second))
				return base
			}
			if !lastActive.IsZero() && p.cfg.ScaleDownCooldown > 0 && now.Sub(lastActive) < p.cfg.ScaleDownCooldown {
				base.Reason = fmt.Sprintf("scale_down suppressed by idle grace period after readiness/activity (%s remaining)", (p.cfg.ScaleDownCooldown - now.Sub(lastActive)).Round(time.Second))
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

// appliedDecisionRecorder is an optional policy hook notified when a single-service mutation succeeds.
type appliedDecisionRecorder interface {
	RecordApplied(action domain.ScalingAction, at time.Time)
}

// perServiceDecisionRecorder is an optional policy hook notified per service when a mutation succeeds.
type perServiceDecisionRecorder interface {
	RecordServiceApplied(serviceName string, action domain.ScalingAction, at time.Time)
}

// serviceActivityRecorder is an optional policy hook notified on worker readiness or request activity.
type serviceActivityRecorder interface {
	RecordServiceActivity(serviceName string, at time.Time)
}

// servicePruner is an optional policy hook that drops state for disconnected services.
type servicePruner interface {
	PruneServices(active map[string]bool)
}

// ModelAutoscalerState exposes per-model diagnostic telemetry in multi-model mode.
type ModelAutoscalerState struct {
	ServiceName            string                          `json:"service_name"`
	Evaluations            int                             `json:"evaluations"`
	OscarServiceRegistered bool                            `json:"oscar_service_registered"`
	OscarServiceSummary    *domain.OscarServiceSummary     `json:"oscar_service_summary,omitempty"`
	OscarScaleBounds       *domain.ScaleBounds             `json:"oscar_scale_bounds,omitempty"`
	LastScalingDecision    *domain.ScalingDecision         `json:"last_scaling_decision,omitempty"`
	LastError              string                          `json:"last_error,omitempty"`
	Lifecycle              *domain.WorkerLifecycleSnapshot `json:"lifecycle,omitempty"`
	PendingColdStart       bool                            `json:"pending_cold_start,omitempty"`
	ClusterDiscovery       []domain.ClusterDiscoveryStatus `json:"cluster_discovery,omitempty"`
}

// managedModelState holds isolated per-model reconciliation, lifecycle, and cold-start state.
type managedModelState struct {
	coldStart           *ColdStartCoordinator
	evaluations         int
	prevReadyCount      int
	hasReadyObservation bool
	lastDecision        *domain.ScalingDecision
	lastError           string
	lastLifecycle       *domain.WorkerLifecycleSnapshot
	clusterStatuses     []domain.ClusterDiscoveryStatus
}

// AutoscalerVerificationState exposes diagnostic telemetry for the OSCAR control loop.
type AutoscalerVerificationState struct {
	ServiceName            string                          `json:"service_name"`
	TotalEvaluations       int                             `json:"total_evaluations"`
	DynamicModelDiscovery  bool                            `json:"dynamic_model_discovery,omitempty"`
	ConnectedModels        []string                        `json:"connected_models,omitempty"`
	Models                 []ModelAutoscalerState          `json:"models,omitempty"`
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
	serviceName    string
	discovery      domain.EndpointDiscoveryPort
	modelDiscovery domain.ConnectedModelDiscoveryPort
	metrics        domain.MetricsCollectorPort
	policy         domain.AutoscalerPolicyPort
	oscarClient    domain.OscarClientPort
	workloadScaler domain.WorkloadScalerPort
	coldStart      *ColdStartCoordinator
	maxHistory     int
	now            func() time.Time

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
	models                map[string]*managedModelState
	connectedModels       []string
	hasConnectedSnapshot  bool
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
		now:         func() time.Time { return time.Now().UTC() },
		history:     make([]domain.ScalingDecision, 0, 50),
		models:      make(map[string]*managedModelState),
	}
}

// SetConnectedModelDiscovery enables dynamic multi-model discovery from Envoy Gateway routes.
func (o *AutoscalerOrchestrator) SetConnectedModelDiscovery(port domain.ConnectedModelDiscoveryPort) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.modelDiscovery = port
}

// SetWorkloadScaler configures a direct inference workload actuator (e.g. KServe
// LLMInferenceService merge patch). When set, OSCAR is read-only for [min_scale, max_scale]
// policy bounds and scaling mutations patch the workload directly without OSCAR PUT calls.
func (o *AutoscalerOrchestrator) SetWorkloadScaler(scaler domain.WorkloadScalerPort) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.workloadScaler = scaler
}

// applyScalingMutation executes decision via the configured workloadScaler when present
// (enforcing live OSCAR bounds strictly), or falls back to oscarClient.ApplyScalingDecision.
func (o *AutoscalerOrchestrator) applyScalingMutation(
	ctx context.Context,
	decision domain.ScalingDecision,
	bounds domain.ScaleBounds,
) error {
	o.mu.RLock()
	scaler := o.workloadScaler
	o.mu.RUnlock()

	if scaler == nil {
		return o.oscarClient.ApplyScalingDecision(ctx, decision)
	}
	if !bounds.Configured {
		return fmt.Errorf("oscar service %q has no min_scale/max_scale configured", decision.ServiceName)
	}
	if decision.DesiredReplicas < bounds.MinReplicas {
		return fmt.Errorf("desired_replicas %d is below OSCAR min_scale %d for service %q", decision.DesiredReplicas, bounds.MinReplicas, decision.ServiceName)
	}
	if decision.DesiredReplicas > bounds.MaxReplicas {
		return fmt.Errorf("desired_replicas %d exceeds OSCAR max_scale %d for service %q", decision.DesiredReplicas, bounds.MaxReplicas, decision.ServiceName)
	}
	return scaler.ScaleWorkload(ctx, decision.ServiceName, decision.DesiredReplicas)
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
		if st, ok := o.models[o.serviceName]; ok && st != nil {
			st.coldStart = c
		}
	}
}

// getOrCreateModelStateLocked returns the state record for serviceName, initializing an
// isolated ColdStartCoordinator if missing. Caller must hold o.mu.
func (o *AutoscalerOrchestrator) getOrCreateModelStateLocked(serviceName string) *managedModelState {
	if o.models == nil {
		o.models = make(map[string]*managedModelState)
	}
	if st, ok := o.models[serviceName]; ok && st != nil {
		return st
	}
	var coord *ColdStartCoordinator
	if serviceName == o.serviceName && o.coldStart != nil {
		coord = o.coldStart
	} else if o.coldStart != nil {
		coord = o.coldStart.cloneEmpty()
	} else {
		coord = NewColdStartCoordinator(defaultColdStartCooldown, defaultColdStartMaxRetries)
	}
	st := &managedModelState{coldStart: coord}
	o.models[serviceName] = st
	return st
}

// pruneDisconnectedModels updates the connected-models snapshot and removes state for
// models no longer attached to the Gateway, except those with an in-flight cold start.
func (o *AutoscalerOrchestrator) pruneDisconnectedModels(connected []string) {
	active := make(map[string]bool, len(connected))
	for _, m := range connected {
		active[m] = true
	}

	o.mu.Lock()
	copied := make([]string, len(connected))
	copy(copied, connected)
	o.connectedModels = copied
	o.hasConnectedSnapshot = true
	for name, st := range o.models {
		if active[name] {
			continue
		}
		// Retain models with an in-flight cold-start call so completion callbacks still
		// update the existing state entry rather than racing with a pruned map slot.
		if st != nil && st.coldStart != nil && st.coldStart.isInFlight() {
			continue
		}
		delete(o.models, name)
	}
	o.mu.Unlock()

	if pruner, ok := o.policy.(servicePruner); ok {
		pruner.PruneServices(active)
	}
}

// recordModelOutcome stores the latest evaluation result and error for serviceName.
func (o *AutoscalerOrchestrator) recordModelOutcome(serviceName string, decision domain.ScalingDecision, errMsg string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	st := o.getOrCreateModelStateLocked(serviceName)
	st.evaluations++
	copyDec := decision
	st.lastDecision = &copyDec
	st.lastError = errMsg
	if serviceName == o.serviceName || o.modelDiscovery == nil {
		o.lastError = errMsg
	}
}

// recordApplied notifies the policy of a successfully applied scaling mutation.
func (o *AutoscalerOrchestrator) recordApplied(serviceName string, action domain.ScalingAction, at time.Time) {
	if rec, ok := o.policy.(perServiceDecisionRecorder); ok {
		rec.RecordServiceApplied(serviceName, action, at)
		return
	}
	if rec, ok := o.policy.(appliedDecisionRecorder); ok {
		rec.RecordApplied(action, at)
	}
}

// recordActivity forwards readiness or traffic activity to the policy if supported.
func (o *AutoscalerOrchestrator) recordActivity(serviceName string, at time.Time) {
	if rec, ok := o.policy.(serviceActivityRecorder); ok {
		rec.RecordServiceActivity(serviceName, at)
	}
}

// SetClock overrides the time source used by reconciliation and activity timestamps.
func (o *AutoscalerOrchestrator) SetClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	o.mu.Lock()
	o.now = fn
	o.mu.Unlock()
}

// currentTime returns the current UTC timestamp from the orchestrator clock.
func (o *AutoscalerOrchestrator) currentTime() time.Time {
	o.mu.RLock()
	nowFn := o.now
	o.mu.RUnlock()
	if nowFn == nil {
		return time.Now().UTC()
	}
	return nowFn().UTC()
}

// RecordRequestActivity records that a request was routed to modelName so scale_down
// waits a full ScaleDownCooldown idle grace period after traffic subsides.
func (o *AutoscalerOrchestrator) RecordRequestActivity(modelName string) {
	target := strings.TrimSpace(modelName)
	if target == "" {
		target = strings.TrimSpace(o.serviceName)
	}
	if target == "" {
		return
	}
	o.recordActivity(target, o.currentTime())
}

// ReconcileOnce runs a single autoscaling evaluation and OSCAR synchronization cycle,
// surfacing discovery, lifecycle, and apply failures explicitly.
// When dynamic connected-model discovery is configured, all connected Gateway models
// are reconciled independently with isolated cooldowns, cold-starts, and errors.
func (o *AutoscalerOrchestrator) ReconcileOnce(ctx context.Context) domain.ScalingDecision {
	now := o.currentTime()

	o.mu.RLock()
	modelDisc := o.modelDiscovery
	o.mu.RUnlock()

	if modelDisc == nil {
		decision, errMsg := o.reconcileServiceOnce(ctx, now, o.serviceName)
		o.recordDecision(decision, errMsg)
		return decision
	}

	connected, err := modelDisc.ListConnectedModels(ctx)
	if err != nil {
		errMsg := err.Error()
		decision := domain.ScalingDecision{
			Action:      domain.ScalingActionNoOp,
			Reason:      fmt.Sprintf("connected_models_discovery_error: %s", errMsg),
			Error:       errMsg,
			EvaluatedAt: now,
		}
		o.recordDecision(decision, errMsg)
		return decision
	}

	o.pruneDisconnectedModels(connected)

	if len(connected) == 0 {
		decision := domain.ScalingDecision{
			Action:      domain.ScalingActionNoOp,
			Reason:      "no_connected_models: no models attached to Envoy Gateway",
			EvaluatedAt: now,
		}
		o.recordDecision(decision, "")
		return decision
	}

	var errParts []string
	var lastDecision domain.ScalingDecision
	var firstErrorDecision *domain.ScalingDecision

	for _, modelName := range connected {
		dec, errMsg := o.reconcileServiceOnce(ctx, now, modelName)
		lastDecision = dec
		if errMsg != "" {
			errParts = append(errParts, fmt.Sprintf("%s: %s", modelName, errMsg))
			if firstErrorDecision == nil {
				cp := dec
				firstErrorDecision = &cp
			}
		}
	}

	summaryDecision := lastDecision
	if firstErrorDecision != nil {
		summaryDecision = *firstErrorDecision
	}
	aggregatedErr := strings.Join(errParts, "; ")
	o.recordDecision(summaryDecision, aggregatedErr)
	return summaryDecision
}

// reconcileServiceOnce performs discovery, lifecycle observation, metrics collection,
// OSCAR bounds lookup, policy evaluation, and scaling mutation for a single service.
func (o *AutoscalerOrchestrator) reconcileServiceOnce(
	ctx context.Context,
	now time.Time,
	serviceName string,
) (domain.ScalingDecision, string) {
	o.mu.Lock()
	modelState := o.getOrCreateModelStateLocked(serviceName)
	coord := modelState.coldStart
	prevReady := modelState.prevReadyCount
	hasPrevReady := modelState.hasReadyObservation
	o.mu.Unlock()
	wasPendingColdStart := coord.IsPending()

	var lifecycle domain.WorkerLifecycleSnapshot
	var hasLifecycle bool
	if obs, ok := o.discovery.(domain.WorkerLifecycleObserverPort); ok {
		snap, err := obs.ObserveLifecycle(ctx, serviceName)
		if err == nil {
			lifecycle = snap
			hasLifecycle = true
			o.mu.Lock()
			copySnap := snap
			modelState.lastLifecycle = &copySnap
			if o.modelDiscovery == nil || serviceName == o.serviceName {
				copySnap2 := snap
				o.lastLifecycle = &copySnap2
			}
			o.mu.Unlock()
			if snap.ReadyCount > 0 {
				coord.MarkReady()
			}
		}
	}

	var endpoints []domain.WorkerEndpoint
	if fed, ok := o.discovery.(domain.FederatedDiscoveryPort); ok {
		fedRes, err := fed.DiscoverFederated(ctx, serviceName)
		o.mu.Lock()
		if len(fedRes.Clusters) > 0 {
			copied := make([]domain.ClusterDiscoveryStatus, len(fedRes.Clusters))
			copy(copied, fedRes.Clusters)
			modelState.clusterStatuses = copied
			if o.modelDiscovery == nil || serviceName == o.serviceName {
				copied2 := make([]domain.ClusterDiscoveryStatus, len(fedRes.Clusters))
				copy(copied2, fedRes.Clusters)
				o.lastClusterStatuses = copied2
			}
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
				ServiceName: serviceName,
				Action:      domain.ScalingActionNoOp,
				Reason:      fmt.Sprintf("discovery_error: %s", errMsg),
				Error:       errMsg,
				EvaluatedAt: now,
			}
			o.recordModelOutcome(serviceName, decision, errMsg)
			return decision, errMsg
		}
		if fedRes.HasPartialFailure() {
			// Pause scaling during partial cluster outages so missing capacity from an
			// unreachable cluster is never mistaken for low load or safe to mutate against.
			summary := fedRes.FailedClusterSummary()
			readyCount := len(filterReadyEndpoints(fedRes.Endpoints))
			decision := domain.ScalingDecision{
				ServiceName:     serviceName,
				Action:          domain.ScalingActionNoOp,
				CurrentReplicas: readyCount,
				DesiredReplicas: readyCount,
				Reason:          fmt.Sprintf("partial_discovery_error: %s (scaling paused)", summary),
				Error:           summary,
				EvaluatedAt:     now,
			}
			o.recordModelOutcome(serviceName, decision, summary)
			return decision, summary
		}
		endpoints = fedRes.Endpoints
	} else {
		var err error
		endpoints, err = o.discovery.ListEndpoints(ctx, serviceName)
		if err != nil {
			decision := domain.ScalingDecision{
				ServiceName: serviceName,
				Action:      domain.ScalingActionNoOp,
				Reason:      fmt.Sprintf("discovery_error: %v", err),
				Error:       err.Error(),
				EvaluatedAt: now,
			}
			o.recordModelOutcome(serviceName, decision, err.Error())
			return decision, err.Error()
		}
	}
	readyEndpoints := filterReadyEndpoints(endpoints)
	readyCount := len(readyEndpoints)
	if readyCount > 0 {
		coord.MarkReady()
		if wasPendingColdStart || !hasPrevReady || readyCount > prevReady {
			o.recordActivity(serviceName, now)
		}
	}
	o.mu.Lock()
	modelState.prevReadyCount = readyCount
	modelState.hasReadyObservation = true
	o.mu.Unlock()

	maxAge := defaultMaxMetricsAge
	if activePolicy, ok := o.policy.(*ActiveAutoscalerPolicy); ok && activePolicy.cfg.MetricsMaxAge > 0 {
		maxAge = activePolicy.cfg.MetricsMaxAge
	}
	metricsMap := o.metrics.CollectAll(ctx, endpoints)
	for _, ep := range readyEndpoints {
		if m, ok := lookupEndpointMetrics(metricsMap, ep); ok && isMetricValidAndFresh(m, now, maxAge) && (m.RunningRequests > 0 || m.WaitingRequests > 0) {
			o.recordActivity(serviceName, now)
			break
		}
	}

	var bounds domain.ScaleBounds
	svc, svcErr := o.oscarClient.GetService(ctx, serviceName)
	// Bypass OSCAR bounds errors for NoOpAutoscalerPolicy so observe-only deployments
	// still report telemetry and evaluate without pausing on missing or unreachable bounds.
	if _, isNoOp := o.policy.(*NoOpAutoscalerPolicy); !isNoOp {
		readyCount := len(filterReadyEndpoints(endpoints))
		if svcErr != nil {
			decision := domain.ScalingDecision{
				ServiceName:     serviceName,
				Action:          domain.ScalingActionNoOp,
				CurrentReplicas: readyCount,
				DesiredReplicas: readyCount,
				Reason:          fmt.Sprintf("oscar_bounds_error: %v (scaling paused)", svcErr),
				Error:           svcErr.Error(),
				EvaluatedAt:     now,
			}
			o.recordModelOutcome(serviceName, decision, svcErr.Error())
			return decision, svcErr.Error()
		}
		if svc == nil {
			errMsg := fmt.Sprintf("service %q not found in OSCAR", serviceName)
			decision := domain.ScalingDecision{
				ServiceName:     serviceName,
				Action:          domain.ScalingActionNoOp,
				CurrentReplicas: readyCount,
				DesiredReplicas: readyCount,
				Reason:          fmt.Sprintf("oscar_service_not_found: service %q not registered in OSCAR (scaling paused)", serviceName),
				Error:           errMsg,
				EvaluatedAt:     now,
			}
			o.recordModelOutcome(serviceName, decision, errMsg)
			return decision, errMsg
		}
		if !svc.ScaleBoundsConfigured {
			errMsg := fmt.Sprintf("service %q has no scale bounds configured in OSCAR", serviceName)
			decision := domain.ScalingDecision{
				ServiceName:     serviceName,
				Action:          domain.ScalingActionNoOp,
				CurrentReplicas: readyCount,
				DesiredReplicas: readyCount,
				Reason:          fmt.Sprintf("oscar_scale_bounds_missing: service %q has no min_scale/max_scale configured in OSCAR (scaling paused)", serviceName),
				Error:           errMsg,
				EvaluatedAt:     now,
			}
			o.recordModelOutcome(serviceName, decision, errMsg)
			return decision, errMsg
		}
		bounds = svc.ScaleBounds()
	} else if svc != nil && svcErr == nil {
		bounds = svc.ScaleBounds()
	}

	decision := o.policy.Evaluate(serviceName, endpoints, metricsMap, bounds)
	if decision.EvaluatedAt.IsZero() {
		decision.EvaluatedAt = now
	}

	// Suppress duplicate scale-up while capacity is already provisioning or model_loading.
	if decision.Action == domain.ScalingActionScaleUp && hasLifecycle && lifecycle.HasPendingCapacity() {
		decision.Action = domain.ScalingActionNoOp
		decision.DesiredReplicas = decision.CurrentReplicas
		decision.Reason = fmt.Sprintf("scale_up suppressed: capacity already %s (provisioning=%d, model_loading=%d)", lifecycle.State, lifecycle.ProvisioningCount, lifecycle.ModelLoadingCount)
		o.recordModelOutcome(serviceName, decision, "")
		return decision, ""
	}

	if decision.Action != domain.ScalingActionNoOp {
		if applyErr := o.applyScalingMutation(ctx, decision, bounds); applyErr != nil {
			decision.Applied = false
			decision.Error = applyErr.Error()
			decision.Reason = fmt.Sprintf("apply_error: %v (%s)", applyErr, decision.Reason)
			o.recordModelOutcome(serviceName, decision, applyErr.Error())
			return decision, applyErr.Error()
		}
		decision.Applied = true
		o.recordApplied(serviceName, decision.Action, decision.EvaluatedAt)
	}

	o.recordModelOutcome(serviceName, decision, "")
	return decision, ""
}

// recordDecision appends decision to the bounded history buffer and updates aggregate state.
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
// scale_up mutation bounded by live OSCAR [min_scale, max_scale], isolated per target model.
func (o *AutoscalerOrchestrator) RequestColdStart(ctx context.Context, modelName string) error {
	if _, isNoOp := o.policy.(*NoOpAutoscalerPolicy); isNoOp {
		return nil
	}
	targetService := strings.TrimSpace(modelName)
	if targetService == "" {
		targetService = strings.TrimSpace(o.serviceName)
	}
	if targetService == "" {
		return fmt.Errorf("cannot cold-start: model name must not be empty")
	}

	o.mu.Lock()
	modelState := o.getOrCreateModelStateLocked(targetService)
	coord := modelState.coldStart
	o.mu.Unlock()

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
	bounds := svc.ScaleBounds()

	var lifecycle domain.WorkerLifecycleSnapshot
	if obs, ok := o.discovery.(domain.WorkerLifecycleObserverPort); ok {
		if snap, err := obs.ObserveLifecycle(ctx, targetService); err == nil {
			lifecycle = snap
			o.mu.Lock()
			copySnap := snap
			modelState.lastLifecycle = &copySnap
			if o.modelDiscovery == nil || targetService == o.serviceName {
				copySnap2 := snap
				o.lastLifecycle = &copySnap2
			}
			o.mu.Unlock()
		}
	}

	_, err := coord.Trigger(ctx, targetService, desired, lifecycle, func(callCtx context.Context, dec domain.ScalingDecision) error {
		applyErr := o.applyScalingMutation(callCtx, dec, bounds)
		if applyErr != nil {
			dec.Error = applyErr.Error()
			dec.Reason = fmt.Sprintf("cold_start apply_error: %v", applyErr)
			o.recordModelOutcome(targetService, dec, applyErr.Error())
			o.recordDecision(dec, applyErr.Error())
			return applyErr
		}
		log.Printf("[EPP-ColdStart] Scaled workload %q to %d replica(s)", targetService, dec.DesiredReplicas)
		dec.Applied = true
		o.recordApplied(targetService, dec.Action, dec.EvaluatedAt)
		o.recordModelOutcome(targetService, dec, "")
		o.recordDecision(dec, "")
		return nil
	})
	return err
}

// GetVerificationState returns strictly read-only diagnostic evidence for the autoscaler loop
// and OSCAR connection without mutating evaluation counters, model state, or history.
func (o *AutoscalerOrchestrator) GetVerificationState(ctx context.Context) AutoscalerVerificationState {
	clusterInfo := o.oscarClient.GetClusterInfo(ctx)

	o.mu.RLock()
	modelDisc := o.modelDiscovery
	hasSnapshot := o.hasConnectedSnapshot
	connectedSnapshot := make([]string, len(o.connectedModels))
	copy(connectedSnapshot, o.connectedModels)
	o.mu.RUnlock()

	if modelDisc == nil {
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

	connected := connectedSnapshot
	var discErr string
	if !hasSnapshot {
		discovered, err := modelDisc.ListConnectedModels(ctx)
		if err != nil {
			discErr = err.Error()
		} else {
			connected = discovered
		}
	}
	if connected == nil {
		connected = []string{}
	}

	// Read-only OSCAR summaries per connected model (no locks held during network calls).
	svcSummaries := make(map[string]*domain.OscarServiceSummary, len(connected))
	svcErrors := make(map[string]error, len(connected))
	for _, m := range connected {
		sum, err := o.oscarClient.GetService(ctx, m)
		svcSummaries[m] = sum
		if err != nil {
			svcErrors[m] = err
		}
	}

	o.mu.RLock()
	defer o.mu.RUnlock()

	var last *domain.ScalingDecision
	if len(o.history) > 0 {
		copyLast := o.history[len(o.history)-1]
		last = &copyLast
	}

	var modelStates []ModelAutoscalerState
	primaryIdx := -1
	for i, m := range connected {
		ms := ModelAutoscalerState{
			ServiceName:            m,
			OscarServiceRegistered: svcSummaries[m] != nil,
			OscarServiceSummary:    svcSummaries[m],
		}
		if sum := svcSummaries[m]; sum != nil && sum.ScaleBoundsConfigured {
			b := sum.ScaleBounds()
			ms.OscarScaleBounds = &b
		}
		if st, ok := o.models[m]; ok && st != nil {
			ms.Evaluations = st.evaluations
			if st.lastDecision != nil {
				cp := *st.lastDecision
				ms.LastScalingDecision = &cp
			}
			ms.LastError = st.lastError
			if st.lastLifecycle != nil {
				cpLC := *st.lastLifecycle
				ms.Lifecycle = &cpLC
			}
			if st.coldStart != nil {
				ms.PendingColdStart = st.coldStart.IsPending()
			}
			if len(st.clusterStatuses) > 0 {
				cpCl := make([]domain.ClusterDiscoveryStatus, len(st.clusterStatuses))
				copy(cpCl, st.clusterStatuses)
				ms.ClusterDiscovery = cpCl
			}
		}
		if ms.LastError == "" && svcErrors[m] != nil {
			ms.LastError = svcErrors[m].Error()
		}
		if m == o.serviceName {
			primaryIdx = i
		}
		modelStates = append(modelStates, ms)
	}

	if len(modelStates) > 0 && primaryIdx == -1 {
		primaryIdx = 0
	}

	out := AutoscalerVerificationState{
		TotalEvaluations:      o.totalEvaluations,
		DynamicModelDiscovery: true,
		ConnectedModels:       connected,
		Models:                modelStates,
		OscarCluster:          clusterInfo,
		LastScalingDecision:   last,
		LastError:             o.lastError,
		ControllerRunning:     o.controllerRunning,
		LeaderElectionEnabled: o.leaderElectionEnabled,
		IsLeader:              o.isLeader,
		LeaderIdentity:        o.leaderIdentity,
	}
	if out.LastError == "" && discErr != "" {
		out.LastError = discErr
	}
	if primaryIdx >= 0 {
		primary := modelStates[primaryIdx]
		out.ServiceName = primary.ServiceName
		out.OscarServiceRegistered = primary.OscarServiceRegistered
		out.OscarServiceSummary = primary.OscarServiceSummary
		out.OscarScaleBounds = primary.OscarScaleBounds
		out.Lifecycle = primary.Lifecycle
		out.PendingColdStart = primary.PendingColdStart
		out.ClusterDiscovery = primary.ClusterDiscovery
	}
	return out
}
