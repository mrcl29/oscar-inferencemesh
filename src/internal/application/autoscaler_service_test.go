package application_test

import (
	"context"
	"errors"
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
