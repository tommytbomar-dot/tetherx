package failover

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/health"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type fakeBackend struct {
	name    string
	iface   string
	upErr   error
	ups     int
	downs   int
	planErr error
}

func (b *fakeBackend) Name() string { return b.name }
func (b *fakeBackend) Plan(context.Context) ([]string, error) {
	return []string{"do " + b.name}, b.planErr
}
func (b *fakeBackend) Up(context.Context) (string, error) {
	b.ups++
	return b.iface, b.upErr
}
func (b *fakeBackend) Down(context.Context) error { b.downs++; return nil }

type fakeProber struct {
	bad   map[string]bool // iface -> failing
	calls []string
}

func (p *fakeProber) Probe(_ context.Context, iface string) error {
	p.calls = append(p.calls, iface)
	if p.bad[iface] {
		return errors.New("timeout")
	}
	return nil
}

type rig struct {
	m         *Manager
	clk       *fakeClock
	up        bool
	usbSerial string // phone whose USB link carries the TetherX session
	offline   bool
	enabled   bool
	grace     time.Duration
	backends  []Backend
	prober    *fakeProber
}

func newRig(backends ...Backend) *rig {
	r := &rig{clk: &fakeClock{t: time.Unix(1_700_000_000, 0)}, offline: true, enabled: true, grace: 90 * time.Second,
		backends: backends, prober: &fakeProber{bad: map[string]bool{}}}
	r.m = New(Options{
		Settings: func() Settings {
			return Settings{Enabled: r.enabled, Grace: r.grace, RecoverAfter: 15 * time.Second}
		},
		Backends:         func() []Backend { return r.backends },
		Prober:           r.prober,
		TetherXUp:        func() bool { return r.up },
		TetherXUSBSerial: func() string { return r.usbSerial },
		Offline:          func() bool { return r.offline },
		Now:              r.clk.Now,
		Sleep:            func(context.Context, time.Duration) error { return nil },
	})
	return r
}

// run advances the clock in 1 s steps, stepping the manager each time.
func (r *rig) run(d time.Duration) {
	for i := time.Duration(0); i < d; i += time.Second {
		r.clk.Add(time.Second)
		r.m.Step(context.Background())
	}
}

func findWarning(id string) (health.Warning, bool) {
	for _, w := range health.List() {
		if w.ID == id {
			return w, true
		}
	}
	return health.Warning{}, false
}

func TestHoldDownExpiryFailsOverInOrder(t *testing.T) {
	usb := &fakeBackend{name: "usb-tether", iface: "enx1", upErr: errors.New("no phone")}
	ex := &fakeBackend{name: "existing", iface: "eth0"}
	r := newRig(usb, ex)
	r.run(89 * time.Second) // within grace: nothing
	if st := r.m.Status(); st.State != StateIdle || usb.ups != 0 {
		t.Fatalf("before grace: %+v ups=%d", st, usb.ups)
	}
	r.run(2 * time.Second)
	st := r.m.Status()
	if st.State != StateActive || st.Backend != "existing" || st.Iface != "eth0" {
		t.Fatalf("want active on existing/eth0, got %+v", st)
	}
	if usb.ups != 1 || usb.downs != 1 {
		t.Fatalf("failed usb backend must be undone: ups=%d downs=%d", usb.ups, usb.downs)
	}
	if w, ok := findWarning(HealthID); !ok || w.Level != health.Warn {
		t.Fatalf("want warn health, got %+v %v", w, ok)
	}
	if !r.m.Engaged() {
		t.Fatal("engaged while active")
	}
}

func TestNoFailoverWhileGatewayHeldOrDisabled(t *testing.T) {
	ex := &fakeBackend{name: "existing", iface: "eth0"}
	r := newRig(ex)
	r.offline = false // hold-down still holding the gateway
	r.run(120 * time.Second)
	if ex.ups != 0 {
		t.Fatal("must not fail over while the gateway hold is in progress")
	}
	r.offline, r.enabled = true, false
	r.run(10 * time.Second)
	if ex.ups != 0 {
		t.Fatal("must not fail over when disabled")
	}
}

