package application_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/application"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

type recordingOscar struct {
	mu       sync.Mutex
	service  *domain.OscarServiceSummary
	getErr   error
	applyErr error
	applied  []domain.ScalingDecision
}

func (r *recordingOscar) GetClusterInfo(context.Context) domain.OscarClusterStatus {
	return domain.OscarClusterStatus{Connected: true, ClusterID: "local", AdapterMode: "oscar-rest"}
}

func (r *recordingOscar) GetService(_ context.Context, name string) (*domain.OscarServiceSummary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return nil, r.getErr
	}
	if r.service != nil {
		copySvc := *r.service
		return &copySvc, nil
	}
	return &domain.OscarServiceSummary{
		Name:                  name,
		ClusterID:             "local",
		MinReplicas:           1,
		MaxReplicas:           3,
		ScaleBoundsConfigured: true,
		ScaleSource:           "model_serving.llm_inference",
	}, nil
}

func (r *recordingOscar) setService(svc *domain.OscarServiceSummary, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.service = svc
	r.getErr = err
}

func (r *recordingOscar) ApplyScalingDecision(_ context.Context, d domain.ScalingDecision) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.applied = append(r.applied, d)
	return r.applyErr
}

func (r *recordingOscar) calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.applied)
}

type lifecycleStubDiscovery struct {
	stubDiscovery
	lifecycle domain.WorkerLifecycleSnapshot
}

func (l *lifecycleStubDiscovery) ObserveLifecycle(context.Context, string) (domain.WorkerLifecycleSnapshot, error) {
	return l.lifecycle, nil
}

func TestActiveAutoscalerPolicy_ScaleUpDownBoundsAndCooldown(t *testing.T) {
	policy := application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
		KVCacheUpscaleThreshold:     0.80,
		KVCacheDownscaleThreshold:   0.30,
		WaitingQueueUpscaleThresh:   5,
		WaitingQueueDownscaleThresh: 0,
		ScaleUpCooldown:             30 * time.Second,
		ScaleDownCooldown:           60 * time.Second,
		MetricsMaxAge:               10 * time.Second,
	})
	bounds := domain.ScaleBounds{MinReplicas: 0, MaxReplicas: 3, Configured: true}
	now := time.Now().UTC()
	ep1 := domain.WorkerEndpoint{Name: "w1", Address: "10.0.0.1", Port: 8000, Ready: true}
	ep2 := domain.WorkerEndpoint{Name: "w2", Address: "10.0.0.2", Port: 8000, Ready: true}

	// 1. Scale up on high KV saturation.
	d := policy.Evaluate("m", []domain.WorkerEndpoint{ep1}, map[string]domain.EndpointMetrics{
		"w1": {EndpointName: "w1", KVCacheUsagePerc: 0.92, WaitingRequests: 0, Reachable: true, ScrapedAt: now},
	}, bounds)
	if d.Action != domain.ScalingActionScaleUp || d.DesiredReplicas != 2 {
		t.Fatalf("expected scale_up 1->2, got %+v", d)
	}

	// 2. Cooldown suppresses immediate repeat scale-up.
	policy.RecordApplied(domain.ScalingActionScaleUp, now)
	d = policy.Evaluate("m", []domain.WorkerEndpoint{ep1}, map[string]domain.EndpointMetrics{
		"w1": {EndpointName: "w1", KVCacheUsagePerc: 0.95, WaitingRequests: 8, Reachable: true, ScrapedAt: now},
	}, bounds)
	if d.Action != domain.ScalingActionNoOp || !strings.Contains(d.Reason, "cooldown") {
		t.Fatalf("expected cooldown-suppressed no_op, got %+v", d)
	}

	// 3. Stale/missing telemetry blocks scale-down.
	d = policy.Evaluate("m", []domain.WorkerEndpoint{ep1, ep2}, map[string]domain.EndpointMetrics{
		"w1": {EndpointName: "w1", KVCacheUsagePerc: 0.01, WaitingRequests: 0, RunningRequests: 0, Reachable: true, ScrapedAt: now.Add(-30 * time.Second)},
	}, bounds)
	if d.Action != domain.ScalingActionNoOp || !strings.Contains(d.Reason, "stale") {
		t.Fatalf("expected stale telemetry scale_down block, got %+v", d)
	}

	// 4. Fresh idle pool after cooldown scales down cleanly (even toward 0 when MinReplicas=0).
	policy.RecordApplied(domain.ScalingActionScaleUp, now.Add(-2*time.Minute))
	d = policy.Evaluate("m", []domain.WorkerEndpoint{ep1}, map[string]domain.EndpointMetrics{
		"w1": {EndpointName: "w1", KVCacheUsagePerc: 0.05, WaitingRequests: 0, RunningRequests: 0, Reachable: true, ScrapedAt: now},
	}, bounds)
	if d.Action != domain.ScalingActionScaleDown || d.DesiredReplicas != 0 {
		t.Fatalf("expected scale_down 1->0, got %+v", d)
	}

	// 5. Ceiling guard scales down immediately when OSCAR max_scale is lowered below current replicas.
	lowered := domain.ScaleBounds{MinReplicas: 0, MaxReplicas: 1, Configured: true}
	d = policy.Evaluate("m", []domain.WorkerEndpoint{ep1, ep2}, map[string]domain.EndpointMetrics{}, lowered)
	if d.Action != domain.ScalingActionScaleDown || d.DesiredReplicas != 1 || !strings.Contains(d.Reason, "above max_replicas") {
		t.Fatalf("expected ceiling guard scale_down 2->1, got %+v", d)
	}
}

