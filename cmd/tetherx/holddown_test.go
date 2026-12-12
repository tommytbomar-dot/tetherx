package main

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/health"
	"github.com/tetherx/tetherx/internal/netmgr"
	"github.com/tetherx/tetherx/internal/netstack"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/transport"
	"github.com/tetherx/tetherx/internal/uplink"
)

// countingNetBackend counts gateway releases (DNS restores) on top of the fake backend.
type countingNetBackend struct {
	fakeNetMgrBackend
	mu       sync.Mutex
	restores int
}

func (c *countingNetBackend) RestoreDNS(s netmgr.DNSSnapshot) error {
	c.mu.Lock()
	c.restores++
	c.mu.Unlock()
	return c.fakeNetMgrBackend.RestoreDNS(s)
}

func (c *countingNetBackend) restoreCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.restores
}

type holdHarness struct {
	t    *testing.T
	d    *daemonRuntime
	mgr  *session.Manager
	nm   *netmgr.Manager
	fb   *countingNetBackend
	gate *uplink.Gate
}

func newHoldHarness(t *testing.T, holdSeconds int) *holdHarness {
	t.Helper()
	old := holdDownUnit
	holdDownUnit = 20 * time.Millisecond // 1 "second" = 20 ms
	t.Cleanup(func() { holdDownUnit = old; health.Clear(holdHealthID) })

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Network.HoldDownSeconds = holdSeconds
	cfg.Network.HoldWaitSeconds = 100 // 2 s
	mgr := session.NewManager(nil)
	fb := &countingNetBackend{fakeNetMgrBackend: fakeNetMgrBackend{defaultV4: &netmgr.RouteSpec{Family: 4, Dst: "0.0.0.0/0", Gateway: "192.168.1.1", LinkName: "wlan0"}}}
	nm := netmgr.New(filepath.Join(dir, "netstate.json"), fb)
	stackCfg, err := buildNetstackConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d := newDaemonRuntime(cfg, config.Paths{NetStateFile: filepath.Join(dir, "netstate.json")}, mgr, nil, nil, nm, nil, stackCfg, "")
	d.tunName = "tetherx0"
	gate := uplink.NewGate(uplink.DefaultMaxWaiters, holdWaitFor(cfg))
	d.hold.gate = gate
	mgr.SetOnChange(d.syncGateway)
	t.Cleanup(func() {
		d.gwMu.Lock()
		d.stopGatewayHoldLocked()
		d.gwMu.Unlock()
	})
	return &holdHarness{t: t, d: d, mgr: mgr, nm: nm, fb: fb, gate: gate}
}

func (h *holdHarness) phone(serial string, kind transport.Kind) *session.Session {
	h.t.Helper()
	c1, c2 := net.Pipe()
	h.t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
	s := session.New(&cliTestLink{Conn: c1, kind: kind, serial: serial}, session.Options{DeviceID: serial, Mode: "forward"})
	if err := h.mgr.Register(s); err != nil {
		h.t.Fatal(err)
	}
	return s
}

func (h *holdHarness) waiter() <-chan error {
	ch := make(chan error, 1)
	go func() {
		ch <- h.gate.Wait(context.Background(), func() bool { return h.mgr.PrimaryForward() != nil })
	}()
	waitFor(h.t, func() bool { return h.gate.Waiters() > 0 })
	return ch
}

func (h *holdHarness) logsContain(sub string) bool {
	for _, e := range h.d.recentLogs(0) {
		if strings.Contains(e.Message, sub) {
			return true
		}
	}
	return false
}