func TestRecoveryAfterTetherXHealthy15s(t *testing.T) {
	ex := &fakeBackend{name: "existing", iface: "eth0"}
	r := newRig(ex)
	r.run(91 * time.Second)
	if r.m.Status().State != StateActive {
		t.Fatal("not active")
	}
	r.up = true
	r.run(14 * time.Second)
	if r.m.Status().State != StateActive || ex.downs != 0 {
		t.Fatalf("restored too early: %+v", r.m.Status())
	}
	r.run(2 * time.Second)
	st := r.m.Status()
	if st.State != StateIdle || ex.downs != 1 || st.Backend != "" {
		t.Fatalf("want idle after 15 s healthy, got %+v downs=%d", st, ex.downs)
	}
	if _, ok := findWarning(HealthID); ok {
		t.Fatal("health warning should clear on restore")
	}
}

func TestTetherXFlapDampsRecovery(t *testing.T) {
	ex := &fakeBackend{name: "existing", iface: "eth0"}
	r := newRig(ex)
	r.run(91 * time.Second)
	// TetherX blips up for 10 s then down: a flap; recover window doubles to 30 s.
	r.up = true
	r.run(10 * time.Second)
	r.up = false
	r.run(time.Second)
	if st := r.m.Status(); st.State != StateActive || st.Flaps != 1 {
		t.Fatalf("want active with 1 flap, got %+v", st)
	}
	r.up = true
	r.run(20 * time.Second)
	if r.m.Status().State != StateActive {
		t.Fatal("flap damping: must wait 30 s, restored after 20 s")
	}
	r.run(11 * time.Second)
	if r.m.Status().State != StateIdle || ex.downs != 1 {
		t.Fatalf("want restore after damped window, got %+v", r.m.Status())
	}
}

func TestActiveBackendDiesMovesToNext(t *testing.T) {
	usb := &fakeBackend{name: "usb-tether", iface: "enx1"}
	ex := &fakeBackend{name: "existing", iface: "eth0"}
	r := newRig(usb, ex)
	r.run(91 * time.Second)
	if r.m.Status().Backend != "usb-tether" {
		t.Fatalf("want usb-tether first, got %+v", r.m.Status())
	}
	r.prober.bad["enx1"] = true
	r.run(20 * time.Second) // probes every 10 s: 2 failures, not yet down (DownAfter=3)
	if r.m.Status().Backend != "usb-tether" {
		t.Fatalf("one or two failed probes must not switch: %+v", r.m.Status())
	}
	r.run(10 * time.Second)
	st := r.m.Status()
	if st.Backend != "existing" || st.State != StateActive || usb.downs != 1 {
		t.Fatalf("want move to existing after 3 failures, got %+v usbDowns=%d", st, usb.downs)
	}
}

func TestAllBackendsFailBacksOff(t *testing.T) {
	usb := &fakeBackend{name: "usb-tether", upErr: errors.New("no phone")}
	ex := &fakeBackend{name: "existing", iface: "eth0"}
	r := newRig(usb, ex)
	r.prober.bad["eth0"] = true
	r.run(90 * time.Second) // first attempt exactly at the 90 s grace
	st := r.m.Status()
	if st.State != StateIdle || !strings.Contains(st.LastError, "no phone") || st.NextTry.IsZero() {
		t.Fatalf("want idle with error and next try, got %+v", st)
	}
	if ex.downs != 1 {
		t.Fatal("existing that fails probe must be undone")
	}
	if w, ok := findWarning(HealthID); !ok || w.Level != health.Crit {
		t.Fatalf("want crit warning, got %+v", w)
	}
	r.run(29 * time.Second)
	if usb.ups != 1 {
		t.Fatalf("retried before 30 s backoff: ups=%d", usb.ups)
	}
	r.run(2 * time.Second)
	if usb.ups != 2 {
		t.Fatalf("want retry after 30 s, ups=%d", usb.ups)
	}
	r.run(58 * time.Second)
	if usb.ups != 2 {
		t.Fatal("second backoff must be 60 s")
	}
	r.run(2 * time.Second)
	if usb.ups != 3 {
		t.Fatalf("want third try after 60 s, ups=%d", usb.ups)
	}
	// TetherX returns: backoff resets, warning clears.
	r.up = true
	r.run(time.Second)
	if _, ok := findWarning(HealthID); ok {
		t.Fatal("warning must clear when TetherX is back")
	}
}

func TestDisableWhileActiveRestores(t *testing.T) {
	ex := &fakeBackend{name: "existing", iface: "eth0"}
	r := newRig(ex)
	r.run(91 * time.Second)
	r.enabled = false
	r.run(time.Second)
	if r.m.Status().State != StateIdle || ex.downs != 1 {
		t.Fatalf("disable must restore: %+v", r.m.Status())
	}
}