func TestAutoscalerOrchestrator_HotReloadsOscarBoundsAndPausesWhenUnavailable(t *testing.T) {
	osc := &recordingOscar{}
	ep1 := domain.WorkerEndpoint{Name: "w1", Address: "10.0.0.1", Port: 8000, Ready: true}
	ep2 := domain.WorkerEndpoint{Name: "w2", Address: "10.0.0.2", Port: 8000, Ready: true}
	disc := &stubDiscovery{endpoints: []domain.WorkerEndpoint{ep1, ep2}}
	orch := application.NewAutoscalerOrchestrator(
		"m",
		disc,
		&stubMetrics{},
		application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
			KVCacheUpscaleThreshold:   0.80,
			KVCacheDownscaleThreshold: 0.30,
		}),
		osc,
	)

	// 1. Hot floor raise: min_scale raised to 3 scales 2->3.
	osc.setService(&domain.OscarServiceSummary{
		Name: "m", ClusterID: "local", MinReplicas: 3, MaxReplicas: 5, ScaleBoundsConfigured: true,
	}, nil)
	dec := orch.ReconcileOnce(context.Background())
	if dec.Action != domain.ScalingActionScaleUp || dec.DesiredReplicas != 3 || !dec.Applied {
		t.Fatalf("expected hot floor scale_up 2->3, got %+v", dec)
	}

	// 2. Hot ceiling drop: max_scale lowered to 1 scales 2->1.
	osc.setService(&domain.OscarServiceSummary{
		Name: "m", ClusterID: "local", MinReplicas: 0, MaxReplicas: 1, ScaleBoundsConfigured: true,
	}, nil)
	dec = orch.ReconcileOnce(context.Background())
	if dec.Action != domain.ScalingActionScaleDown || dec.DesiredReplicas != 1 || !dec.Applied {
		t.Fatalf("expected hot ceiling scale_down 2->1, got %+v", dec)
	}

	// 3. OSCAR GetService error pauses scaling.
	callsBefore := osc.calls()
	osc.setService(nil, errors.New("oscar unreachable"))
	dec = orch.ReconcileOnce(context.Background())
	if dec.Action != domain.ScalingActionNoOp || !strings.Contains(dec.Reason, "oscar_bounds_error") || osc.calls() != callsBefore {
		t.Fatalf("expected paused oscar_bounds_error with no PUT, got %+v", dec)
	}

	// 4. Service missing in OSCAR pauses scaling.
	osc.setService(nil, nil)
	orchMissing := application.NewAutoscalerOrchestrator(
		"m",
		disc,
		&stubMetrics{},
		application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}),
		&missingServiceOscar{},
	)
	dec = orchMissing.ReconcileOnce(context.Background())
	if dec.Action != domain.ScalingActionNoOp || !strings.Contains(dec.Reason, "oscar_service_not_found") {
		t.Fatalf("expected paused oscar_service_not_found, got %+v", dec)
	}

	// 5. Missing scale bounds pauses scaling.
	osc.setService(&domain.OscarServiceSummary{
		Name: "m", ClusterID: "local", ScaleBoundsConfigured: false,
	}, nil)
	dec = orch.ReconcileOnce(context.Background())
	if dec.Action != domain.ScalingActionNoOp || !strings.Contains(dec.Reason, "oscar_scale_bounds_missing") || osc.calls() != callsBefore {
		t.Fatalf("expected paused oscar_scale_bounds_missing with no PUT, got %+v", dec)
	}
}

type missingServiceOscar struct{}

func (missingServiceOscar) GetClusterInfo(context.Context) domain.OscarClusterStatus {
	return domain.OscarClusterStatus{Connected: true, ClusterID: "local", AdapterMode: "oscar-rest"}
}

func (missingServiceOscar) GetService(context.Context, string) (*domain.OscarServiceSummary, error) {
	return nil, nil
}

func (missingServiceOscar) ApplyScalingDecision(context.Context, domain.ScalingDecision) error {
	return nil
}

func TestAutoscalerOrchestrator_RequestColdStartUsesLiveOscarBounds(t *testing.T) {
	osc := &recordingOscar{
		service: &domain.OscarServiceSummary{
			Name: "m", ClusterID: "local", MinReplicas: 0, MaxReplicas: 4, ScaleBoundsConfigured: true,
		},
	}
	orch := application.NewAutoscalerOrchestrator(
		"m",
		&stubDiscovery{},
		&stubMetrics{},
		application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}),
		osc,
	)
	if err := orch.RequestColdStart(context.Background(), "m"); err != nil {
		t.Fatalf("expected cold-start to succeed with [0,4], got %v", err)
	}
	if osc.calls() != 1 || osc.applied[0].DesiredReplicas != 1 {
		t.Fatalf("expected 1 cold-start PUT with DesiredReplicas=1, got %+v", osc.applied)
	}

	// max_scale=0 must refuse cold-start without issuing a PUT.
	oscZero := &recordingOscar{
		service: &domain.OscarServiceSummary{
			Name: "m", ClusterID: "local", MinReplicas: 0, MaxReplicas: 0, ScaleBoundsConfigured: true,
		},
	}
	orchZero := application.NewAutoscalerOrchestrator(
		"m",
		&stubDiscovery{},
		&stubMetrics{},
		application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}),
		oscZero,
	)
	if err := orchZero.RequestColdStart(context.Background(), "m"); err == nil || !strings.Contains(err.Error(), "max_scale is 0") {
		t.Fatalf("expected cold-start rejected when max_scale=0, got %v", err)
	}
	if oscZero.calls() != 0 {
		t.Fatalf("expected 0 PUTs when max_scale=0, got %d", oscZero.calls())
	}
}

func TestAutoscalerOrchestrator_SurfacesDiscoveryAndApplyErrors(t *testing.T) {
	osc := &recordingOscar{}
	orch := application.NewAutoscalerOrchestrator(
		"m",
		&stubDiscovery{err: errors.New("k8s api 403")},
		&stubMetrics{},
		application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}),
		osc,
	)
	dec := orch.ReconcileOnce(context.Background())
	if dec.Error == "" || !strings.Contains(dec.Reason, "discovery_error") {
		t.Fatalf("expected discovery_error surfaced, got %+v", dec)
	}
	if st := orch.GetVerificationState(context.Background()); st.LastError == "" {
		t.Fatalf("expected LastError populated on verification state")
	}

	// Apply error is surfaced and not marked Applied.
	oscFail := &recordingOscar{applyErr: errors.New("oscar put 500")}
	orch2 := application.NewAutoscalerOrchestrator(
		"m",
		&stubDiscovery{},
		&stubMetrics{},
		application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}),
		oscFail,
	)
	dec2 := orch2.ReconcileOnce(context.Background())
	if dec2.Applied || dec2.Error == "" || !strings.Contains(dec2.Reason, "apply_error") {
		t.Fatalf("expected apply_error surfaced and Applied=false, got %+v", dec2)
	}
}

func TestAutoscalerOrchestrator_SuppressesScaleUpWhileProvisioning(t *testing.T) {
	osc := &recordingOscar{}
	disc := &lifecycleStubDiscovery{
		lifecycle: domain.WorkerLifecycleSnapshot{
			State:             domain.WorkerLifecycleProvisioning,
			ProvisioningCount: 1,
			TotalCount:        1,
		},
	}
	orch := application.NewAutoscalerOrchestrator(
		"m",
		disc,
		&stubMetrics{},
		application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}),
		osc,
	)
	dec := orch.ReconcileOnce(context.Background())
	if dec.Action != domain.ScalingActionNoOp || !strings.Contains(dec.Reason, "suppressed") {
		t.Fatalf("expected scale_up suppressed while provisioning, got %+v", dec)
	}
	if osc.calls() != 0 {
		t.Fatalf("expected 0 OSCAR apply calls while provisioning, got %d", osc.calls())
	}
}

func TestColdStartCoordinator_CoalescesConcurrentDemand(t *testing.T) {
	var calls atomic.Int32
	coord := application.NewColdStartCoordinator(30*time.Second, 3)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = coord.Trigger(context.Background(), "m", 1, domain.WorkerLifecycleSnapshot{State: domain.WorkerLifecycleAbsent}, func(context.Context, domain.ScalingDecision) error {
				calls.Add(1)
				time.Sleep(20 * time.Millisecond)
				return nil
			})
		}()
	}
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 coalesced cold-start trigger, got %d", got)
	}
	if !coord.IsPending() {
		t.Fatalf("expected coordinator IsPending()=true after trigger")
	}
	coord.MarkReady()
	if coord.IsPending() {
		t.Fatalf("expected coordinator IsPending()=false after MarkReady()")
	}
}

