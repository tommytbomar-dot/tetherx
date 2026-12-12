package uplink

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	dl := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(dl) {
			t.Fatal("condition not met")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestGateClosedFailsFast(t *testing.T) {
	g := NewGate(0, 0)
	if err := g.Wait(context.Background(), func() bool { return false }); !errors.Is(err, ErrNoUplink) {
		t.Fatalf("closed gate: err=%v, want ErrNoUplink", err)
	}
	var nilGate *Gate
	if err := nilGate.Wait(context.Background(), func() bool { return true }); err != nil {
		t.Fatalf("nil gate with uplink: %v", err)
	}
}

func TestGateWaiterProceedsWhenUplinkReturns(t *testing.T) {
	g := NewGate(4, 5*time.Second)
	g.SetOpen(true)
	var up atomic.Bool
	done := make(chan error, 1)
	go func() { done <- g.Wait(context.Background(), up.Load) }()
	waitFor(t, func() bool { return g.Waiters() == 1 })
	start := time.Now()
	up.Store(true)
	g.Notify()
	if err := <-done; err != nil {
		t.Fatalf("waiter: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("waiter did not proceed promptly")
	}
	if g.Waiters() != 0 {
		t.Fatalf("waiters=%d after return", g.Waiters())
	}
}

func TestGateCapAndTimeoutAndClose(t *testing.T) {
	g := NewGate(2, 50*time.Millisecond)
	g.SetOpen(true)
	never := func() bool { return false }
	errs := make(chan error, 2)
	g.SetLimits(2, 5*time.Second)
	for range 2 {
		go func() { errs <- g.Wait(context.Background(), never) }()
	}
	waitFor(t, func() bool { return g.Waiters() == 2 })
	if err := g.Wait(context.Background(), never); !errors.Is(err, ErrBusy) {
		t.Fatalf("over cap: err=%v, want ErrBusy", err)
	}
	g.SetOpen(false) // hold expired: waiters fail now
	for range 2 {
		if err := <-errs; !errors.Is(err, ErrNoUplink) {
			t.Fatalf("after close: err=%v", err)
		}
	}

	g.SetLimits(2, 30*time.Millisecond)
	g.SetOpen(true)
	start := time.Now()
	if err := g.Wait(context.Background(), never); !errors.Is(err, ErrNoUplink) || time.Since(start) < 25*time.Millisecond {
		t.Fatalf("timeout: err=%v after %s", err, time.Since(start))
	}
}