func TestShutdownRestores(t *testing.T) {
	ex := &fakeBackend{name: "existing", iface: "eth0"}
	r := newRig(ex)
	r.run(91 * time.Second)
	r.m.Shutdown(context.Background())
	if ex.downs != 1 || r.m.Engaged() {
		t.Fatal("shutdown must undo the backup")
	}
}

func TestPlanIsDryRun(t *testing.T) {
	usb := &fakeBackend{name: "usb-tether", planErr: errors.New("no phone")}
	ex := &fakeBackend{name: "existing"}
	r := newRig(usb, ex)
	plan := r.m.Plan(context.Background())
	if len(plan) != 2 || plan[0].Usable || plan[0].Error != "no phone" || !plan[1].Usable {
		t.Fatalf("plan: %+v", plan)
	}
	if usb.ups+ex.ups+usb.downs+ex.downs != 0 {
		t.Fatal("plan must not run anything")
	}
}

func TestRunStopsAndRestores(t *testing.T) {
	ex := &fakeBackend{name: "existing", iface: "eth0"}
	r := newRig(ex)
	r.clk.Add(time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.m.Run(ctx); close(done) }()
	r.m.Notify()
	deadline := time.Now().Add(3 * time.Second)
	for r.m.Status().State != StateActive && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_ = r.m.Status()
	cancel()
	<-done
	if r.m.Engaged() {
		t.Fatal("Run exit must restore")
	}
}

// usbFake is a usb-tether-like backup: Down re-enumerates phone serial's USB
// gadget, which drops adb on that phone.
type usbFake struct {
	fakeBackend
	serial   string
	shadowed bool
	onDown   func()
}

func (b *usbFake) DownDropsUSB() string { return b.serial }
func (b *usbFake) Shadowed() bool       { return b.shadowed }
func (b *usbFake) Down(context.Context) error {
	b.downs++
	if b.onDown != nil {
		b.onDown()
	}
	return nil
}

// usbRecovered fails over to usb on phone R5CX, then TetherX comes back over
// that same phone's adb link and stays healthy past the recover window.
func usbRecovered(t *testing.T, usb *usbFake) *rig {
	t.Helper()
	r := newRig(usb)
	r.run(91 * time.Second)
	if st := r.m.Status(); st.State != StateActive || st.Backend != "usb-tether" {
		t.Fatalf("want active on usb-tether, got %+v", st)
	}
	r.up, r.usbSerial = true, "R5CX"
	// Restoring the phone's USB mode re-enumerates the gadget: adb, and the
	// TetherX session on it, drop.
	usb.onDown = func() { r.up, r.usbSerial = false, "" }
	r.run(16 * time.Second)
	return r
}

// The bug: restoring the USB mode killed the TetherX session that had just
// been counted healthy, so failover fired again and again.
func TestRecoveryKeepsUSBTetherWhileTetherXRunsOnThatPhone(t *testing.T) {
	usb := &usbFake{fakeBackend: fakeBackend{name: "usb-tether", iface: "enx1"}, serial: "R5CX", shadowed: true}
	r := usbRecovered(t, usb)
	st := r.m.Status()
	if st.State != StateIdle || st.Kept != "usb-tether" || st.Backend != "" || usb.downs != 0 || r.m.Engaged() {
		t.Fatalf("want idle with usb-tether kept (not restored), got %+v downs=%d engaged=%v", st, usb.downs, r.m.Engaged())
	}
	if _, ok := findWarning(HealthID); ok {
		t.Fatal("health warning should clear: TetherX carries the traffic")
	}
	r.run(10 * time.Minute)
	if usb.ups != 1 || usb.downs != 0 || r.m.Status().Failovers != 1 {
		t.Fatalf("no new failover while TetherX is healthy: ups=%d downs=%d %+v", usb.ups, usb.downs, r.m.Status())
	}
	// TetherX moves to Wi-Fi: restoring the USB mode can no longer hurt it.
	usb.onDown = nil
	r.usbSerial = ""
	r.run(time.Second)
	if st := r.m.Status(); usb.downs != 1 || st.Kept != "" || st.State != StateIdle {
		t.Fatalf("want the kept backup undone once safe, downs=%d %+v", usb.downs, st)
	}
}

