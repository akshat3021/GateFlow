package gateway

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

type breakerState string

const (
	breakerClosed   breakerState = "closed"
	breakerOpen     breakerState = "open"
	breakerHalfOpen breakerState = "half_open"
)

type attemptResult uint8

const (
	attemptNeutral attemptResult = iota
	attemptSuccess
	attemptFailure
)

// A breaker is shared by every route and pool referring to the same named
// upstream. Generation checks ignore completions from an obsolete state.
type breaker struct {
	mu         sync.Mutex
	name       string
	log        *slog.Logger
	threshold  int
	cooldown   time.Duration
	clock      func() time.Time
	state      breakerState
	failures   int
	generation uint64
	retryAt    time.Time
}

func newBreaker(name string, cfg config.CircuitBreaker, log *slog.Logger) *breaker {
	return &breaker{
		name: name, log: log, threshold: cfg.FailureThreshold,
		cooldown: cfg.OpenTimeout.Duration, clock: time.Now, state: breakerClosed,
	}
}

func (b *breaker) available() bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state == breakerClosed || (b.state == breakerOpen && !b.clock().Before(b.retryAt))
}

// acquire is authoritative; available is only a selection hint. An expired
// open circuit admits exactly one trial, across all routes and pools.
func (b *breaker) acquire() (*breakerAttempt, bool) {
	if b == nil {
		return nil, true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case breakerOpen:
		if b.clock().Before(b.retryAt) {
			return nil, false
		}
		b.transition(breakerHalfOpen)
	case breakerHalfOpen:
		return nil, false
	}
	return &breakerAttempt{breaker: b, generation: b.generation}, true
}

func (b *breaker) transition(next breakerState) {
	b.state = next
	b.generation++
	b.failures = 0
	if next == breakerOpen {
		b.retryAt = b.clock().Add(b.cooldown)
	}
	if b.log != nil {
		b.log.Info("circuit breaker changed", "upstream", b.name, "state", string(next))
	}
}

// Each attempt belongs to a single handler. Proxy hooks resolve it before
// writing response headers; the deferred call handles cancellation and panic.
type breakerAttempt struct {
	breaker    *breaker
	generation uint64
	result     attemptResult
	finished   bool
}

func (a *breakerAttempt) finish() {
	if a == nil || a.finished {
		return
	}
	a.finished = true
	b := a.breaker
	b.mu.Lock()
	defer b.mu.Unlock()
	if a.generation != b.generation {
		return
	}
	if b.state == breakerHalfOpen {
		if a.result == attemptSuccess {
			b.transition(breakerClosed)
		} else {
			// Failure or an inconclusive canceled trial starts a fresh
			// cooldown. An inconclusive trial cannot prove recovery.
			b.transition(breakerOpen)
		}
		return
	}
	if b.state != breakerClosed {
		return
	}
	switch a.result {
	case attemptSuccess:
		b.failures = 0
	case attemptFailure:
		b.failures++
		if b.failures >= b.threshold {
			b.transition(breakerOpen)
		}
	}
}

type breakerAttemptKey struct{}

func observeAttempt(ctx context.Context, result attemptResult) {
	if a, ok := ctx.Value(breakerAttemptKey{}).(*breakerAttempt); ok && a != nil {
		a.result = result
		a.finish()
	}
}
