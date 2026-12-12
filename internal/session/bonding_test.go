package session

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/transport"
)

func newBondTestManager(t *testing.T) (*Manager, *Session, *Session) {
	t.Helper()
	mgr := NewManager(nil)
	l1a, l1b := newPipeLinkPair("bond-1", "bond-1")
	l2a, l2b := newPipeLinkPair("bond-2", "bond-2")
	t.Cleanup(func() {
		_ = l1a.Close()
		_ = l1b.Close()
		_ = l2a.Close()
		_ = l2b.Close()
	})
	s1 := New(l1a, Options{DeviceID: "bond-1", Mode: "forward", IPv4: netip.MustParseAddr("10.214.0.20")})
	s2 := New(l2a, Options{DeviceID: "bond-2", Mode: "forward", IPv4: netip.MustParseAddr("10.214.0.21")})
	if err := mgr.Register(s1); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Register(s2); err != nil {
		t.Fatal(err)
	}
	return mgr, s1, s2
}

func TestAcquireForwardBondingOffUsesPrimaryOnly(t *testing.T) {
	mgr, s1, _ := newBondTestManager(t)
	for range 4 {
		got, release := mgr.AcquireForward()
		if got != s1 {
			t.Fatalf("bonding off: got %v, want primary s1", got)
		}
		defer release()
	}
	// Skipping the primary must not fall back to another phone when bonding is off.
	if got, _ := mgr.AcquireForward("bond-1"); got != nil {
		t.Fatalf("bonding off with primary skipped: got %v, want nil", got.Serial())
	}
}

func TestAcquireForwardBondingSpreadsAndReleases(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	mgr.SetBonding(true)
	if !mgr.Bonding() {
		t.Fatal("Bonding() = false after SetBonding(true)")
	}

	counts := map[*Session]int{}
	var releases []func()
	for range 10 {
		got, release := mgr.AcquireForward()
		if got == nil {
			t.Fatal("AcquireForward returned nil with two phones")
		}
		counts[got]++
		releases = append(releases, release)
	}
	if counts[s1] != 5 || counts[s2] != 5 {
		t.Fatalf("want 5/5 spread, got s1=%d s2=%d", counts[s1], counts[s2])
	}
	if load := mgr.BondLoad(); load["bond-1"] != 5 || load["bond-2"] != 5 {
		t.Fatalf("BondLoad = %v, want 5/5", load)
	}

	// Release every connection on s1 (calling one release twice must not double count).
	for i, rel := range releases {
		if i%2 == 0 {
			rel()
			rel()
		}
	}
	load := mgr.BondLoad()
	if load["bond-1"]+load["bond-2"] != 5 {
		t.Fatalf("after releasing 5, BondLoad = %v, want 5 total", load)
	}
	// Skip lets a caller retry on the other phone; skipping both yields nil.
	if got, rel := mgr.AcquireForward("bond-1"); got != s2 {
		t.Fatalf("skip bond-1: got %v, want s2", got)
	} else {
		rel()
	}
	if got, _ := mgr.AcquireForward("bond-1", "bond-2"); got != nil {
		t.Fatalf("skip both: got %v, want nil", got.Serial())
	}
}

func TestAcquireForwardBondingIgnoresReverseOnlyPhones(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	mgr.SetBonding(true)
	if err := s2.UpdateMode("reverse"); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		got, rel := mgr.AcquireForward()
		if got != s1 {
			t.Fatalf("reverse-only phone picked: got %v", got.Serial())
		}
		defer rel()
	}
}

// setSpeed fakes a measured speed (bytes/s) for s: best recent peak and current rate.
func setSpeed(m *Manager, s *Session, peak, rate float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ls := m.speed[s]
	if ls == nil {
		ls = &linkSpeed{}
		m.speed[s] = ls
	}
	ls.peak, ls.rate = peak, rate
}

func countPicks(t *testing.T, m *Manager, n int) map[string]int {
	t.Helper()
	got := map[string]int{}
	for range n {
		s, rel := m.AcquireForward()
		if s == nil {
			t.Fatal("AcquireForward returned nil")
		}
		got[s.Serial()]++
		rel()
	}
	return got
}

