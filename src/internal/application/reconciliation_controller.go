package application

import (
	"context"
	"sync"
	"time"
)

// defaultReconcileInterval is used when NewReconciliationController receives a non-positive interval.
const defaultReconcileInterval = 10 * time.Second

// LeaderElector coordinates active-passive leadership for background reconciliation.
type LeaderElector interface {
	IsLeader() bool
	Identity() string
	Run(ctx context.Context)
}

// leaderHolderReporter is an optional extension allowing diagnostics to report the
// current lease holder's identity even when this instance is a standby replica.
type leaderHolderReporter interface {
	HolderIdentity() string
}

// ReconciliationController drives AutoscalerOrchestrator.ReconcileOnce on a bounded
// interval independently of HTTP traffic, with clean context cancellation and optional
// leader election gating.
type ReconciliationController struct {
	orchestrator *AutoscalerOrchestrator
	interval     time.Duration
	elector      LeaderElector
	tickCh       func(time.Duration) (<-chan time.Time, func())

	mu      sync.Mutex
	started bool
	cancel  context.CancelFunc
	done    chan struct{}
}

// NewReconciliationController creates a controller that reconciles on the given interval.
func NewReconciliationController(orchestrator *AutoscalerOrchestrator, interval time.Duration) *ReconciliationController {
	if interval <= 0 {
		interval = defaultReconcileInterval
	}
	return &ReconciliationController{
		orchestrator: orchestrator,
		interval:     interval,
		tickCh: func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTicker(d)
			return t.C, t.Stop
		},
	}
}

// SetLeaderElector configures an optional leader elector that gates ReconcileOnce.
// Must be called before Start.
func (c *ReconciliationController) SetLeaderElector(elector LeaderElector) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.elector = elector
}

// currentLeaderIdentity returns the known lease holder identity from elector,
// falling back to elector.Identity when this instance holds leadership.
func (c *ReconciliationController) currentLeaderIdentity(elector LeaderElector, isLeader bool) string {
	if elector == nil {
		return ""
	}
	if hr, ok := elector.(leaderHolderReporter); ok {
		if holder := hr.HolderIdentity(); holder != "" {
			return holder
		}
	}
	if isLeader {
		return elector.Identity()
	}
	return ""
}

// Start launches the autonomous reconciliation goroutine. Repeated calls are no-ops.
func (c *ReconciliationController) Start(ctx context.Context) {
	if c == nil || c.orchestrator == nil {
		return
	}
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	elector := c.elector
	c.started = true
	c.cancel = cancel
	c.done = done
	c.mu.Unlock()

	c.orchestrator.SetControllerRunning(true)

	var electorDone chan struct{}
	if elector != nil {
		electorDone = make(chan struct{})
		isLeader := elector.IsLeader()
		c.orchestrator.SetLeadershipState(true, isLeader, c.currentLeaderIdentity(elector, isLeader))
		go func() {
			defer close(electorDone)
			elector.Run(runCtx)
		}()
	} else {
		c.orchestrator.SetLeadershipState(false, true, "")
	}

	go func() {
		defer close(done)
		defer func() {
			c.mu.Lock()
			if c.done == done {
				c.started = false
				c.cancel = nil
				c.done = nil
			}
			c.mu.Unlock()
		}()
		defer c.orchestrator.SetControllerRunning(false)
		// Wait for the elector goroutine to exit before closing done so that Stop()
		// does not return while lease release or shutdown cleanup is still in flight.
		defer func() {
			if electorDone != nil {
				<-electorDone
			}
		}()
		// Registered after waiting on electorDone so LIFO cancels runCtx first,
		// preventing deadlock if tickCh closes before the parent context is canceled.
		defer cancel()

		ch, stop := c.tickCh(c.interval)
		defer stop()

		reconcileIfLeader := func() {
			if runCtx.Err() != nil {
				return
			}
			isLeader := elector == nil || elector.IsLeader()
			if elector != nil {
				c.orchestrator.SetLeadershipState(true, isLeader, c.currentLeaderIdentity(elector, isLeader))
			}
			if !isLeader {
				return
			}
			c.orchestrator.ReconcileOnce(runCtx)
		}

		// Run one initial reconciliation immediately when running standalone or already leading.
		reconcileIfLeader()

		for {
			select {
			case <-runCtx.Done():
				return
			case _, ok := <-ch:
				if !ok {
					return
				}
				reconcileIfLeader()
			}
		}
	}()
}

// Stop cancels the background loop and waits for it to exit cleanly.
func (c *ReconciliationController) Stop() {
	if c == nil {
		return
	}
	c.mu.Lock()
	cancel := c.cancel
	done := c.done
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}