func TestReconciliationController_RunsAutonomouslyAndStopsCleanly(t *testing.T) {
	osc := &recordingOscar{}
	orch := application.NewAutoscalerOrchestrator(
		"m",
		&stubDiscovery{endpoints: []domain.WorkerEndpoint{{Name: "w1", Address: "10.0.0.1", Port: 8000, Ready: true}}},
		&stubMetrics{},
		application.NewNoOpAutoscalerPolicy(),
		osc,
	)
	ctrl := application.NewReconciliationController(orch, 15*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	ctrl.Start(ctx)

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if orch.GetVerificationState(context.Background()).TotalEvaluations >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	ctrl.Stop()

	st := orch.GetVerificationState(context.Background())
	if st.TotalEvaluations < 2 {
		t.Fatalf("expected autonomous reconciliations >= 2 without HTTP traffic, got %d", st.TotalEvaluations)
	}
	if st.ControllerRunning {
		t.Fatalf("expected ControllerRunning=false after Stop()")
	}
}

type federatedStubDiscovery struct {
	res domain.FederatedDiscoveryResult
	err error
}

func (f *federatedStubDiscovery) ListEndpoints(context.Context, string) ([]domain.WorkerEndpoint, error) {
	return f.res.Endpoints, f.err
}

func (f *federatedStubDiscovery) DiscoverFederated(context.Context, string) (domain.FederatedDiscoveryResult, error) {
	return f.res, f.err
}

func TestAutoscalerOrchestrator_PartialClusterFailurePausesScalingAndSurfacesError(t *testing.T) {
	osc := &recordingOscar{}
	epA := domain.WorkerEndpoint{ClusterID: "cluster-a", Name: "worker-0", Namespace: "oscar-svc", Address: "10.10.0.1", Port: 8000, Ready: true}
	now := time.Now().UTC()
	disc := &federatedStubDiscovery{
		res: domain.FederatedDiscoveryResult{
			Endpoints: []domain.WorkerEndpoint{epA},
			Clusters: []domain.ClusterDiscoveryStatus{
				{ClusterID: "cluster-a", Healthy: true, EndpointCount: 1},
				{ClusterID: "cluster-b", Healthy: false, Error: "kubernetes API returned HTTP 500"},
			},
		},
	}
	metricsMap := &stubMetrics{
		metrics: map[string]domain.EndpointMetrics{
			epA.Key(): {ClusterID: "cluster-a", EndpointKey: epA.Key(), EndpointName: "worker-0", KVCacheUsagePerc: 0.99, WaitingRequests: 10, Reachable: true, ScrapedAt: now},
		},
	}
	orch := application.NewAutoscalerOrchestrator(
		"m",
		disc,
		metricsMap,
		application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
			KVCacheUpscaleThreshold: 0.80,
		}),
		osc,
	)

	dec := orch.ReconcileOnce(context.Background())
	if dec.Action != domain.ScalingActionNoOp {
		t.Fatalf("expected scaling paused (no_op) on partial cluster failure, got %+v", dec)
	}
	if !strings.Contains(dec.Reason, "partial_discovery_error") || !strings.Contains(dec.Error, "cluster-b") {
		t.Fatalf("expected partial_discovery_error mentioning cluster-b, got %+v", dec)
	}
	if osc.calls() != 0 {
		t.Fatalf("expected 0 OSCAR apply calls during partial failure, got %d", osc.calls())
	}

	st := orch.GetVerificationState(context.Background())
	if st.LastError == "" || len(st.ClusterDiscovery) != 2 {
		t.Fatalf("expected LastError and 2 ClusterDiscovery statuses, got %+v", st)
	}
}

type stubConnectedModels struct {
	mu     sync.Mutex
	models []string
	err    error
}

func (s *stubConnectedModels) ListConnectedModels(context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	out := make([]string, len(s.models))
	copy(out, s.models)
	return out, nil
}

func (s *stubConnectedModels) set(models []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.models = models
	s.err = err
}

type perModelOscar struct {
	mu       sync.Mutex
	services map[string]*domain.OscarServiceSummary
	queried  []string
	applied  []domain.ScalingDecision
}

func (p *perModelOscar) GetClusterInfo(context.Context) domain.OscarClusterStatus {
	return domain.OscarClusterStatus{Connected: true, ClusterID: "local", AdapterMode: "oscar-rest"}
}

func (p *perModelOscar) GetService(_ context.Context, name string) (*domain.OscarServiceSummary, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queried = append(p.queried, name)
	svc, ok := p.services[name]
	if !ok || svc == nil {
		return nil, nil
	}
	cp := *svc
	return &cp, nil
}

func (p *perModelOscar) ApplyScalingDecision(_ context.Context, d domain.ScalingDecision) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.applied = append(p.applied, d)
	return nil
}

func (p *perModelOscar) queriedList() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.queried))
	copy(out, p.queried)
	return out
}

func (p *perModelOscar) appliedList() []domain.ScalingDecision {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]domain.ScalingDecision, len(p.applied))
	copy(out, p.applied)
	return out
}

type perModelDiscovery struct {
	mu        sync.Mutex
	endpoints map[string][]domain.WorkerEndpoint
}

func (d *perModelDiscovery) ListEndpoints(_ context.Context, modelName string) ([]domain.WorkerEndpoint, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	eps := d.endpoints[modelName]
	out := make([]domain.WorkerEndpoint, len(eps))
	copy(out, eps)
	return out, nil
}

func (d *perModelDiscovery) ObserveLifecycle(_ context.Context, modelName string) (domain.WorkerLifecycleSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	eps := d.endpoints[modelName]
	ready := 0
	for _, ep := range eps {
		if ep.Ready {
			ready++
		}
	}
	state := domain.WorkerLifecycleAbsent
	if ready > 0 {
		state = domain.WorkerLifecycleReady
	}
	return domain.WorkerLifecycleSnapshot{
		State:      state,
		ReadyCount: ready,
		TotalCount: ready,
		ObservedAt: time.Now().UTC(),
	}, nil
}

