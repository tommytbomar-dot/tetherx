package proto

import (
	"context"
	"errors"
	"math"
	"sync"
)

// ErrCreditWindowClosed is returned by Acquire after Close is called on a CreditWindow.
var ErrCreditWindowClosed = errors.New("credit window closed")

// CreditWindow tracks per-stream TX v1 flow-control credits without head-of-line blocking
// across independent streams.
type CreditWindow struct {
	mu     sync.Mutex
	avail  uint32
	closed bool
	notify chan struct{}
}

// NewCreditWindow creates a CreditWindow initialized with initial available bytes.
func NewCreditWindow(initial uint32) *CreditWindow {
	return &CreditWindow{
		avail:  initial,
		notify: make(chan struct{}),
	}
}

// Acquire blocks until n credit bytes are available, ctx is canceled, or the window is closed.
func (w *CreditWindow) Acquire(ctx context.Context, n uint32) error {
	if n == 0 {
		return nil
	}
	for {
		w.mu.Lock()
		if w.closed {
			w.mu.Unlock()
			return ErrCreditWindowClosed
		}
		if w.avail >= n {
			w.avail -= n
			w.mu.Unlock()
			return nil
		}
		ch := w.notify
		w.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

// TryAcquire consumes n credits immediately if available, returning false without blocking otherwise.
func (w *CreditWindow) TryAcquire(n uint32) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.avail < n {
		return false
	}
	w.avail -= n
	return true
}

// AcquireUpTo blocks while avail == 0, then consumes and returns min(maxDesired, avail) credits.
// This prevents partial-window stalls when remaining credits are smaller than the caller's write size.
func (w *CreditWindow) AcquireUpTo(ctx context.Context, maxDesired uint32) (uint32, error) {
	if maxDesired == 0 {
		return 0, nil
	}
	for {
		w.mu.Lock()
		if w.closed {
			w.mu.Unlock()
			return 0, ErrCreditWindowClosed
		}
		if w.avail > 0 {
			grant := maxDesired
			if w.avail < grant {
				grant = w.avail
			}
			w.avail -= grant
			w.mu.Unlock()
			return grant, nil
		}
		ch := w.notify
		w.mu.Unlock()

		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-ch:
		}
	}
}

// Add replenishes delta credits and wakes any blocked Acquire callers.
func (w *CreditWindow) Add(delta uint32) {
	if delta == 0 {
		return
	}
	w.mu.Lock()
	if !w.closed {
		if math.MaxUint32-w.avail < delta {
			w.avail = math.MaxUint32
		} else {
			w.avail += delta
		}
		close(w.notify)
		w.notify = make(chan struct{})
	}
	w.mu.Unlock()
}

// Available returns the current available credit count.
func (w *CreditWindow) Available() uint32 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.avail
}

// Close unblocks any waiting Acquire callers with ErrCreditWindowClosed.
func (w *CreditWindow) Close() {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.notify)
	}
	w.mu.Unlock()
}

// TryAcquireUpTo is the non-blocking form of AcquireUpTo: it returns false
// when the window is closed or has no credit, leaving the caller to block.
func (w *CreditWindow) TryAcquireUpTo(maxDesired uint32) (uint32, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.avail == 0 || maxDesired == 0 {
		return 0, false
	}
	grant := maxDesired
	if w.avail < grant {
		grant = w.avail
	}
	w.avail -= grant
	return grant, true
}
