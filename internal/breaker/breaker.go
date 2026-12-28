// Package breaker implements a small circuit breaker used to make sure a
// dead or unreachable remote (S3 endpoint, or in "client" mode the proxy's
// HTTP endpoint) can never stall a `go build` indefinitely.
package breaker

import (
	"sync"
	"time"
)

// Breaker trips open after MaxConsecutiveErrors consecutive failures
// recorded via RecordFailure, without an intervening RecordSuccess. While
// open, Allow returns false for Cooldown, after which a single trial call
// is let through (half-open); success closes the breaker, failure reopens
// it for another Cooldown period.
type Breaker struct {
	maxConsecutiveErrors int
	cooldown             time.Duration

	mu            sync.Mutex
	consecutive   int
	open          bool
	openedAt      time.Time
	halfOpenTrial bool
}

// New creates a Breaker that trips after maxConsecutiveErrors consecutive
// failures and stays open for cooldown before allowing a half-open trial
// call through again. maxConsecutiveErrors <= 0 disables tripping
// (Allow always returns true).
func New(maxConsecutiveErrors int, cooldown time.Duration) *Breaker {
	if cooldown <= 0 {
		cooldown = 30 * time.Second
	}
	return &Breaker{
		maxConsecutiveErrors: maxConsecutiveErrors,
		cooldown:             cooldown,
	}
}

// Allow reports whether a call should be attempted. When it returns false,
// callers must treat the call as having failed without actually attempting
// it (a clean miss for Get, a no-op for Put).
func (b *Breaker) Allow() bool {
	if b.maxConsecutiveErrors <= 0 {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.open {
		return true
	}
	if time.Since(b.openedAt) < b.cooldown {
		return false
	}
	if b.halfOpenTrial {
		// A trial call is already in flight; don't let a second one
		// through concurrently.
		return false
	}
	b.halfOpenTrial = true
	return true
}

// RecordSuccess resets the breaker to fully closed.
func (b *Breaker) RecordSuccess() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.consecutive = 0
	b.open = false
	b.halfOpenTrial = false
}

// RecordFailure records a failed call, tripping the breaker open once
// maxConsecutiveErrors consecutive failures have been recorded.
func (b *Breaker) RecordFailure() {
	if b.maxConsecutiveErrors <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.halfOpenTrial {
		// The trial call failed: stay open, restart the cooldown.
		b.halfOpenTrial = false
		b.open = true
		b.openedAt = time.Now()
		return
	}
	b.consecutive++
	if b.consecutive >= b.maxConsecutiveErrors {
		b.open = true
		b.openedAt = time.Now()
	}
}

// Tripped reports whether the breaker is currently open (including
// cooling down, i.e. not counting a currently in-flight half-open trial).
func (b *Breaker) Tripped() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.open && time.Since(b.openedAt) < b.cooldown
}