func TestAutoscalerOrchestrator_DynamicMultiModelDiscoveryAndIsolation(t *testing.T) {
	now := time.Now().UTC()
	epQwen := domain.WorkerEndpoint{Name: "qwen-w1", Address: "10.0.0.1", Port: 8000, ModelName: "qwen2-5-05b-instruct", Ready: true}
	epMistral := domain.WorkerEndpoint{Name: "mistral-w1", Address: "10.0.0.2", Port: 8000, ModelName: "mistral-7b", Ready: true}

	t.Run("overrides_static_model_and_isolates_cooldowns", func(t *testing.T) {
		osc := &perModelOscar{
			services: map[string]*domain.OscarServiceSummary{
				"qwen2-5-05b-instruct": {Name: "qwen2-5-05b-instruct", MinReplicas: 0, MaxReplicas: 3, ScaleBoundsConfigured: true, ScaleSource: "kserve"},
				"mistral-7b":           {Name: "mistral-7b", MinReplicas: 0, MaxReplicas: 3, ScaleBoundsConfigured: true, ScaleSource: "kserve"},
			},
		}
		disc := &perModelDiscovery{
			endpoints: map[string][]domain.WorkerEndpoint{
				"qwen2-5-05b-instruct": {epQwen},
				"mistral-7b":           {epMistral},
			},
		}
		metricsMap := &stubMetrics{
			metrics: map[string]domain.EndpointMetrics{
				epQwen.Key():    {EndpointName: epQwen.Name, KVCacheUsagePerc: 0.95, WaitingRequests: 6, Reachable: true, ScrapedAt: now},
				epMistral.Key(): {EndpointName: epMistral.Name, KVCacheUsagePerc: 0.10, WaitingRequests: 0, RunningRequests: 1, Reachable: true, ScrapedAt: now},
			},
		}
		modelDisc := &stubConnectedModels{models: []string{"mistral-7b", "qwen2-5-05b-instruct"}}
		policy := application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
			KVCacheUpscaleThreshold:   0.80,
			KVCacheDownscaleThreshold: 0.30,
			WaitingQueueUpscaleThresh: 5,
			ScaleUpCooldown:           5 * time.Minute,
			ScaleDownCooldown:         5 * time.Minute,
			MetricsMaxAge:             30 * time.Second,
		})

		orch := application.NewAutoscalerOrchestrator("llama-3-8b", disc, metricsMap, policy, osc)
		orch.SetConnectedModelDiscovery(modelDisc)

		// Cycle 1: qwen scales up and enters cooldown; mistral stays steady.
		orch.ReconcileOnce(context.Background())
		for _, q := range osc.queriedList() {
			if q == "llama-3-8b" {
				t.Fatalf("expected stale static model 'llama-3-8b' never to be queried in OSCAR")
			}
		}
		applied := osc.appliedList()
		if len(applied) != 1 || applied[0].ServiceName != "qwen2-5-05b-instruct" || applied[0].DesiredReplicas != 2 {
			t.Fatalf("expected only qwen scale_up 1->2 in cycle 1, got %+v", applied)
		}

		// Cycle 2: immediately saturate mistral within qwen's cooldown -> mistral MUST scale up.
		metricsMap.metrics[epMistral.Key()] = domain.EndpointMetrics{
			EndpointName: epMistral.Name, KVCacheUsagePerc: 0.92, WaitingRequests: 7, Reachable: true, ScrapedAt: time.Now().UTC(),
		}
		metricsMap.metrics[epQwen.Key()] = domain.EndpointMetrics{
			EndpointName: epQwen.Name, KVCacheUsagePerc: 0.95, WaitingRequests: 6, Reachable: true, ScrapedAt: time.Now().UTC(),
		}
		orch.ReconcileOnce(context.Background())
		applied = osc.appliedList()
		if len(applied) != 2 || applied[1].ServiceName != "mistral-7b" || applied[1].DesiredReplicas != 2 {
			t.Fatalf("expected mistral to scale up independently of qwen cooldown, got %+v", applied)
		}

		st := orch.GetVerificationState(context.Background())
		if !st.DynamicModelDiscovery || len(st.ConnectedModels) != 2 || len(st.Models) != 2 {
			t.Fatalf("unexpected multi-model verification state: %+v", st)
		}
	})

	t.Run("isolates_per_model_oscar_errors_and_prunes_removed_models", func(t *testing.T) {
		osc := &perModelOscar{
			services: map[string]*domain.OscarServiceSummary{
				"qwen2-5-05b-instruct": {Name: "qwen2-5-05b-instruct", MinReplicas: 0, MaxReplicas: 3, ScaleBoundsConfigured: true, ScaleSource: "kserve"},
			},
		}
		disc := &perModelDiscovery{
			endpoints: map[string][]domain.WorkerEndpoint{
				"qwen2-5-05b-instruct": {epQwen},
				"mistral-7b":           {epMistral},
			},
		}
		metricsMap := &stubMetrics{
			metrics: map[string]domain.EndpointMetrics{
				epQwen.Key(): {EndpointName: epQwen.Name, KVCacheUsagePerc: 0.95, WaitingRequests: 6, Reachable: true, ScrapedAt: now},
			},
		}
		modelDisc := &stubConnectedModels{models: []string{"mistral-7b", "qwen2-5-05b-instruct"}}
		orch := application.NewAutoscalerOrchestrator("llama-3-8b", disc, metricsMap, application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
			KVCacheUpscaleThreshold: 0.80,
			MetricsMaxAge:           30 * time.Second,
		}), osc)
		orch.SetConnectedModelDiscovery(modelDisc)

		orch.ReconcileOnce(context.Background())
		applied := osc.appliedList()
		if len(applied) != 1 || applied[0].ServiceName != "qwen2-5-05b-instruct" {
			t.Fatalf("expected qwen to still scale despite mistral missing in OSCAR, got %+v", applied)
		}
		st := orch.GetVerificationState(context.Background())
		if !strings.Contains(st.LastError, "mistral-7b") {
			t.Fatalf("expected LastError to surface missing mistral-7b, got %q", st.LastError)
		}

		// Disconnect mistral-7b -> next reconcile prunes it and clears LastError.
		modelDisc.set([]string{"qwen2-5-05b-instruct"}, nil)
		orch.ReconcileOnce(context.Background())
		st = orch.GetVerificationState(context.Background())
		if st.LastError != "" || len(st.ConnectedModels) != 1 || st.ConnectedModels[0] != "qwen2-5-05b-instruct" {
			t.Fatalf("expected stale mistral-7b error pruned, got LastError=%q connected=%v", st.LastError, st.ConnectedModels)
		}
	})

	t.Run("zero_connected_models_is_healthy_idle", func(t *testing.T) {
		osc := &perModelOscar{services: map[string]*domain.OscarServiceSummary{}}
		modelDisc := &stubConnectedModels{models: []string{}}
		orch := application.NewAutoscalerOrchestrator("llama-3-8b", &perModelDiscovery{}, &stubMetrics{}, application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}), osc)
		orch.SetConnectedModelDiscovery(modelDisc)

		dec := orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionNoOp || !strings.Contains(dec.Reason, "no_connected_models") {
			t.Fatalf("expected no_connected_models no_op, got %+v", dec)
		}
		if len(osc.appliedList()) != 0 {
			t.Fatalf("expected 0 OSCAR apply calls with 0 connected models")
		}
		st := orch.GetVerificationState(context.Background())
		if !st.DynamicModelDiscovery || len(st.ConnectedModels) != 0 || st.Models != nil || st.LastError != "" || st.ServiceName != "" {
			t.Fatalf("expected healthy idle multi-model verification state, got %+v", st)
		}
	})

	t.Run("surfaces_connected_models_discovery_error_without_put", func(t *testing.T) {
		osc := &perModelOscar{services: map[string]*domain.OscarServiceSummary{}}
		modelDisc := &stubConnectedModels{err: errors.New("kubernetes API returned HTTP 403")}
		orch := application.NewAutoscalerOrchestrator("llama-3-8b", &perModelDiscovery{}, &stubMetrics{}, application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}), osc)
		orch.SetConnectedModelDiscovery(modelDisc)

		dec := orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionNoOp || !strings.Contains(dec.Reason, "connected_models_discovery_error") {
			t.Fatalf("expected connected_models_discovery_error, got %+v", dec)
		}
		if len(osc.appliedList()) != 0 {
			t.Fatalf("expected 0 OSCAR apply calls on discovery error")
		}
		st := orch.GetVerificationState(context.Background())
		if !strings.Contains(st.LastError, "403") {
			t.Fatalf("expected LastError containing 403, got %q", st.LastError)
		}
	})

	t.Run("isolates_cold_start_coordinators_per_model", func(t *testing.T) {
		osc := &perModelOscar{
			services: map[string]*domain.OscarServiceSummary{
				"model-a": {Name: "model-a", MinReplicas: 0, MaxReplicas: 2, ScaleBoundsConfigured: true, ScaleSource: "kserve"},
				"model-b": {Name: "model-b", MinReplicas: 0, MaxReplicas: 2, ScaleBoundsConfigured: true, ScaleSource: "kserve"},
			},
		}
		orch := application.NewAutoscalerOrchestrator("", &perModelDiscovery{}, &stubMetrics{}, application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}), osc)
		orch.SetConnectedModelDiscovery(&stubConnectedModels{models: []string{"model-a", "model-b"}})
		orch.SetColdStartCoordinator(application.NewColdStartCoordinator(30*time.Second, 3))

		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(2)
			go func() {
				defer wg.Done()
				_ = orch.RequestColdStart(context.Background(), "model-a")
			}()
			go func() {
				defer wg.Done()
				_ = orch.RequestColdStart(context.Background(), "model-b")
			}()
		}
		wg.Wait()

		counts := map[string]int{}
		for _, d := range osc.appliedList() {
			counts[d.ServiceName]++
		}
		if counts["model-a"] != 1 || counts["model-b"] != 1 {
			t.Fatalf("expected exactly 1 coalesced cold-start PUT per model, got counts=%v", counts)
		}
	})
}