func TestBondingSharesBySpeedAndIgnoresIdleConnections(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	mgr.SetBonding(true)

	// Many idle connections held on s1 must not push every new connection to s2.
	mgr.mu.Lock()
	mgr.load[s1] = 40
	mgr.mu.Unlock()

	// s1 twice as fast as s2, both idle: 2:1 split, interleaved (no long runs).
	setSpeed(mgr, s1, 12_000_000, 0)
	setSpeed(mgr, s2, 6_000_000, 0)
	if got := countPicks(t, mgr, 9); got["bond-1"] != 6 || got["bond-2"] != 3 {
		t.Fatalf("2:1 speeds: got %v, want bond-1=6 bond-2=3", got)
	}
	if sh := mgr.BondShares(); math.Abs(sh["bond-1"]-2.0/3) > 0.01 {
		t.Fatalf("BondShares = %v, want bond-1 ~0.67", sh)
	}

	// s1 now saturated by a big download: its spare speed is the floor, so s2 gets more.
	setSpeed(mgr, s1, 12_000_000, 12_000_000)
	if got := countPicks(t, mgr, 12); got["bond-2"] <= got["bond-1"] {
		t.Fatalf("busy s1 should get fewer new connections, got %v", got)
	}

	// A barely measured phone pair falls back to equal shares.
	setSpeed(mgr, s1, 1000, 0)
	setSpeed(mgr, s2, 0, 0)
	if got := countPicks(t, mgr, 10); got["bond-1"] != 5 || got["bond-2"] != 5 {
		t.Fatalf("unmeasured: got %v, want 5/5", got)
	}
}

func TestBondingSlowPhoneKeepsMinimumShare(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	mgr.SetBonding(true)
	setSpeed(mgr, s1, 100_000_000, 0)
	setSpeed(mgr, s2, 1_000_000, 0) // 1% as fast: floored to 25% weight
	got := countPicks(t, mgr, 100)
	if got["bond-2"] != 20 {
		t.Fatalf("slow phone share: got %v, want bond-2=20 of 100 (weight 0.25 vs 1)", got)
	}
}

func TestSampleRatesMeasuresAndDecays(t *testing.T) {
	mgr, s1, _ := newBondTestManager(t)
	t0 := time.Now()
	mgr.SampleRates(t0)
	s1.rxBytes.Add(5_000_000)
	mgr.SampleRates(t0.Add(time.Second))
	mgr.mu.RLock()
	ls := *mgr.speed[s1]
	mgr.mu.RUnlock()
	if math.Abs(ls.rate-5_000_000) > 1 || math.Abs(ls.peak-5_000_000) > 1 {
		t.Fatalf("after 5 MB in 1 s: rate=%v peak=%v, want 5e6", ls.rate, ls.peak)
	}
	// Idle for one half-life: rate 0, peak halves.
	mgr.SampleRates(t0.Add(time.Second + bondPeakHalfLife))
	mgr.mu.RLock()
	ls = *mgr.speed[s1]
	mgr.mu.RUnlock()
	if ls.rate != 0 || math.Abs(ls.peak-2_500_000) > 1 {
		t.Fatalf("after idle half-life: rate=%v peak=%v, want 0 / 2.5e6", ls.rate, ls.peak)
	}
}

