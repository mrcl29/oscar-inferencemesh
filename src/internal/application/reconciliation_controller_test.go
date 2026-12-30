package application

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

type fakeElector struct {
	leader    atomic.Bool
	identity  string
	holder    atomic.Value
	ran       atomic.Bool
	ranCh     chan struct{}
	ranOnce   sync.Once
	exitedCh  chan struct{}
	exitOnce  sync.Once
	checkedCh chan struct{}
}

func newFakeElector(identity string, initialLeader bool) *fakeElector {
	fe := &fakeElector{
		identity: identity,
		ranCh:    make(chan struct{}),
		exitedCh: make(chan struct{}),
	}
	fe.leader.Store(initialLeader)
	if initialLeader {
		fe.holder.Store(identity)
	} else {
		fe.holder.Store("other-pod")
	}
	return fe
}

func (f *fakeElector) IsLeader() bool {
	res := f.leader.Load()
	if f.checkedCh != nil {
		select {
		case f.checkedCh <- struct{}{}:
		default:
		}
	}
	return res
}
func (f *fakeElector) Identity() string { return f.identity }
func (f *fakeElector) HolderIdentity() string {
	v, _ := f.holder.Load().(string)
	return v
}
func (f *fakeElector) Run(ctx context.Context) {
	f.ran.Store(true)
	f.ranOnce.Do(func() { close(f.ranCh) })
	<-ctx.Done()
	f.exitOnce.Do(func() { close(f.exitedCh) })
}