type recordingWorkloadScaler struct {
	mu    sync.Mutex
	calls []struct {
		service string
		desired int
	}
	err error
}

func (s *recordingWorkloadScaler) ScaleWorkload(_ context.Context, serviceName string, desiredReplicas int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, struct {
		service string
		desired int
	}{service: serviceName, desired: desiredReplicas})
	return s.err
}

func (s *recordingWorkloadScaler) snapshot() []struct {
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

func TestAutoscalerOrchestrator_WorkloadScalerActuation(t *testing.T) {
	now := time.Now().UTC()
	ep1 := domain.WorkerEndpoint{Name: "w1", Address: "10.0.0.1", Port: 8000, ModelName: "qwen2-5-05b-instruct", Ready: true}

	t.Run("scales_down_to_zero_and_up_without_oscar_put", func(t *testing.T) {
		osc := &perModelOscar{
			services: map[string]*domain.OscarServiceSummary{
				"qwen2-5-05b-instruct": {Name: "qwen2-5-05b-instruct", MinReplicas: 0, MaxReplicas: 2, ScaleBoundsConfigured: true, ScaleSource: "model_serving.llm_inference"},
			},
		}
		scaler := &recordingWorkloadScaler{}
		disc := &perModelDiscovery{endpoints: map[string][]domain.WorkerEndpoint{"qwen2-5-05b-instruct": {ep1}}}
		metricsMap := &stubMetrics{
			metrics: map[string]domain.EndpointMetrics{
				ep1.Key(): {EndpointName: ep1.Name, KVCacheUsagePerc: 0.02, WaitingRequests: 0, RunningRequests: 0, Reachable: true, ScrapedAt: now},
			},
		}
		policy := application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
			KVCacheUpscaleThreshold:   0.80,
			KVCacheDownscaleThreshold: 0.30,
			WaitingQueueUpscaleThresh: 5,
			ScaleUpCooldown:           0,
			ScaleDownCooldown:         0,
			MetricsMaxAge:             30 * time.Second,
		})
		orch := application.NewAutoscalerOrchestrator("qwen2-5-05b-instruct", disc, metricsMap, policy, osc)
		orch.SetWorkloadScaler(scaler)

		// Scale down 1 -> 0.
		dec := orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionScaleDown || dec.DesiredReplicas != 0 || !dec.Applied {
			t.Fatalf("expected applied scale_down 1->0, got %+v", dec)
		}

		// Scale up 1 -> 2.
		metricsMap.metrics[ep1.Key()] = domain.EndpointMetrics{
			EndpointName: ep1.Name, KVCacheUsagePerc: 0.95, WaitingRequests: 6, Reachable: true, ScrapedAt: time.Now().UTC(),
		}
		dec = orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionScaleUp || dec.DesiredReplicas != 2 || !dec.Applied {
			t.Fatalf("expected applied scale_up 1->2, got %+v", dec)
		}

		calls := scaler.snapshot()
		if len(calls) != 2 || calls[0].desired != 0 || calls[1].desired != 2 {
			t.Fatalf("unexpected scaler calls: %+v", calls)
		}
		if len(osc.appliedList()) != 0 {
			t.Fatalf("expected 0 OSCAR PUT calls when WorkloadScaler is configured, got %+v", osc.appliedList())
		}
	})

	t.Run("coalesced_cold_start_scales_0_to_1_without_oscar_put", func(t *testing.T) {
		osc := &perModelOscar{
			services: map[string]*domain.OscarServiceSummary{
				"qwen2-5-05b-instruct": {Name: "qwen2-5-05b-instruct", MinReplicas: 0, MaxReplicas: 2, ScaleBoundsConfigured: true, ScaleSource: "model_serving.llm_inference"},
			},
		}
		scaler := &recordingWorkloadScaler{}
		orch := application.NewAutoscalerOrchestrator("", &perModelDiscovery{}, &stubMetrics{}, application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}), osc)
		orch.SetWorkloadScaler(scaler)
		orch.SetColdStartCoordinator(application.NewColdStartCoordinator(30*time.Second, 3))

		var wg sync.WaitGroup
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = orch.RequestColdStart(context.Background(), "qwen2-5-05b-instruct")
			}()
		}
		wg.Wait()

		calls := scaler.snapshot()
		if len(calls) != 1 || calls[0].service != "qwen2-5-05b-instruct" || calls[0].desired != 1 {
			t.Fatalf("expected exactly 1 coalesced ScaleWorkload(qwen, 1), got %+v", calls)
		}
		if len(osc.appliedList()) != 0 {
			t.Fatalf("expected 0 OSCAR PUT calls during cold start, got %+v", osc.appliedList())
		}
	})

	t.Run("fail_closed_when_bounds_missing_or_max_zero", func(t *testing.T) {
		osc := &perModelOscar{
			services: map[string]*domain.OscarServiceSummary{
				"no-bounds": {Name: "no-bounds", ScaleBoundsConfigured: false},
				"max-zero":  {Name: "max-zero", MinReplicas: 0, MaxReplicas: 0, ScaleBoundsConfigured: true},
			},
		}
		scaler := &recordingWorkloadScaler{}
		orch := application.NewAutoscalerOrchestrator("", &perModelDiscovery{}, &stubMetrics{}, application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{}), osc)
		orch.SetWorkloadScaler(scaler)

		if err := orch.RequestColdStart(context.Background(), "no-bounds"); err == nil {
			t.Fatalf("expected error when OSCAR bounds are missing")
		}
		if err := orch.RequestColdStart(context.Background(), "max-zero"); err == nil {
			t.Fatalf("expected error when OSCAR max_scale is 0")
		}
		if err := orch.RequestColdStart(context.Background(), ""); err == nil {
			t.Fatalf("expected error for empty model name")
		}
		if len(scaler.snapshot()) != 0 {
			t.Fatalf("expected 0 ScaleWorkload calls on fail-closed checks, got %+v", scaler.snapshot())
		}
	})

	t.Run("propagates_scaler_error_and_skips_cooldown", func(t *testing.T) {
		osc := &perModelOscar{
			services: map[string]*domain.OscarServiceSummary{
				"qwen2-5-05b-instruct": {Name: "qwen2-5-05b-instruct", MinReplicas: 0, MaxReplicas: 2, ScaleBoundsConfigured: true, ScaleSource: "model_serving.llm_inference"},
			},
		}
		scaler := &recordingWorkloadScaler{err: errors.New("LLMInferenceService returned HTTP 403")}
		disc := &perModelDiscovery{endpoints: map[string][]domain.WorkerEndpoint{"qwen2-5-05b-instruct": {ep1}}}
		metricsMap := &stubMetrics{
			metrics: map[string]domain.EndpointMetrics{
				ep1.Key(): {EndpointName: ep1.Name, KVCacheUsagePerc: 0.95, WaitingRequests: 8, Reachable: true, ScrapedAt: now},
			},
		}
		policy := application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
			KVCacheUpscaleThreshold: 0.80,
			ScaleUpCooldown:         5 * time.Minute,
			MetricsMaxAge:           30 * time.Second,
		})
		orch := application.NewAutoscalerOrchestrator("qwen2-5-05b-instruct", disc, metricsMap, policy, osc)
		orch.SetWorkloadScaler(scaler)

		dec1 := orch.ReconcileOnce(context.Background())
		if dec1.Applied || dec1.Error == "" || !strings.Contains(dec1.Reason, "apply_error") {
			t.Fatalf("expected apply_error and Applied=false, got %+v", dec1)
		}

		// Clear error -> must NOT be blocked by cooldown since first call failed.
		scaler.err = nil
		dec2 := orch.ReconcileOnce(context.Background())
		if !dec2.Applied || dec2.Action != domain.ScalingActionScaleUp {
			t.Fatalf("expected retry after failed apply not to be blocked by cooldown, got %+v", dec2)
		}
	})
}

