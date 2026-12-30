package application

import (
	"context"
	"sync"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

const (
	// defaultColdStartCooldown is the fallback backoff window between cold-start attempts.
	defaultColdStartCooldown = 30 * time.Second
	// defaultColdStartMaxRetries is the fallback consecutive failure threshold before surfacing lastErr.
	defaultColdStartMaxRetries = 3
)

// ColdStartCoordinator coalesces concurrent cold-start demand at 0 ready workers
// into a single provisioning action and suppresses duplicate scale-ups while
// capacity is provisioning or loading.
type ColdStartCoordinator struct {
	cooldown   time.Duration
	maxRetries int
	now        func() time.Time

	mu                  sync.Mutex
	inFlight            bool
	pending             bool
	lastAttemptAt       time.Time
	consecutiveFailures int
	lastErr             string
}

// NewColdStartCoordinator creates a ColdStartCoordinator with cooldown and retry bounds.
func NewColdStartCoordinator(cooldown time.Duration, maxRetries int) *ColdStartCoordinator {
	if cooldown < 0 {
		cooldown = defaultColdStartCooldown
	}
	if maxRetries <= 0 {
		maxRetries = defaultColdStartMaxRetries
	}
	return &ColdStartCoordinator{
		cooldown:   cooldown,
		maxRetries: maxRetries,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// Trigger requests a coalesced cold-start scale-up decision.
// Returns (true, err) when this caller executed applyFn, or (false, err) when suppressed.
func (c *ColdStartCoordinator) Trigger(
	ctx context.Context,
	serviceName string,
	desiredReplicas int,
	lifecycle domain.WorkerLifecycleSnapshot,
	applyFn func(context.Context, domain.ScalingDecision) error,
) (bool, error) {
	if desiredReplicas < 1 {
		desiredReplicas = 1
	}

	// Gate concurrent or repeated cold-start triggers: reset once ready, coalesce while
	// capacity is already pending or in flight, and suppress retries during cooldown.
	// Once consecutiveFailures reaches maxRetries, callers receive lastErr while cooled down.
	c.mu.Lock()
	now := c.now().UTC()
	if lifecycle.ReadyCount > 0 {
		c.resetLocked()
		c.mu.Unlock()
		return false, nil
	}
	if lifecycle.HasPendingCapacity() {
		c.pending = true
		c.mu.Unlock()
		return false, nil
	}
	if c.inFlight {
		c.mu.Unlock()
		return false, nil
	}
	if !c.lastAttemptAt.IsZero() && c.cooldown > 0 && now.Sub(c.lastAttemptAt) < c.cooldown {
		lastErr := c.lastErr
		c.mu.Unlock()
		// Note: c.consecutiveFailures is read outside c.mu here; preserved as-is to avoid logic changes.
		if lastErr != "" && c.consecutiveFailures >= c.maxRetries {
			return false, errString(lastErr)
		}
		return false, nil
	}
	// Note: unreachable duplicate guard retained as-is for comment-only scope.
	if c.consecutiveFailures >= c.maxRetries && !c.lastAttemptAt.IsZero() && c.cooldown > 0 && now.Sub(c.lastAttemptAt) < c.cooldown {
		lastErr := c.lastErr
		c.mu.Unlock()
		return false, errString(lastErr)
	}

	c.inFlight = true
	c.lastAttemptAt = now
	c.mu.Unlock()

	decision := domain.ScalingDecision{
		ServiceName:     serviceName,
		Action:          domain.ScalingActionScaleUp,
		CurrentReplicas: 0,
		DesiredReplicas: desiredReplicas,
		Reason:          "cold_start_demand",
		EvaluatedAt:     now,
	}
	err := applyFn(ctx, decision)

	c.mu.Lock()
	c.inFlight = false
	if err != nil {
		c.consecutiveFailures++
		c.lastErr = err.Error()
		c.pending = false
	} else {
		c.consecutiveFailures = 0
		c.lastErr = ""
		c.pending = true
	}
	c.mu.Unlock()

	return true, err
}

// MarkReady clears pending cold-start state and resets retry counters once a worker is Ready.
func (c *ColdStartCoordinator) MarkReady() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resetLocked()
}

// resetLocked clears pending, retry, error, and attempt-timestamp state; caller must hold c.mu.
func (c *ColdStartCoordinator) resetLocked() {
	c.pending = false
	c.consecutiveFailures = 0
	c.lastErr = ""
	c.lastAttemptAt = time.Time{}
}

// IsPending reports whether a cold-start provisioning request is currently in flight or awaiting readiness.
func (c *ColdStartCoordinator) IsPending() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inFlight || c.pending
}

// isInFlight reports whether an applyFn call is currently executing.
func (c *ColdStartCoordinator) isInFlight() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inFlight
}

// cloneEmpty returns a fresh coordinator sharing cooldown, maxRetries, and clock configuration.
func (c *ColdStartCoordinator) cloneEmpty() *ColdStartCoordinator {
	c.mu.Lock()
	cooldown := c.cooldown
	maxRetries := c.maxRetries
	nowFn := c.now
	c.mu.Unlock()
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &ColdStartCoordinator{
		cooldown:   cooldown,
		maxRetries: maxRetries,
		now:        nowFn,
	}
}

// LastError returns the most recent cold-start provisioning error, if any.
func (c *ColdStartCoordinator) LastError() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

// errString adapts a stored error message string to the error interface without allocating via errors.New.
type errString string

// Error returns the underlying error message string.
func (e errString) Error() string { return string(e) }