func waitForSignal(t *testing.T, ch <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

type noopDiscovery struct{}

func (noopDiscovery) ListEndpoints(context.Context, string) ([]domain.WorkerEndpoint, error) {
	return nil, nil
}

type notifyingDiscovery struct {
	ch chan struct{}
}

func (d notifyingDiscovery) ListEndpoints(context.Context, string) ([]domain.WorkerEndpoint, error) {
	select {
	case d.ch <- struct{}{}:
	default:
	}
	return nil, nil
}

type noopMetrics struct{}

func (noopMetrics) CollectAll(context.Context, []domain.WorkerEndpoint) map[string]domain.EndpointMetrics {
	return map[string]domain.EndpointMetrics{}
}

type noopOscar struct{}

func (noopOscar) GetClusterInfo(context.Context) domain.OscarClusterStatus {
	return domain.OscarClusterStatus{Connected: true, AdapterMode: "stub"}
}
func (noopOscar) GetService(context.Context, string) (*domain.OscarServiceSummary, error) {
	return nil, nil
}
func (noopOscar) ApplyScalingDecision(context.Context, domain.ScalingDecision) error {
	return nil
}

func TestReconciliationController_LeaderElectionGating(t *testing.T) {
	reconciled := make(chan struct{}, 4)
	orch := NewAutoscalerOrchestrator("m", notifyingDiscovery{ch: reconciled}, noopMetrics{}, NewNoOpAutoscalerPolicy(), noopOscar{})
	ctrl := NewReconciliationController(orch, 5*time.Millisecond)
	elector := newFakeElector("pod-a", false)
	elector.checkedCh = make(chan struct{}, 8)
	ctrl.SetLeaderElector(elector)

	ticks := make(chan time.Time)
	ctrl.tickCh = func(time.Duration) (<-chan time.Time, func()) {
		return ticks, func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctrl.Start(ctx)

	waitForSignal(t, elector.ranCh, "elector.Run start")
	// Start calls IsLeader once before launching the loop, and the loop calls it once immediately.
	waitForSignal(t, elector.checkedCh, "Start follower IsLeader check")
	waitForSignal(t, elector.checkedCh, "initial reconcileIfLeader follower check")
	// Wait for each tick's IsLeader call to complete before mutating leadership.
	ticks <- time.Now()
	waitForSignal(t, elector.checkedCh, "follower tick 1 check")
	ticks <- time.Now()
	waitForSignal(t, elector.checkedCh, "follower tick 2 check")

	if state := orch.GetVerificationState(ctx); state.TotalEvaluations != 0 || state.IsLeader || state.LeaderIdentity != "other-pod" {
		t.Fatalf("follower must not reconcile; got evals=%d leader=%v holder=%q",
			state.TotalEvaluations, state.IsLeader, state.LeaderIdentity)
	}

	// Acquire leadership and send a single tick.
	elector.leader.Store(true)
	elector.holder.Store("pod-a")
	ticks <- time.Now()
	waitForSignal(t, elector.checkedCh, "leader tick check")
	waitForSignal(t, reconciled, "leader reconciliation")

	deadline := time.Now().Add(2 * time.Second)
	for orch.GetVerificationState(ctx).TotalEvaluations < 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	state := orch.GetVerificationState(ctx)
	if state.TotalEvaluations != 1 || !state.IsLeader || state.LeaderIdentity != "pod-a" {
		t.Fatalf("leader must reconcile on tick; got evals=%d leader=%v holder=%q",
			state.TotalEvaluations, state.IsLeader, state.LeaderIdentity)
	}

	// Step down and wait for explicit follower tick checks before asserting state.
	elector.leader.Store(false)
	elector.holder.Store("pod-b")
	ticks <- time.Now()
	waitForSignal(t, elector.checkedCh, "stepped-down tick 1 check")
	ticks <- time.Now()
	waitForSignal(t, elector.checkedCh, "stepped-down tick 2 check")

	state = orch.GetVerificationState(ctx)
	if state.TotalEvaluations != 1 || state.IsLeader || state.LeaderIdentity != "pod-b" {
		t.Fatalf("stepped-down follower must stop reconciling; got evals=%d leader=%v holder=%q",
			state.TotalEvaluations, state.IsLeader, state.LeaderIdentity)
	}

	ctrl.Stop()
	waitForSignal(t, elector.exitedCh, "elector exit on Stop")
}

func TestReconciliationController_EarlyTickCloseCancelsElector(t *testing.T) {
	orch := NewAutoscalerOrchestrator("m", noopDiscovery{}, noopMetrics{}, NewNoOpAutoscalerPolicy(), noopOscar{})
	ctrl := NewReconciliationController(orch, 10*time.Millisecond)
	elector := newFakeElector("pod-a", true)
	ctrl.SetLeaderElector(elector)

	ticks := make(chan time.Time)
	ctrl.tickCh = func(time.Duration) (<-chan time.Time, func()) {
		return ticks, func() {}
	}

	// Do NOT cancel parent ctx: closing ticks must still cancel runCtx before waiting on electorDone.
	ctrl.Start(context.Background())
	waitForSignal(t, elector.ranCh, "elector.Run start")
	close(ticks)

	waitForSignal(t, elector.exitedCh, "elector exit after early tickCh close")
	ctrl.Stop()

	if st := orch.GetVerificationState(context.Background()); st.ControllerRunning {
		t.Fatal("expected ControllerRunning=false after early tickCh close")
	}

	// Controller must be cleanly restartable after loop exits on closed tickCh.
	ticks2 := make(chan time.Time)
	elector2 := newFakeElector("pod-a", true)
	ctrl.SetLeaderElector(elector2)
	ctrl.tickCh = func(time.Duration) (<-chan time.Time, func()) {
		return ticks2, func() {}
	}
	ctrl.Start(context.Background())
	waitForSignal(t, elector2.ranCh, "restarted elector.Run start")
	ctrl.Stop()
	waitForSignal(t, elector2.exitedCh, "restarted elector exit")
}

func TestReconciliationController_ConcurrentStartAndStop(t *testing.T) {
	orch := NewAutoscalerOrchestrator("m", noopDiscovery{}, noopMetrics{}, NewNoOpAutoscalerPolicy(), noopOscar{})
	ctrl := NewReconciliationController(orch, 10*time.Millisecond)
	elector := newFakeElector("pod-a", false)
	ctrl.SetLeaderElector(elector)
	ctrl.tickCh = func(time.Duration) (<-chan time.Time, func()) {
		return make(chan time.Time), func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			ctrl.Start(ctx)
		}()
		go func() {
			defer wg.Done()
			ctrl.Stop()
		}()
	}
	wg.Wait()
	ctrl.Stop()

	if st := orch.GetVerificationState(context.Background()); st.ControllerRunning {
		t.Fatal("expected ControllerRunning=false after final Stop()")
	}
}
