package main

import (
	"context"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/failover"
	"github.com/tetherx/tetherx/internal/transport"
)

type stubBackend struct{ ups, downs int }

func (b *stubBackend) Name() string                           { return "existing" }
func (b *stubBackend) Plan(context.Context) ([]string, error) { return nil, nil }
func (b *stubBackend) Up(context.Context) (string, error)     { b.ups++; return "eth0", nil }
func (b *stubBackend) Down(context.Context) error             { b.downs++; return nil }

type okProber struct{}

func (okProber) Probe(context.Context, string) error { return nil }

// While a backup is up, a TetherX phone that flaps must not re-arm the hold-down
// (that would keep routes on a dead tetherx0 for 90 s instead of the backup).
func TestHoldDownSkippedWhileFailoverEngaged(t *testing.T) {
	h := newHoldHarness(t, 50) // 1 s hold
	cfg := h.d.getConfig()
	cfg.Failover.Enabled = true
	h.d.cfgMu.Lock()
	h.d.cfg = cfg
	h.d.cfgMu.Unlock()

	b := &stubBackend{}
	m := failover.New(failover.Options{
		Settings:  func() failover.Settings { return failover.Settings{Enabled: true, Grace: 0} },
		Backends:  func() []failover.Backend { return []failover.Backend{b} },
		Prober:    okProber{},
		TetherXUp: func() bool { return h.mgr.PrimaryForward() != nil },
		Offline:   h.d.failoverOffline,
		Sleep:     func(context.Context, time.Duration) error { return nil },
	})
	h.d.failover.Store(m)

	// No phone, gateway never up: idle -> active on the backup.
	m.Step(context.Background())
	if !m.Engaged() || b.ups != 1 {
		t.Fatalf("want backup engaged, got %+v", m.Status())
	}
	// Phone comes back: gateway on tetherx0; then it drops again before recovery.
	a := h.phone("PIXEL", transport.KindADB)
	if !h.nm.Active() {
		t.Fatal("gateway should come up with the phone")
	}
	_ = a.Close()
	waitFor(t, func() bool { return !h.nm.Active() }) // released at once, no 1 s hold
	h.d.gwMu.Lock()
	st := h.d.hold.state
	h.d.gwMu.Unlock()
	if st != holdIdle {
		t.Fatalf("hold-down must be skipped while failover is engaged, state=%v", st)
	}
	if b.downs != 0 {
		t.Fatal("backup must stay up across the TetherX flap")
	}
}

// The failover manager must know when the healthy session rides a phone's USB
// link: restoring that phone's USB mode would cut it.
func TestFailoverTetherXUSBSerial(t *testing.T) {
	h := newHoldHarness(t, 50)
	if got := h.d.failoverTetherXUSBSerial(); got != "" {
		t.Fatalf("no phone: got %q", got)
	}
	a := h.phone("R5CX", transport.KindADB)
	if got := h.d.failoverTetherXUSBSerial(); got != "R5CX" {
		t.Fatalf("adb session: got %q", got)
	}
	_ = a.Close()
	waitFor(t, func() bool { return h.mgr.PrimaryForward() == nil })
	h.phone("R5CX", transport.KindWireless)
	if got := h.d.failoverTetherXUSBSerial(); got != "" {
		t.Fatalf("Wi-Fi session does not ride USB: got %q", got)
	}
}
