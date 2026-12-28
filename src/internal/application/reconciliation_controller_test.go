package application

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

type fakeElector struct {
	leader   atomic.Bool
	identity string
	holder   atomic.Value
	ran      atomic.Bool
}

func newFakeElector(identity string, initialLeader bool) *fakeElector {
	fe := &fakeElector{identity: identity}
	fe.leader.Store(initialLeader)
	if initialLeader {
		fe.holder.Store(identity)
	} else {
		fe.holder.Store("other-pod")
	}
	return fe
}

func (f *fakeElector) IsLeader() bool { return f.leader.Load() }
func (f *fakeElector) Identity() string { return f.identity }
func (f *fakeElector) HolderIdentity() string {
	v, _ := f.holder.Load().(string)
	return v
}
func (f *fakeElector) Run(ctx context.Context) {
	f.ran.Store(true)
	<-ctx.Done()
}

type noopDiscovery struct{}

func (noopDiscovery) ListEndpoints(context.Context, string) ([]domain.WorkerEndpoint, error) {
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
	orch := NewAutoscalerOrchestrator("m", noopDiscovery{}, noopMetrics{}, NewNoOpAutoscalerPolicy(), noopOscar{})
	ctrl := NewReconciliationController(orch, 5*time.Millisecond)
	elector := newFakeElector("pod-a", false)
	ctrl.SetLeaderElector(elector)

	ticks := make(chan time.Time)
	ctrl.tickCh = func(time.Duration) (<-chan time.Time, func()) {
		return ticks, func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctrl.Start(ctx)

	// Allow initial check to run while follower.
	time.Sleep(15 * time.Millisecond)
	if !elector.ran.Load() {
		t.Fatal("expected elector.Run to be started")
	}
	if state := orch.GetVerificationState(ctx); state.TotalEvaluations != 0 || state.IsLeader || state.LeaderIdentity != "other-pod" {
		t.Fatalf("follower must not reconcile; got evals=%d leader=%v holder=%q",
			state.TotalEvaluations, state.IsLeader, state.LeaderIdentity)
	}

	// Acquire leadership and send a tick.
	elector.leader.Store(true)
	elector.holder.Store("pod-a")
	ticks <- time.Now()
	time.Sleep(15 * time.Millisecond)

	state := orch.GetVerificationState(ctx)
	if state.TotalEvaluations != 1 || !state.IsLeader || state.LeaderIdentity != "pod-a" {
		t.Fatalf("leader must reconcile on tick; got evals=%d leader=%v holder=%q",
			state.TotalEvaluations, state.IsLeader, state.LeaderIdentity)
	}

	// Step down and send another tick: evaluations must stay frozen.
	elector.leader.Store(false)
	elector.holder.Store("pod-b")
	ticks <- time.Now()
	time.Sleep(15 * time.Millisecond)

	state = orch.GetVerificationState(ctx)
	if state.TotalEvaluations != 1 || state.IsLeader || state.LeaderIdentity != "pod-b" {
		t.Fatalf("stepped-down follower must stop reconciling; got evals=%d leader=%v holder=%q",
			state.TotalEvaluations, state.IsLeader, state.LeaderIdentity)
	}

	ctrl.Stop()
}
