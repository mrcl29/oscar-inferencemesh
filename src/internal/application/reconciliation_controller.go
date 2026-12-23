package application

import (
	"context"
	"sync"
	"time"
)

const defaultReconcileInterval = 10 * time.Second

// ReconciliationController drives AutoscalerOrchestrator.ReconcileOnce on a bounded
// interval independently of HTTP traffic, with clean context cancellation.
type ReconciliationController struct {
	orchestrator *AutoscalerOrchestrator
	interval     time.Duration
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
	c.started = true
	c.cancel = cancel
	c.done = done
	c.mu.Unlock()

	c.orchestrator.SetControllerRunning(true)

	go func() {
		defer close(done)
		defer c.orchestrator.SetControllerRunning(false)

		ch, stop := c.tickCh(c.interval)
		defer stop()

		// Run one initial reconciliation immediately so status is populated without waiting for /verify.
		if runCtx.Err() == nil {
			c.orchestrator.ReconcileOnce(runCtx)
		}

		for {
			select {
			case <-runCtx.Done():
				return
			case _, ok := <-ch:
				if !ok {
					return
				}
				if runCtx.Err() != nil {
					return
				}
				c.orchestrator.ReconcileOnce(runCtx)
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
	c.started = false
	c.cancel = nil
	c.done = nil
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}
