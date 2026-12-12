package power

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/health"
)

type fakeLock struct{ inh *fakeInhibitor }

func (l *fakeLock) Close() error {
	l.inh.mu.Lock()
	l.inh.held--
	l.inh.mu.Unlock()
	return nil
}

type fakeInhibitor struct {
	mu    sync.Mutex
	held  int
	calls int
	fail  error
	what  string
	mode  string
}

func (f *fakeInhibitor) Inhibit(_ context.Context, what, _, _, mode string) (io.Closer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.fail != nil {
		return nil, f.fail
	}
	f.held++
	f.what, f.mode = what, mode
	return &fakeLock{inh: f}, nil
}

func (f *fakeInhibitor) state() (held, calls int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held, f.calls
}

type fakeBattery struct{ b Battery }

func (f *fakeBattery) Read(time.Time) (Battery, error) { return f.b, nil }

type rig struct {
	c        *Controller
	inh      *fakeInhibitor
	bat      *fakeBattery
	now      time.Time
	sessions int
	set      Settings
	resumed  int
}

func newRig() *rig {
	r := &rig{
		inh: &fakeInhibitor{},
		bat: &fakeBattery{b: Battery{Present: true, Percent: 80}},
		now: time.Date(2026, 12, 11, 23, 0, 0, 0, time.UTC),
		set: Settings{KeepAwake: true, BatteryFloorPct: 15},
	}
	r.c = New(Options{
		Settings:       func() Settings { return r.set },
		ActiveSessions: func() int { return r.sessions },
		OnResume:       func() { r.resumed++ },
		Inhibitor:      r.inh,
		Battery:        r.bat,
		Sleep:          nil,
		Now:            func() time.Time { return r.now },
		Hysteresis:     2 * time.Minute,
	})
	return r
}

func (r *rig) step(t *testing.T, advance time.Duration) Status {
	t.Helper()
	r.now = r.now.Add(advance)
	r.c.Step(context.Background())
	return r.c.Status()
}

func hasWarning(id string) (health.Warning, bool) {
	for _, w := range health.List() {
		if w.ID == id {
			return w, true
		}
	}
	return health.Warning{}, false
}

func TestHoldWhileSessionsAndHysteresis(t *testing.T) {
	r := newRig()
	if st := r.step(t, 0); st.Inhibiting {
		t.Fatal("inhibiting with no sessions")
	}
	r.sessions = 1
	st := r.step(t, time.Second)
	if !st.Inhibiting || r.inh.what != "sleep:idle" || r.inh.mode != "block" {
		t.Fatalf("want sleep:idle block lock, got %+v what=%q mode=%q", st, r.inh.what, r.inh.mode)
	}
	r.step(t, time.Minute) // still active: no second lock
	if held, calls := r.inh.state(); held != 1 || calls != 1 {
		t.Fatalf("held=%d calls=%d, want 1/1", held, calls)
	}
	r.sessions = 0
	if st := r.step(t, 90*time.Second); !st.Inhibiting {
		t.Fatal("released inside the hysteresis window")
	}
	r.sessions = 1 // brief reconnect blip: still the same lock
	r.step(t, 10*time.Second)
	r.sessions = 0
	r.step(t, time.Second)
	if st := r.step(t, 118*time.Second); !st.Inhibiting {
		t.Fatal("released before 2 min since the session last ended")
	}
	if st := r.step(t, 3*time.Second); st.Inhibiting {
		t.Fatal("still inhibiting after hysteresis")
	}
	if held, calls := r.inh.state(); held != 0 || calls != 1 {
		t.Fatalf("held=%d calls=%d, want 0/1", held, calls)
	}
}

func TestBatteryFloorReleasesAndRearms(t *testing.T) {
	r := newRig()
	r.sessions = 2
	r.bat.b = Battery{Present: true, OnBattery: true, Percent: 40, TimeLeft: 90 * time.Minute}
	if st := r.step(t, 0); !st.Inhibiting || !st.OnBattery || st.BatteryPct != 40 || st.TimeLeftSec != 5400 {
		t.Fatalf("status %+v", st)
	}
	if w, ok := hasWarning(HealthOnBattery); !ok || w.Level != health.Warn || w.Title != "Laptop is on battery (40%, about 1h30m left)" {
		t.Fatalf("on-battery warning %+v %v", w, ok)
	}
	r.bat.b.Percent = 15
	if st := r.step(t, time.Minute); st.Inhibiting {
		t.Fatal("still inhibiting at the battery floor")
	}
	if w, ok := hasWarning(HealthLowBattery); !ok || w.Level != health.Crit {
		t.Fatalf("low-battery warning %+v %v", w, ok)
	}
	if _, ok := hasWarning(HealthOnBattery); ok {
		t.Fatal("on-battery warning should give way to the low-battery one")
	}
	r.bat.b.Percent = 17 // inside the re-arm band: stay released
	if st := r.step(t, time.Minute); st.Inhibiting {
		t.Fatal("re-took the lock inside the re-arm band")
	}
	r.bat.b = Battery{Present: true, OnBattery: false, Charging: true, Percent: 17}
	if st := r.step(t, time.Minute); !st.Inhibiting {
		t.Fatal("did not re-take the lock once charging")
	}
	for _, id := range []string{HealthOnBattery, HealthLowBattery} {
		if _, ok := hasWarning(id); ok {
			t.Fatalf("%s still set on AC", id)
		}
	}
}

func TestKeepAwakeOffAndFailureWarnings(t *testing.T) {
	r := newRig()
	r.sessions = 1
	r.bat.b = Battery{Present: true, OnBattery: true, Percent: 60}
	r.set.KeepAwake = false
	if st := r.step(t, 0); st.Inhibiting {
		t.Fatal("inhibiting with keep_awake off")
	}
	if w, ok := hasWarning(HealthAutoSuspend); !ok || w.Fix != FixGnomeAutoSuspend {
		t.Fatalf("autosuspend warning %+v %v", w, ok)
	}
	r.set.KeepAwake = true
	r.inh.fail = errors.New("Interactive authentication required.")
	st := r.step(t, time.Second)
	if st.Inhibiting || st.InhibitError == "" {
		t.Fatalf("status %+v", st)
	}
	if w, ok := hasWarning(HealthInhibit); !ok || w.Level != health.Warn {
		t.Fatalf("inhibit warning %+v %v", w, ok)
	}
	// Backoff: no retry within 30 s, retry after.
	r.step(t, 10*time.Second)
	if _, calls := r.inh.state(); calls != 1 {
		t.Fatalf("retried during backoff: calls=%d", calls)
	}
	r.inh.fail = nil
	if st := r.step(t, 25*time.Second); !st.Inhibiting {
		t.Fatal("did not retry after backoff")
	}
	for _, id := range []string{HealthInhibit, HealthAutoSuspend} {
		if _, ok := hasWarning(id); ok {
			t.Fatalf("%s still set after success", id)
		}
	}
	r.c.shutdown()
	if held, _ := r.inh.state(); held != 0 {
		t.Fatal("shutdown kept the lock")
	}
}

func TestResumeDebounceAndKick(t *testing.T) {
	r := newRig()
	r.c.handleResume(r.now)
	r.c.handleResume(r.now.Add(5 * time.Second)) // clock-jump check seeing the same resume
	if r.resumed != 1 {
		t.Fatalf("OnResume called %d times, want 1", r.resumed)
	}
	r.c.handleResume(r.now.Add(10 * time.Minute))
	if st := r.step(t, 0); r.resumed != 2 || st.Resumes != 2 || st.LastResume == nil {
		t.Fatalf("resumed=%d status=%+v", r.resumed, st)
	}
}