func TestAutoscalerOrchestrator_ScaleDownGracePeriodAfterReadinessAndActivity(t *testing.T) {
	ep1 := domain.WorkerEndpoint{Name: "w1", Address: "10.0.0.1", Port: 8000, ModelName: "qwen2-5-05b-instruct", Ready: true}

	t.Run("slow_cold_start_warmup_gets_full_grace_period_after_ready", func(t *testing.T) {
		// Start near wall clock so ColdStartCoordinator's timestamp stays consistent with the fake clock.
		var clockMu sync.Mutex
		now := time.Now().UTC()
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}

		osc := &perModelOscar{
			services: map[string]*domain.OscarServiceSummary{
				"qwen2-5-05b-instruct": {Name: "qwen2-5-05b-instruct", MinReplicas: 0, MaxReplicas: 2, ScaleBoundsConfigured: true, ScaleSource: "model_serving.llm_inference"},
			},
		}
		scaler := &recordingWorkloadScaler{}
		disc := &perModelDiscovery{endpoints: map[string][]domain.WorkerEndpoint{}}
		metricsMap := &stubMetrics{metrics: map[string]domain.EndpointMetrics{}}
		policy := application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
			KVCacheUpscaleThreshold:   0.80,
			KVCacheDownscaleThreshold: 0.30,
			WaitingQueueUpscaleThresh: 5,
			ScaleUpCooldown:           0,
			ScaleDownCooldown:         120 * time.Second,
			MetricsMaxAge:             30 * time.Second,
		})
		policy.SetClock(clock)
		orch := application.NewAutoscalerOrchestrator("qwen2-5-05b-instruct", disc, metricsMap, policy, osc)
		orch.SetClock(clock)
		orch.SetWorkloadScaler(scaler)
		orch.SetColdStartCoordinator(application.NewColdStartCoordinator(30*time.Second, 3))

		// Cold start requested at 0 workers.
		if err := orch.RequestColdStart(context.Background(), "qwen2-5-05b-instruct"); err != nil {
			t.Fatalf("RequestColdStart failed: %v", err)
		}
		// Simulate slow warmup exceeding ScaleDownCooldown while still at 0 ready workers.
		advance(180 * time.Second)

		// Worker finally becomes Ready with idle metrics -> MUST get full grace period (no immediate scale-down).
		disc.mu.Lock()
		disc.endpoints["qwen2-5-05b-instruct"] = []domain.WorkerEndpoint{ep1}
		disc.mu.Unlock()
		metricsMap.metrics[ep1.Key()] = domain.EndpointMetrics{
			EndpointName: ep1.Name, KVCacheUsagePerc: 0.01, WaitingRequests: 0, RunningRequests: 0, Reachable: true, ScrapedAt: clock(),
		}

		dec := orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionNoOp || !strings.Contains(dec.Reason, "idle grace period") {
			t.Fatalf("expected immediate post-readiness scale_down suppressed by idle grace period, got %+v", dec)
		}
		if len(scaler.snapshot()) != 1 {
			t.Fatalf("expected only initial cold-start call, got %+v", scaler.snapshot())
		}

		// After grace period elapses with worker still idle -> scales down 1 -> 0.
		advance(121 * time.Second)
		metricsMap.metrics[ep1.Key()] = domain.EndpointMetrics{
			EndpointName: ep1.Name, KVCacheUsagePerc: 0.01, WaitingRequests: 0, RunningRequests: 0, Reachable: true, ScrapedAt: clock(),
		}
		dec = orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionScaleDown || dec.DesiredReplicas != 0 || !dec.Applied {
			t.Fatalf("expected scale_down 1->0 after idle grace period elapsed, got %+v", dec)
		}
	})

	t.Run("request_activity_resets_idle_grace_period", func(t *testing.T) {
		// Start near wall clock so ColdStartCoordinator's timestamp stays consistent with the fake clock.
		var clockMu sync.Mutex
		now := time.Now().UTC()
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}

		osc := &perModelOscar{
			services: map[string]*domain.OscarServiceSummary{
				"qwen2-5-05b-instruct": {Name: "qwen2-5-05b-instruct", MinReplicas: 0, MaxReplicas: 2, ScaleBoundsConfigured: true, ScaleSource: "model_serving.llm_inference"},
			},
		}
		scaler := &recordingWorkloadScaler{}
		disc := &perModelDiscovery{endpoints: map[string][]domain.WorkerEndpoint{"qwen2-5-05b-instruct": {ep1}}}
		metricsMap := &stubMetrics{
			metrics: map[string]domain.EndpointMetrics{
				ep1.Key(): {EndpointName: ep1.Name, KVCacheUsagePerc: 0.01, WaitingRequests: 0, RunningRequests: 0, Reachable: true, ScrapedAt: clock()},
			},
		}
		policy := application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
			KVCacheUpscaleThreshold:   0.80,
			KVCacheDownscaleThreshold: 0.30,
			WaitingQueueUpscaleThresh: 5,
			ScaleDownCooldown:         120 * time.Second,
			MetricsMaxAge:             30 * time.Second,
		})
		policy.SetClock(clock)
		orch := application.NewAutoscalerOrchestrator("qwen2-5-05b-instruct", disc, metricsMap, policy, osc)
		orch.SetClock(clock)
		orch.SetWorkloadScaler(scaler)

		orch.RecordRequestActivity("qwen2-5-05b-instruct")
		dec := orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionNoOp || !strings.Contains(dec.Reason, "idle grace period") {
			t.Fatalf("expected scale_down suppressed by idle grace period after request activity, got %+v", dec)
		}

		advance(121 * time.Second)
		metricsMap.metrics[ep1.Key()] = domain.EndpointMetrics{
			EndpointName: ep1.Name, KVCacheUsagePerc: 0.01, WaitingRequests: 0, RunningRequests: 0, Reachable: true, ScrapedAt: clock(),
		}
		dec = orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionScaleDown || dec.DesiredReplicas != 0 || !dec.Applied {
			t.Fatalf("expected scale_down 1->0 after request grace period elapsed, got %+v", dec)
		}
	})

	t.Run("active_metrics_running_or_waiting_reset_idle_grace_period", func(t *testing.T) {
		// Start near wall clock so ColdStartCoordinator's timestamp stays consistent with the fake clock.
		var clockMu sync.Mutex
		now := time.Now().UTC()
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}

		osc := &perModelOscar{
			services: map[string]*domain.OscarServiceSummary{
				"qwen2-5-05b-instruct": {Name: "qwen2-5-05b-instruct", MinReplicas: 0, MaxReplicas: 2, ScaleBoundsConfigured: true, ScaleSource: "model_serving.llm_inference"},
			},
		}
		scaler := &recordingWorkloadScaler{}
		disc := &perModelDiscovery{endpoints: map[string][]domain.WorkerEndpoint{"qwen2-5-05b-instruct": {ep1}}}
		metricsMap := &stubMetrics{
			metrics: map[string]domain.EndpointMetrics{
				ep1.Key(): {EndpointName: ep1.Name, KVCacheUsagePerc: 0.05, WaitingRequests: 0, RunningRequests: 1, Reachable: true, ScrapedAt: clock()},
			},
		}
		policy := application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
			KVCacheUpscaleThreshold:   0.80,
			KVCacheDownscaleThreshold: 0.30,
			WaitingQueueUpscaleThresh: 5,
			ScaleDownCooldown:         120 * time.Second,
			MetricsMaxAge:             30 * time.Second,
		})
		policy.SetClock(clock)
		orch := application.NewAutoscalerOrchestrator("qwen2-5-05b-instruct", disc, metricsMap, policy, osc)
		orch.SetClock(clock)
		orch.SetWorkloadScaler(scaler)

		// Active request in metrics records activity.
		_ = orch.ReconcileOnce(context.Background())

		// Immediately idle -> must still be suppressed by grace period.
		metricsMap.metrics[ep1.Key()] = domain.EndpointMetrics{
			EndpointName: ep1.Name, KVCacheUsagePerc: 0.01, WaitingRequests: 0, RunningRequests: 0, Reachable: true, ScrapedAt: clock(),
		}
		dec := orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionNoOp || !strings.Contains(dec.Reason, "idle grace period") {
			t.Fatalf("expected scale_down suppressed by idle grace period after active metrics, got %+v", dec)
		}

		advance(121 * time.Second)
		metricsMap.metrics[ep1.Key()] = domain.EndpointMetrics{
			EndpointName: ep1.Name, KVCacheUsagePerc: 0.01, WaitingRequests: 0, RunningRequests: 0, Reachable: true, ScrapedAt: clock(),
		}
		dec = orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionScaleDown || dec.DesiredReplicas != 0 || !dec.Applied {
			t.Fatalf("expected scale_down 1->0 after active metrics grace period elapsed, got %+v", dec)
		}
	})

	t.Run("first_tick_seeds_grace_period_and_stale_active_metrics_ignored", func(t *testing.T) {
		// Start near wall clock so ColdStartCoordinator's timestamp stays consistent with the fake clock.
		var clockMu sync.Mutex
		now := time.Now().UTC()
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}

		osc := &perModelOscar{
			services: map[string]*domain.OscarServiceSummary{
				"qwen2-5-05b-instruct": {Name: "qwen2-5-05b-instruct", MinReplicas: 0, MaxReplicas: 2, ScaleBoundsConfigured: true, ScaleSource: "model_serving.llm_inference"},
			},
		}
		scaler := &recordingWorkloadScaler{}
		disc := &perModelDiscovery{endpoints: map[string][]domain.WorkerEndpoint{"qwen2-5-05b-instruct": {ep1}}}
		metricsMap := &stubMetrics{
			metrics: map[string]domain.EndpointMetrics{
				ep1.Key(): {EndpointName: ep1.Name, KVCacheUsagePerc: 0.01, WaitingRequests: 0, RunningRequests: 0, Reachable: true, ScrapedAt: clock()},
			},
		}
		policy := application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
			KVCacheUpscaleThreshold:   0.80,
			KVCacheDownscaleThreshold: 0.30,
			WaitingQueueUpscaleThresh: 5,
			ScaleDownCooldown:         120 * time.Second,
			MetricsMaxAge:             30 * time.Second,
		})
		policy.SetClock(clock)
		orch := application.NewAutoscalerOrchestrator("qwen2-5-05b-instruct", disc, metricsMap, policy, osc)
		orch.SetClock(clock)
		orch.SetWorkloadScaler(scaler)

		// First tick sees readyCount=1 with idle metrics -> must seed grace period and NOT scale down.
		dec := orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionNoOp || !strings.Contains(dec.Reason, "idle grace period") {
			t.Fatalf("expected first tick to respect idle grace period, got %+v", dec)
		}

		// Advance past grace period; send stale active metric -> must NOT refresh lastActiveAt.
		advance(121 * time.Second)
		metricsMap.metrics[ep1.Key()] = domain.EndpointMetrics{
			EndpointName: ep1.Name, KVCacheUsagePerc: 0.01, WaitingRequests: 5, RunningRequests: 2, Reachable: true, ScrapedAt: clock().Add(-60 * time.Second),
		}
		dec = orch.ReconcileOnce(context.Background())
		if strings.Contains(dec.Reason, "idle grace period") {
			t.Fatalf("stale active metric must not refresh grace period, got %+v", dec)
		}
		// Now present fresh idle metric -> must scale down immediately without another cooldown window.
		metricsMap.metrics[ep1.Key()] = domain.EndpointMetrics{
			EndpointName: ep1.Name, KVCacheUsagePerc: 0.01, WaitingRequests: 0, RunningRequests: 0, Reachable: true, ScrapedAt: clock(),
		}
		dec = orch.ReconcileOnce(context.Background())
		if dec.Action != domain.ScalingActionScaleDown || dec.DesiredReplicas != 0 || !dec.Applied {
			t.Fatalf("expected scale_down after stale active metric did not refresh grace period, got %+v", dec)
		}
	})
}