// Same phone, but TetherX's route does not outrank the tether interface (no
// TUN gateway): keeping it would route laptop traffic over native tethering,
// so it is restored, and the adb drop that causes must not re-fail-over.
func TestRestoreThatCutsTetherXSettlesBeforeFailingOver(t *testing.T) {
	usb := &usbFake{fakeBackend: fakeBackend{name: "usb-tether", iface: "enx1"}, serial: "R5CX"}
	r := newRig(usb)
	r.grace = 10 * time.Second
	r.run(11 * time.Second)
	r.up, r.usbSerial = true, "R5CX"
	usb.onDown = func() { r.up, r.usbSerial = false, "" }
	r.run(16 * time.Second)
	if st := r.m.Status(); st.State != StateIdle || st.Kept != "" || usb.downs != 1 {
		t.Fatalf("unshadowed backup must be restored: %+v downs=%d", st, usb.downs)
	}
	r.run(40 * time.Second) // session takes 40 s to come back: longer than the 10 s grace
	if usb.ups != 1 {
		t.Fatalf("our own restore re-triggered failover: ups=%d %+v", usb.ups, r.m.Status())
	}
	r.up = true
	r.run(5 * time.Second)
	r.up = false // a real outage later still fails over
	r.run(30 * time.Second)
	if usb.ups != 2 || r.m.Status().State != StateActive {
		t.Fatalf("want failover after a real outage, ups=%d %+v", usb.ups, r.m.Status())
	}
}

func TestFailoverReusesKeptBackup(t *testing.T) {
	usb := &usbFake{fakeBackend: fakeBackend{name: "usb-tether", iface: "enx1"}, serial: "R5CX", shadowed: true}
	r := usbRecovered(t, usb)
	fresh := &usbFake{fakeBackend: fakeBackend{name: "usb-tether", iface: "enx1"}, serial: "R5CX"}
	ex := &fakeBackend{name: "existing", iface: "eth0"}
	r.backends = []Backend{fresh, ex} // the daemon builds new backends every time
	usb.onDown = nil
	r.up, r.usbSerial = false, "" // TetherX app dies for real
	r.run(91 * time.Second)
	st := r.m.Status()
	if st.State != StateActive || st.Backend != "usb-tether" || st.Kept != "" {
		t.Fatalf("want active on the kept usb-tether, got %+v", st)
	}
	if usb.ups != 2 || fresh.ups != 0 || usb.downs != 0 {
		t.Fatalf("kept instance (which remembers the phone's USB mode) must be reused: kept ups=%d downs=%d fresh ups=%d", usb.ups, usb.downs, fresh.ups)
	}
	r.up = true             // back over Wi-Fi: safe to restore normally
	r.run(31 * time.Second) // the keep counted as a flap: 30 s window
	if usb.downs != 1 || r.m.Status().State != StateIdle {
		t.Fatalf("want restore, downs=%d %+v", usb.downs, r.m.Status())
	}
}

func TestKeptBackupUndoneWhenOrderChangesOrDisabled(t *testing.T) {
	usb := &usbFake{fakeBackend: fakeBackend{name: "usb-tether", iface: "enx1"}, serial: "R5CX", shadowed: true}
	r := usbRecovered(t, usb)
	ex := &fakeBackend{name: "existing", iface: "eth0"}
	r.backends = []Backend{ex} // usb-tether removed from the order
	usb.onDown = nil
	r.up, r.usbSerial = false, ""
	r.run(91 * time.Second)
	if usb.downs != 1 || r.m.Status().Backend != "existing" {
		t.Fatalf("kept backup not in the order must be undone: downs=%d %+v", usb.downs, r.m.Status())
	}

	usb2 := &usbFake{fakeBackend: fakeBackend{name: "usb-tether", iface: "enx1"}, serial: "R5CX", shadowed: true}
	r = usbRecovered(t, usb2)
	usb2.onDown = nil
	r.enabled = false
	r.run(30 * time.Second)
	if usb2.downs != 0 {
		t.Fatal("turning failover off must not cut the TetherX session either")
	}
	r.up, r.usbSerial = false, ""
	r.run(91 * time.Second)
	if usb2.downs != 1 || r.m.Status().Kept != "" || usb2.ups != 1 {
		t.Fatalf("failover off and TetherX gone: kept backup must be undone, downs=%d ups=%d %+v", usb2.downs, usb2.ups, r.m.Status())
	}
}

func TestShutdownUndoesKeptBackup(t *testing.T) {
	usb := &usbFake{fakeBackend: fakeBackend{name: "usb-tether", iface: "enx1"}, serial: "R5CX", shadowed: true}
	r := usbRecovered(t, usb)
	usb.onDown = nil
	r.m.Shutdown(context.Background())
	if usb.downs != 1 || r.m.Status().Kept != "" {
		t.Fatalf("shutdown must restore the phone's USB mode: downs=%d", usb.downs)
	}
}
