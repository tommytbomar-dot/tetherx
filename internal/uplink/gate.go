// Package uplink holds new flows briefly while no phone is connected, so a short
// phone-link blip delays connections instead of failing them (make-before-break).
package uplink

import (
	"context"
	"errors"
	"sync"
	"time"
)

var (
	// ErrNoUplink: the gate is closed (no hold-down in effect) or the wait ran out.
	ErrNoUplink = errors.New("uplink: no phone connected")
	// ErrBusy: too many flows are already waiting; fail fast.
	ErrBusy = errors.New("uplink: too many connections waiting for a phone")
)

// Defaults for NewGate when given zero values.
const (
	DefaultMaxWaiters = 256
	DefaultMaxWait    = 15 * time.Second
)

// Gate is a bounded waiting room. While open, Wait blocks until ready() reports an
// uplink, the gate closes, maxWait passes, or ctx ends. The zero Gate is closed.
type Gate struct {
	mu         sync.Mutex
	open       bool
	wake       chan struct{}
	waiters    int
	maxWaiters int
	maxWait    time.Duration
}

// NewGate returns a closed gate with the given limits (0 = defaults).
func NewGate(maxWaiters int, maxWait time.Duration) *Gate {
	g := &Gate{wake: make(chan struct{})}
	g.SetLimits(maxWaiters, maxWait)
	return g
}

// SetLimits updates the waiter cap and per-wait bound (0 = defaults).
func (g *Gate) SetLimits(maxWaiters int, maxWait time.Duration) {
	if maxWaiters <= 0 {
		maxWaiters = DefaultMaxWaiters
	}
	if maxWait <= 0 {
		maxWait = DefaultMaxWait
	}
	g.mu.Lock()
	g.maxWaiters, g.maxWait = maxWaiters, maxWait
	g.mu.Unlock()
}

// SetOpen opens or closes the waiting room and wakes every waiter to re-check.
func (g *Gate) SetOpen(open bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.open = open
	g.broadcastLocked()
	g.mu.Unlock()
}

// Open reports whether flows may wait.
func (g *Gate) Open() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.open
}

// Waiters reports how many flows are waiting now.
func (g *Gate) Waiters() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.waiters
}

// Notify wakes all waiters so they re-check ready() (call when a phone appears).
func (g *Gate) Notify() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.broadcastLocked()
	g.mu.Unlock()
}

func (g *Gate) broadcastLocked() {
	if g.wake != nil {
		close(g.wake)
	}
	g.wake = make(chan struct{})
}

// Wait blocks until ready() is true (nil), or fails with ErrNoUplink (gate closed
// or maxWait passed), ErrBusy (cap reached) or ctx's error. A nil gate never waits.
func (g *Gate) Wait(ctx context.Context, ready func() bool) error {
	if ready() {
		return nil
	}
	if g == nil {
		return ErrNoUplink
	}
	g.mu.Lock()
	if !g.open {
		g.mu.Unlock()
		return ErrNoUplink
	}
	if g.waiters >= g.maxWaiters {
		g.mu.Unlock()
		return ErrBusy
	}
	g.waiters++
	wake := g.wake
	timer := time.NewTimer(g.maxWait)
	g.mu.Unlock()
	defer func() {
		timer.Stop()
		g.mu.Lock()
		g.waiters--
		g.mu.Unlock()
	}()

	for {
		if ready() {
			return nil
		}
		select {
		case <-wake:
			g.mu.Lock()
			open := g.open
			wake = g.wake
			g.mu.Unlock()
			if !open {
				if ready() {
					return nil
				}
				return ErrNoUplink
			}
		case <-timer.C:
			if ready() {
				return nil
			}
			return ErrNoUplink
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