func TestColdStartCoordinator_ConcurrentTriggerMaxRetriesAndMarkReady(t *testing.T) {
	// maxRetries=1 so the very first failure arms the cooldown + lastErr branch
	// while concurrent Trigger() and MarkReady() calls race on consecutiveFailures.
	coord := application.NewColdStartCoordinator(time.Minute, 1)
	applyErr := errors.New("provision failed")

	// Prime first failure to enter cooldown at consecutiveFailures == maxRetries.
	if triggered, err := coord.Trigger(context.Background(), "m", 1, domain.WorkerLifecycleSnapshot{State: domain.WorkerLifecycleAbsent}, func(context.Context, domain.ScalingDecision) error {
		return applyErr
	}); !triggered || !errors.Is(err, applyErr) {
		t.Fatalf("priming Trigger() = (%v, %v), want (true, %v)", triggered, err, applyErr)
	}
	if _, err := coord.Trigger(context.Background(), "m", 1, domain.WorkerLifecycleSnapshot{State: domain.WorkerLifecycleAbsent}, func(context.Context, domain.ScalingDecision) error {
		return nil
	}); !errors.Is(err, applyErr) && (err == nil || err.Error() != applyErr.Error()) {
		t.Fatalf("expected cooled-down maxRetries error %q, got %v", applyErr, err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = coord.Trigger(context.Background(), "m", 1, domain.WorkerLifecycleSnapshot{State: domain.WorkerLifecycleAbsent}, func(context.Context, domain.ScalingDecision) error {
				return applyErr
			})
		}()
		go func() {
			defer wg.Done()
			coord.MarkReady()
		}()
	}
	wg.Wait()
}