func holdWarning() (health.Warning, bool) {
	for _, w := range health.List() {
		if w.ID == holdHealthID {
			return w, true
		}
	}
	return health.Warning{}, false
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	dl := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(dl) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// A phone drop that comes back within the hold-down never touches routes/DNS, and a
// connection that arrived in the gap proceeds as soon as the phone is back.
func TestHoldDownDropAndReturnKeepsGateway(t *testing.T) {
	h := newHoldHarness(t, 50) // 1 s
	a := h.phone("PIXEL", transport.KindADB)
	if !h.nm.Active() || !h.gate.Open() {
		t.Fatalf("gateway active=%v gate open=%v after first phone", h.nm.Active(), h.gate.Open())
	}

	_ = a.Close()
	if !h.nm.Active() || h.fb.restoreCount() != 0 {
		t.Fatalf("gateway released on drop: active=%v restores=%d", h.nm.Active(), h.fb.restoreCount())
	}
	if w, ok := holdWarning(); !ok || w.Level != health.Warn || !strings.Contains(w.Title, "holding connections for") {
		t.Fatalf("hold warning = %+v ok=%v", w, ok)
	}
	if got := h.d.getTUNStatus().Reason; !strings.Contains(got, "holding") {
		t.Fatalf("TUN reason %q", got)
	}

	wait := h.waiter()
	h.phone("PIXEL", transport.KindADB) // same phone back
	select {
	case err := <-wait:
		if err != nil {
			t.Fatalf("waiter: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter did not proceed when the phone came back")
	}
	if _, ok := holdWarning(); ok {
		t.Fatal("hold warning not cleared")
	}
	time.Sleep(1200 * time.Millisecond) // past the original hold-down
	if !h.nm.Active() || h.fb.restoreCount() != 0 || h.logsContain("gateway disabled") {
		t.Fatalf("gateway toggled: active=%v restores=%d", h.nm.Active(), h.fb.restoreCount())
	}
	if h.d.getTUNStatus().Reason != "gateway active" {
		t.Fatalf("TUN reason %q", h.d.getTUNStatus().Reason)
	}
}

// No phone within the hold-down: waiters fail, host routes come back, crit warning.
func TestHoldDownExpiryRestoresRoutes(t *testing.T) {
	h := newHoldHarness(t, 5) // 100 ms
	a := h.phone("PIXEL", transport.KindADB)
	_ = a.Close()
	wait := h.waiter()
	select {
	case err := <-wait:
		if !errors.Is(err, uplink.ErrNoUplink) {
			t.Fatalf("waiter err=%v, want ErrNoUplink", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter not released at hold expiry")
	}
	waitFor(t, func() bool { return !h.nm.Active() })
	if h.fb.defaultV4 == nil || h.fb.defaultV4.LinkName != "wlan0" || h.fb.restoreCount() != 1 {
		t.Fatalf("host route not restored: %+v restores=%d", h.fb.defaultV4, h.fb.restoreCount())
	}
	if w, ok := holdWarning(); !ok || w.Level != health.Crit {
		t.Fatalf("want crit warning after expiry, got %+v ok=%v", w, ok)
	}
	if h.gate.Open() {
		t.Fatal("gate still open after expiry")
	}
	// Phone returns later: gateway back on, warning cleared.
	h.phone("PIXEL", transport.KindWireless)
	if !h.nm.Active() {
		t.Fatal("gateway not re-enabled")
	}
	if _, ok := holdWarning(); ok {
		t.Fatal("warning not cleared after phone returned")
	}
}

// USB -> Wi-Fi switch (adb detached, wifi session connects) and primary failover
// with two phones never toggle the gateway.
func TestHoldDownTransportSwitchNoToggle(t *testing.T) {
	h := newHoldHarness(t, 50)
	usb := h.phone("PIXEL", transport.KindADB)
	_ = usb.Close()                                     // adb device detached
	wifi := h.phone("tx-pixel", transport.KindWireless) // same second, over Wi-Fi
	if !h.nm.Active() || h.fb.restoreCount() != 0 {
		t.Fatalf("adb->wifi toggled gateway: active=%v restores=%d", h.nm.Active(), h.fb.restoreCount())
	}

	galaxy := h.phone("GALAXY", transport.KindADB)
	_ = wifi.Close() // primary fails over to the Galaxy
	if p := h.mgr.PrimaryForward(); p == nil || p.Serial() != "GALAXY" {
		t.Fatalf("primary = %v, want GALAXY", p)
	}
	if !h.nm.Active() || h.fb.restoreCount() != 0 {
		t.Fatal("failover toggled gateway")
	}
	if _, ok := holdWarning(); ok {
		t.Fatal("no hold expected while another phone is up")
	}
	_ = galaxy
	if h.logsContain("gateway disabled") {
		t.Fatal("gateway disabled during transport switch")
	}
}

// Explicit user disconnect and hold_down_seconds = 0 release the gateway at once.
func TestHoldDownUserDownAndDisabled(t *testing.T) {
	h := newHoldHarness(t, 50)
	h.phone("PIXEL", transport.KindADB)
	if err := h.d.downDevice(context.Background(), "PIXEL"); err != nil {
		t.Fatal(err)
	}
	if h.nm.Active() {
		t.Fatal("user down must release the gateway immediately")
	}
	if _, ok := holdWarning(); ok {
		t.Fatal("no warning expected after user down")
	}

	h0 := newHoldHarness(t, 0)
	s := h0.phone("PIXEL", transport.KindADB)
	_ = s.Close()
	if h0.nm.Active() || h0.gate.Open() {
		t.Fatal("hold_down_seconds=0 must keep the old immediate release")
	}
}

// Daemon shutdown cancels a pending hold.
func TestHoldDownStoppedOnCleanup(t *testing.T) {
	h := newHoldHarness(t, 50)
	stk, err := netstack.New(h.d.stackCfg, h.mgr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()
	h.d.stk = stk
	s := h.phone("PIXEL", transport.KindADB)
	_ = s.Close()
	h.d.cleanupTUNAndGateway()
	if h.nm.Active() || h.gate.Open() || h.d.hold.state != holdIdle {
		t.Fatal("cleanup left hold state behind")
	}
}