// Two phones over Wi-Fi at once: each gets its own lease (the Galaxy's old USB-serial
// lease stays reserved and does not clash), and bonding spreads across both.
func TestBondingTwoWirelessPhonesOwnLeasesAndShare(t *testing.T) {
	leases, err := config.NewLeaseStore(filepath.Join(t.TempDir(), "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	usbV4, _, err := leases.Allocate("R5CY42PP8GB") // Galaxy, earlier over USB
	if err != nil {
		t.Fatal(err)
	}
	pixV4, _, err := leases.Allocate("tx-1391152034d4") // Pixel over Wi-Fi
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(leases)
	mgr.SetBonding(true)
	wifiSession := func(id string) *Session {
		a, b := newPipeLinkPair(id, id)
		a.(*pipeLink).kind = transport.KindWireless
		t.Cleanup(func() {
			_ = a.Close()
			_ = b.Close()
		})
		s := New(a, Options{DeviceID: id, Mode: "forward"})
		if err := mgr.Register(s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	pixel := wifiSession("tx-1391152034d4")
	galaxy := wifiSession("tx-5b2e9a01c7d3")

	if pixel.IPv4() != pixV4 {
		t.Fatalf("pixel ipv4 = %v, want its lease %v", pixel.IPv4(), pixV4)
	}
	g := galaxy.IPv4()
	if !g.IsValid() || g == pixV4 || g == usbV4 || !netip.MustParsePrefix("10.214.0.0/24").Contains(g) {
		t.Fatalf("galaxy ipv4 = %v (pixel %v, galaxy-usb %v)", g, pixV4, usbV4)
	}
	if mgr.ByIP(g) != galaxy || mgr.ByIP(pixV4) != pixel {
		t.Fatal("ByIP does not map each phone's address to its own session")
	}
	if got := countPicks(t, mgr, 10); got["tx-1391152034d4"] != 5 || got["tx-5b2e9a01c7d3"] != 5 {
		t.Fatalf("bonding over two Wi-Fi phones: got %v, want 5/5", got)
	}

	// One phone drops off Wi-Fi: everything goes to the other.
	_ = galaxy.Close()
	if got := countPicks(t, mgr, 4); got["tx-1391152034d4"] != 4 {
		t.Fatalf("after galaxy closed: got %v, want all on pixel", got)
	}
}

func TestBondingSidelinesSilentPhone(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	mgr.SetBonding(true)
	// s2 has sent nothing for 8 s (weak Wi-Fi): it must get no new connections.
	s2.lastActivityUnixNano.Store(time.Now().Add(-8 * time.Second).UnixNano())
	s1.lastActivityUnixNano.Store(time.Now().UnixNano())
	if got := countPicks(t, mgr, 6); got["bond-2"] != 0 || got["bond-1"] != 6 {
		t.Fatalf("silent phone still picked: %v", got)
	}
	if sh := mgr.BondShares(); sh["bond-2"] != 0 {
		t.Fatalf("BondShares for silent phone = %v, want 0", sh["bond-2"])
	}
	// Both silent: still hand out phones rather than none.
	s1.lastActivityUnixNano.Store(time.Now().Add(-8 * time.Second).UnixNano())
	if got, rel := mgr.AcquireForward(); got == nil {
		t.Fatal("all phones silent: AcquireForward returned nil")
	} else {
		rel()
	}
}

func TestBondingFlappingPhoneEarnsShareBack(t *testing.T) {
	mgr, _, s2 := newBondTestManager(t)
	mgr.SetBonding(true)
	t0 := time.Now()
	mgr.now = func() time.Time { return t0 }
	// s2 dropped twice in the last few minutes and just reconnected.
	mgr.mu.Lock()
	h := mgr.healthLocked("bond-2")
	h.drops = []time.Time{t0.Add(-3 * time.Minute), t0.Add(-1 * time.Minute)}
	h.connectedAt = t0
	mgr.mu.Unlock()
	if got := countPicks(t, mgr, 8); got["bond-2"] != 0 {
		t.Fatalf("just-reconnected flapping phone picked: %v", got)
	}
	// 45 s up with 2 drops = half share: weights 1 : 0.5.
	mgr.now = func() time.Time { return t0.Add(45 * time.Second) }
	s2.lastActivityUnixNano.Store(t0.Add(45 * time.Second).UnixNano())
	mgr.sessions["bond-1"].lastActivityUnixNano.Store(t0.Add(45 * time.Second).UnixNano())
	if got := countPicks(t, mgr, 9); got["bond-2"] != 3 {
		t.Fatalf("after 45 s probation: got %v, want bond-2=3 of 9", got)
	}
	// 90 s up: full share again.
	mgr.now = func() time.Time { return t0.Add(90 * time.Second) }
	s2.lastActivityUnixNano.Store(t0.Add(90 * time.Second).UnixNano())
	mgr.sessions["bond-1"].lastActivityUnixNano.Store(t0.Add(90 * time.Second).UnixNano())
	if got := countPicks(t, mgr, 10); got["bond-2"] != 5 {
		t.Fatalf("after full probation: got %v, want 5/5", got)
	}
}

func TestBondingDialTimeoutsHalveShare(t *testing.T) {
	mgr, _, s2 := newBondTestManager(t)
	mgr.SetBonding(true)
	mgr.noteDial(s2, context.DeadlineExceeded)
	if got := countPicks(t, mgr, 9); got["bond-2"] != 3 {
		t.Fatalf("one timed-out dial: got %v, want bond-2=3 of 9 (weight 0.5)", got)
	}
	mgr.noteDial(s2, errors.New("connection refused")) // destination's fault: no extra penalty
	if got := countPicks(t, mgr, 9); got["bond-2"] != 3 {
		t.Fatalf("refused dial changed share: %v", got)
	}
	mgr.noteDial(s2, nil)
	if got := countPicks(t, mgr, 10); got["bond-2"] != 5 {
		t.Fatalf("after a good dial: got %v, want 5/5", got)
	}
}

func TestBondingDialPenaltyLapsesSoSidelinedPhoneGetsRetried(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	mgr.SetBonding(true)
	t0 := time.Now()
	mgr.now = func() time.Time { return t0 }
	for range 6 { // a burst of timeouts as the link died: sidelined (0.5^6 < 0.05)
		mgr.noteDial(s2, context.DeadlineExceeded)
	}
	if got := countPicks(t, mgr, 6); got["bond-2"] != 0 {
		t.Fatalf("after 6 timeouts: got %v, want bond-2 sidelined", got)
	}
	// 31 s later with no new failure (it got no dials to fail): full share again.
	later := t0.Add(31 * time.Second)
	mgr.now = func() time.Time { return later }
	s1.lastActivityUnixNano.Store(later.UnixNano())
	s2.lastActivityUnixNano.Store(later.UnixNano())
	if got := countPicks(t, mgr, 10); got["bond-2"] != 5 {
		t.Fatalf("after penalty lapsed: got %v, want 5/5", got)
	}
	// A new failure after the lapse starts a fresh streak (half share), not 0.5^7.
	mgr.noteDial(s2, context.DeadlineExceeded)
	if got := countPicks(t, mgr, 9); got["bond-2"] != 3 {
		t.Fatalf("fresh streak: got %v, want bond-2=3 of 9", got)
	}
}

// primaryTestClock pins mgr.now to a settable time and marks both phones active at it.
type primaryTestClock struct {
	mgr *Manager
	t   time.Time
}

func newPrimaryTestClock(mgr *Manager) *primaryTestClock {
	c := &primaryTestClock{mgr: mgr, t: time.Now()}
	mgr.now = func() time.Time { return c.t }
	return c
}

// at moves the clock to t0+d and marks the given phones active then.
func (c *primaryTestClock) at(d time.Duration, active ...*Session) {
	c.t = c.t.Add(d)
	for _, s := range active {
		s.lastActivityUnixNano.Store(c.t.UnixNano())
	}
}

func primarySerial(t *testing.T, m *Manager) string {
	t.Helper()
	p := m.PrimaryForward()
	if p == nil {
		return ""
	}
	return p.Serial()
}

// The primary follows health: a silent primary (weak Wi-Fi) hands over at once, both
// for PrimaryForward (DNS/ping) and for every connection with bonding off, and the
// role does not bounce back when the old primary wakes up.
func TestPrimaryFailsOverFromSilentPhoneWithoutFlapping(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	clk := newPrimaryTestClock(mgr)
	var logMu sync.Mutex
	var logs []string
	mgr.SetLogf(func(_, format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	})
	changed := make(chan struct{}, 8)
	mgr.SetOnChange(func() { changed <- struct{}{} })

	clk.at(0, s1, s2)
	if got := primarySerial(t, mgr); got != "bond-1" {
		t.Fatalf("primary = %q, want first registered bond-1", got)
	}
	// bond-1 silent for 6 s (well short of the Wi-Fi dead timeout, so still open).
	clk.at(6*time.Second, s2)
	if got, rel := mgr.AcquireForward(); got != s2 {
		t.Fatalf("bonding off, silent primary: AcquireForward = %v, want bond-2", got)
	} else {
		rel()
	}
	if got := primarySerial(t, mgr); got != "bond-2" {
		t.Fatalf("primary = %q after bond-1 went silent, want bond-2", got)
	}
	if s1.IsClosed() {
		t.Fatal("silent phone was closed; only new traffic should move")
	}
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("no onChange after automatic primary switch")
	}
	waitFor(t, func() bool {
		logMu.Lock()
		defer logMu.Unlock()
		return len(logs) == 1 && strings.Contains(logs[0], "was bond-1") && strings.Contains(logs[0], "silent")
	})

	// bond-1 wakes up: no switch back (not pinned, bonding off).
	for i := range 10 {
		clk.at(time.Duration(i+1)*10*time.Second, s1, s2)
		mgr.SampleRates(clk.t)
		if got := primarySerial(t, mgr); got != "bond-2" {
			t.Fatalf("primary bounced back to %q after bond-1 recovered", got)
		}
	}

	// Both silent: keep the current primary rather than ping-pong.
	clk.at(6 * time.Second)
	if got := primarySerial(t, mgr); got != "bond-2" {
		t.Fatalf("both silent: primary = %q, want it kept on bond-2", got)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A user-pinned primary is kept while healthy (even with a faster phone around), loses
// the role while silent, and gets it back only after primaryRecoverAfter of health.
func TestPrimaryPinnedRespectedWhileHealthyAndReturnsWhenStable(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	mgr.SetBonding(true)
	clk := newPrimaryTestClock(mgr)
	clk.at(0, s1, s2)
	if err := mgr.SetPrimary("bond-2"); err != nil {
		t.Fatal(err)
	}
	setSpeed(mgr, s1, 20_000_000, 0) // bond-1 ten times faster
	setSpeed(mgr, s2, 2_000_000, 0)
	clk.at(2*time.Minute, s1, s2)
	mgr.SampleRates(clk.t)
	setSpeed(mgr, s1, 20_000_000, 0)
	setSpeed(mgr, s2, 2_000_000, 0)
	if got := primarySerial(t, mgr); got != "bond-2" {
		t.Fatalf("healthy pinned phone replaced by faster one: primary = %q", got)
	}

	clk.at(6*time.Second, s1) // pinned phone silent
	if got := primarySerial(t, mgr); got != "bond-1" {
		t.Fatalf("silent pinned phone kept primary: %q", got)
	}
	clk.at(2*time.Second, s1, s2) // back, but not yet proven
	if got := primarySerial(t, mgr); got != "bond-1" {
		t.Fatalf("pinned phone took role back at once: %q", got)
	}
	clk.at(20*time.Second, s1, s2)
	if got := primarySerial(t, mgr); got != "bond-1" {
		t.Fatalf("pinned phone took role back after 22 s: %q", got)
	}
	clk.at(10*time.Second, s1, s2) // 32 s healthy
	if got := primarySerial(t, mgr); got != "bond-2" {
		t.Fatalf("pinned phone healthy for 32 s: primary = %q, want bond-2 back", got)
	}
}

// After a daemon restart the weak phone may register first. With bonding on, once a
// clearly faster phone has been stable for a while it becomes primary; a modest speed
// edge does not move it back.
func TestPrimaryBondingMovesToClearlyFasterPhone(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	mgr.SetBonding(true)
	clk := newPrimaryTestClock(mgr)
	clk.at(0, s1, s2)
	if got := primarySerial(t, mgr); got != "bond-1" {
		t.Fatalf("primary = %q, want bond-1", got)
	}
	setSpeed(mgr, s1, 1_000_000, 0)
	setSpeed(mgr, s2, 8_000_000, 0)
	clk.at(20*time.Second, s1, s2)
	if got := primarySerial(t, mgr); got != "bond-1" {
		t.Fatalf("switched before the dwell/stability time: %q", got)
	}
	clk.at(50*time.Second, s1, s2)
	if got := primarySerial(t, mgr); got != "bond-2" {
		t.Fatalf("8x faster stable phone not made primary: %q", got)
	}
	// bond-1 now 1.5x faster than bond-2: below the margin, stays.
	setSpeed(mgr, s1, 12_000_000, 0)
	clk.at(5*time.Minute, s1, s2)
	if got := primarySerial(t, mgr); got != "bond-2" {
		t.Fatalf("primary moved on a 1.5x speed edge: %q", got)
	}
	// Bonding off: speeds are not comparable (only the primary carries traffic), so no speed moves.
	mgr.SetBonding(false)
	setSpeed(mgr, s1, 40_000_000, 0)
	clk.at(5*time.Minute, s1, s2)
	if got := primarySerial(t, mgr); got != "bond-2" {
		t.Fatalf("bonding off: primary moved for speed: %q", got)
	}
}

// A primary whose dials keep timing out hands over only to a phone that has been
// healthy for a while, not to one that just reconnected.
func TestPrimaryWeakHandsOverOnlyToStablePhone(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	clk := newPrimaryTestClock(mgr)
	clk.at(0, s1, s2)
	mgr.noteDial(s1, context.DeadlineExceeded)
	mgr.noteDial(s1, context.DeadlineExceeded) // health 0.25
	if got := primarySerial(t, mgr); got != "bond-1" {
		t.Fatalf("handed over to a just-connected phone: %q", got)
	}
	clk.at(31*time.Second, s1, s2)
	mgr.noteDial(s1, context.DeadlineExceeded)
	mgr.noteDial(s1, context.DeadlineExceeded)
	if got := primarySerial(t, mgr); got != "bond-2" {
		t.Fatalf("weak primary kept with a stable phone available: %q", got)
	}
}

// When the primary drops, the new primary is the healthiest phone, not merely the
// next one registered (here a flapping phone on probation).
func TestPrimaryAfterDropPicksHealthiestPhone(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	clk := newPrimaryTestClock(mgr)
	l3a, l3b := newPipeLinkPair("bond-3", "bond-3")
	t.Cleanup(func() {
		_ = l3a.Close()
		_ = l3b.Close()
	})
	s3 := New(l3a, Options{DeviceID: "bond-3", Mode: "forward", IPv4: netip.MustParseAddr("10.214.0.22")})
	if err := mgr.Register(s3); err != nil {
		t.Fatal(err)
	}
	mgr.mu.Lock()
	h := mgr.healthLocked("bond-2")
	h.drops = []time.Time{clk.t.Add(-time.Minute)}
	h.connectedAt = clk.t.Add(-5 * time.Second) // on probation: health ~0.11
	mgr.mu.Unlock()
	clk.at(0, s1, s2, s3)
	var logged []string
	mgr.SetLogf(func(_, format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })

	_ = s1.Close()
	if got := primarySerial(t, mgr); got != "bond-3" {
		t.Fatalf("after primary dropped: primary = %q, want healthy bond-3", got)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "was bond-1") {
		t.Fatalf("switch log = %q", logged)
	}
	if ph := mgr.BondHealth(); ph["bond-2"].Drops != 1 || ph["bond-2"].Health >= 0.5 || ph["bond-3"].Health != 1 {
		t.Fatalf("BondHealth = %+v", ph)
	}
	if _, ok := mgr.BondHealth()["bond-1"]; ok {
		t.Fatal("BondHealth lists a disconnected phone")
	}
}

// Wi-Fi sessions tolerate long silences before the link is declared dead, but bonding
// must still stop handing a phone new connections after bondStaleAfter of silence.
func TestWeakLinkSilentPhoneGetsNoNewConnectionsLongBeforeDeadTimeout(t *testing.T) {
	mgr := NewManager(nil)
	mgr.SetBonding(true)
	clk := newPrimaryTestClock(mgr)
	var sess []*Session
	for i, id := range []string{"wifi-galaxy", "wifi-pixel"} {
		a, b := newPipeLinkPair(id, id)
		t.Cleanup(func() {
			_ = a.Close()
			_ = b.Close()
		})
		s := New(a, Options{DeviceID: id, Mode: "forward", KeepaliveInterval: 2 * time.Second, DeadTimeout: 25 * time.Second,
			IPv4: netip.AddrFrom4([4]byte{10, 214, 0, byte(30 + i)})})
		if err := mgr.Register(s); err != nil {
			t.Fatal(err)
		}
		sess = append(sess, s)
	}
	galaxy, pixel := sess[0], sess[1]
	clk.at(0, galaxy, pixel)
	clk.at(bondStaleAfter+time.Second, pixel) // galaxy silent 6 s: far below its 25 s dead timeout
	if galaxy.opts.DeadTimeout <= bondStaleAfter*3 {
		t.Fatalf("test assumes a long dead timeout, got %v", galaxy.opts.DeadTimeout)
	}
	if got := countPicks(t, mgr, 8); got["wifi-galaxy"] != 0 {
		t.Fatalf("silent phone still got new connections: %v", got)
	}
	if got := primarySerial(t, mgr); got != "wifi-pixel" {
		t.Fatalf("silent phone kept primary: %q", got)
	}
	if ph := mgr.BondHealth(); ph["wifi-galaxy"].Health != 0 || ph["wifi-pixel"].Health != 1 {
		t.Fatalf("BondHealth = %+v", ph)
	}
}

// fakeOpen makes DialForward's per-phone result scripted: phones in fail time out.
func fakeOpen(t *testing.T, mgr *Manager, fail ...string) {
	t.Helper()
	mgr.openTCP = func(ctx context.Context, s *Session, dst netip.AddrPort) (net.Conn, error) {
		if slices.Contains(fail, s.Serial()) {
			return nil, fmt.Errorf("open %s: %w", dst, context.DeadlineExceeded)
		}
		a, b := net.Pipe()
		t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
		return a, nil
	}
}

func TestDialForwardDeadDestinationBlamesNoPhone(t *testing.T) {
	mgr, _, _ := newBondTestManager(t)
	mgr.SetBonding(true)
	fakeOpen(t, mgr, "bond-1", "bond-2") // the site is down: every phone times out
	dst := netip.MustParseAddrPort("192.0.2.1:443")
	for range 8 {
		if _, _, err := mgr.DialForward(context.Background(), dst, time.Second); err == nil {
			t.Fatal("dial to dead destination succeeded")
		}
	}
	for serial, ph := range mgr.BondHealth() {
		if ph.Health != 1 {
			t.Fatalf("%s health %.2f after dead-destination timeouts, want 1", serial, ph.Health)
		}
	}
	fakeOpen(t, mgr) // site back: both phones still share evenly
	if got := countPicks(t, mgr, 10); got["bond-1"] != 5 || got["bond-2"] != 5 {
		t.Fatalf("got %v, want 5/5", got)
	}
}

func TestDialForwardBlamesPhoneThatTimedOutWhereOtherSucceeded(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	mgr.SetBonding(true)
	fakeOpen(t, mgr, "bond-2") // weak link: only bond-2 times out
	dst := netip.MustParseAddrPort("198.51.100.7:443")
	for range 4 {
		conn, sess, err := mgr.DialForward(context.Background(), dst, time.Second)
		if err != nil || sess != s1 {
			t.Fatalf("dial: sess=%v err=%v, want success on bond-1", sess, err)
		}
		_ = conn.Close()
	}
	h := mgr.BondHealth()
	if h["bond-1"].Health != 1 || h["bond-2"].Health >= 1 {
		t.Fatalf("health %v: want bond-1=1, bond-2 penalized", h)
	}
	_ = s2
}