func TestAutoscalerOrchestrator_NoOpSkipsColdStart(t *testing.T) {
	osc := &recordingOscar{getErr: errors.New("should not be called")}
	scaler := &recordingWorkloadScaler{}
	orch := application.NewAutoscalerOrchestrator("m", &stubDiscovery{}, &stubMetrics{}, application.NewNoOpAutoscalerPolicy(), osc)
	orch.SetWorkloadScaler(scaler)

	if err := orch.RequestColdStart(context.Background(), "m"); err != nil {
		t.Fatalf("expected no_op RequestColdStart to return nil, got %v", err)
	}
	if osc.calls() != 0 || len(scaler.snapshot()) != 0 {
		t.Fatalf("expected no mutations in no_op cold start, osc=%d scaler=%d", osc.calls(), len(scaler.snapshot()))
	}
}

func TestNoOpAutoscalerPolicy_FiltersReadyAndSkipsInvalidMetrics(t *testing.T) {
	now := time.Now().UTC()
	epReadyValid := domain.WorkerEndpoint{Name: "w-valid", Address: "10.0.0.1", Port: 8000, Ready: true}
	epReadyNaN := domain.WorkerEndpoint{Name: "w-nan", Address: "10.0.0.2", Port: 8000, Ready: true}
	epReadyInf := domain.WorkerEndpoint{Name: "w-inf", Address: "10.0.0.3", Port: 8000, Ready: true}
	epReadyNeg := domain.WorkerEndpoint{Name: "w-neg", Address: "10.0.0.4", Port: 8000, Ready: true}
	epUnready := domain.WorkerEndpoint{Name: "w-unready", Address: "10.0.0.5", Port: 8000, Ready: false}

	metrics := map[string]domain.EndpointMetrics{
		epReadyValid.Key(): {EndpointKey: epReadyValid.Key(), KVCacheUsagePerc: 0.4, WaitingRequests: 2, Reachable: true, ScrapedAt: now},
		epReadyNaN.Key():   {EndpointKey: epReadyNaN.Key(), KVCacheUsagePerc: math.NaN(), WaitingRequests: 1, Reachable: true, ScrapedAt: now},
		epReadyInf.Key():   {EndpointKey: epReadyInf.Key(), KVCacheUsagePerc: math.Inf(1), WaitingRequests: 1, Reachable: true, ScrapedAt: now},
		epReadyNeg.Key():   {EndpointKey: epReadyNeg.Key(), KVCacheUsagePerc: 0.2, WaitingRequests: -3, Reachable: true, ScrapedAt: now},
		epUnready.Key():    {EndpointKey: epUnready.Key(), KVCacheUsagePerc: 0.99, WaitingRequests: 99, Reachable: true, ScrapedAt: now},
	}

	dec := application.NewNoOpAutoscalerPolicy().Evaluate(
		"m",
		[]domain.WorkerEndpoint{epReadyValid, epReadyNaN, epReadyInf, epReadyNeg, epUnready},
		metrics,
		domain.ScaleBounds{},
	)
	if dec.CurrentReplicas != 4 {
		t.Fatalf("expected 4 ready replicas (unready excluded), got %d", dec.CurrentReplicas)
	}
	if dec.AvgKVCachePerc != 0.4 || dec.TotalWaitingRequests != 2 {
		t.Fatalf("expected only valid ready metric aggregated (kv=0.4, waiting=2), got kv=%v waiting=%d", dec.AvgKVCachePerc, dec.TotalWaitingRequests)
	}
	if _, err := json.Marshal(dec); err != nil {
		t.Fatalf("decision must be JSON-marshalable, got error: %v", err)
	}
}

func TestActiveAutoscalerPolicy_ZeroQueueThresholdDisablesQueueUpscale(t *testing.T) {
	now := time.Now().UTC()
	ep1 := domain.WorkerEndpoint{Name: "w1", Address: "10.0.0.1", Port: 8000, Ready: true}
	policy := application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
		KVCacheUpscaleThreshold:     0.80,
		KVCacheDownscaleThreshold:   0.30,
		WaitingQueueUpscaleThresh:   0,
		WaitingQueueDownscaleThresh: 0,
		MetricsMaxAge:               10 * time.Second,
	})
	bounds := domain.ScaleBounds{MinReplicas: 0, MaxReplicas: 3, Configured: true}

	dec := policy.Evaluate("m", []domain.WorkerEndpoint{ep1}, map[string]domain.EndpointMetrics{
		"w1": {EndpointName: "w1", KVCacheUsagePerc: 0.10, WaitingRequests: 10, RunningRequests: 1, Reachable: true, ScrapedAt: now},
	}, bounds)
	if dec.Action == domain.ScalingActionScaleUp {
		t.Fatalf("WaitingQueueUpscaleThresh=0 must disable queue-triggered upscale, got %+v", dec)
	}
}
