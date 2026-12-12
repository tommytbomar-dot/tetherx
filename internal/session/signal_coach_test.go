package session

import (
	"strings"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/health"
	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/signal"
)

func sigInt(v int) *int       { return &v }
func sigF(v float64) *float64 { return &v }
func sigB(v bool) *bool       { return &v }
func sigLTE(rsrp, sinr int) *proto.CellStats {
	return &proto.CellStats{RAT: "lte", RSRP: sigInt(rsrp), SINR: sigInt(sinr)}
}

func TestSignalScoringTables(t *testing.T) {
	for _, tc := range []struct {
		r    signal.Rank
		want float64
	}{
		{signal.Rank{}, 0.95},
		{signal.Rank{Known: true, Quality: 100}, 1.0},
		{signal.Rank{Known: true, Quality: 0}, 0.9},
		{signal.Rank{Known: true, Quality: 100, Hot: true}, 0.95},
	} {
		if got := signalFactor(tc.r); got < tc.want-1e-9 || got > tc.want+1e-9 {
			t.Errorf("signalFactor(%+v) = %v, want %v", tc.r, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		a, b signal.Rank
		want bool
	}{
		{"not hot beats hot", signal.Rank{}, signal.Rank{Hot: true}, true},
		{"hot loses", signal.Rank{Hot: true, Charging: true}, signal.Rank{}, false},
		{"plugged beats battery", signal.Rank{Charging: true}, signal.Rank{}, true},
		{"cooler by 3", signal.Rank{TempC: 32}, signal.Rank{TempC: 36}, true},
		{"cooler by 1 is a tie", signal.Rank{TempC: 35}, signal.Rank{TempC: 36}, false},
		{"unknown temp", signal.Rank{}, signal.Rank{TempC: 40}, false},
	} {
		if got := coolerOrPlugged(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: coolerOrPlugged = %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name    string
		cur, to signal.Rank
		want    string
	}{
		{"poor vs good", signal.Rank{Known: true, Quality: 10}, signal.Rank{Known: true, Quality: 60}, "signal 60/100 vs 10/100"},
		{"poor vs slightly better", signal.Rank{Known: true, Quality: 10}, signal.Rank{Known: true, Quality: 35}, ""},
		{"fair stays", signal.Rank{Known: true, Quality: 30}, signal.Rank{Known: true, Quality: 100}, ""},
		{"unknown stays", signal.Rank{}, signal.Rank{Known: true, Quality: 100}, ""},
		{"to hot phone never", signal.Rank{Known: true, Quality: 5}, signal.Rank{Known: true, Quality: 90, Hot: true}, ""},
		{"overheating", signal.Rank{Hot: true, TempC: 46}, signal.Rank{Known: true, Quality: 50}, "primary overheating"},
		{"overheating but other poor", signal.Rank{Hot: true}, signal.Rank{Known: true, Quality: 10}, ""},
	} {
		if got := signalMoveReason(tc.cur, tc.to); (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: signalMoveReason = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The signal coach moves a healthy, unpinned primary with very poor signal to a
// stably healthy phone with clearly better signal, only after the dwell, and never
// overrides a pin. Status carries the signal entries and sets health warnings.
func TestPrimarySignalCoach(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	clk := newPrimaryTestClock(mgr)
	clk.at(0, s1, s2)
	if got := primarySerial(t, mgr); got != "bond-1" {
		t.Fatalf("primary = %q", got)
	}
	poor := proto.StatsPayload{Cell: sigLTE(-124, -6), BatteryTempC: sigF(46), Charging: sigB(true)}
	good := proto.StatsPayload{Cell: sigLTE(-85, 18), BatteryTempC: sigF(31), Charging: sigB(true)}
	mgr.coach.observe("bond-1", "Pixel", poor, clk.t)
	mgr.coach.observe("bond-2", "Galaxy", good, clk.t)
	clk.at(time.Minute, s1, s2)
	if got := primarySerial(t, mgr); got != "bond-1" {
		t.Fatalf("moved before the dwell: %q", got)
	}
	clk.at(2*time.Minute+time.Second, s1, s2)
	mgr.coach.observe("bond-1", "Pixel", poor, clk.t)
	mgr.coach.observe("bond-2", "Galaxy", good, clk.t)
	if got := primarySerial(t, mgr); got != "bond-2" {
		t.Fatalf("poor/hot primary kept: %q", got)
	}
	st := mgr.SignalStatus()
	if st["bond-1"].Quality != 0 || st["bond-2"].QualityLabel == "" || len(st["bond-1"].Advice) == 0 {
		t.Fatalf("signal status = %+v", st)
	}
	found := false
	for _, w := range health.List() {
		if w.ID == "signal.heat.bond-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("heat warning not set: %+v", health.List())
	}
	// Warnings clear once the phone stops reporting.
	clk.at(4*time.Minute, s1, s2)
	mgr.SignalStatus()
	for _, w := range health.List() {
		if strings.HasPrefix(w.ID, "signal.") {
			t.Fatalf("stale signal warning kept: %+v", w)
		}
	}

	// A pinned primary keeps the role regardless of signal.
	if err := mgr.SetPrimary("bond-1"); err != nil {
		t.Fatal(err)
	}
	mgr.coach.observe("bond-1", "Pixel", poor, clk.t)
	mgr.coach.observe("bond-2", "Galaxy", good, clk.t)
	clk.at(10*time.Minute, s1, s2)
	mgr.coach.observe("bond-1", "Pixel", poor, clk.t)
	mgr.coach.observe("bond-2", "Galaxy", good, clk.t)
	if got := primarySerial(t, mgr); got != "bond-1" {
		t.Fatalf("signal overrode the pin: %q", got)
	}
}

// When a primary must be picked between fully healthy phones, signal and a
// cooler/plugged tie-break decide; an unhealthy phone never wins on signal.
func TestPrimaryPickUsesSignalAmongHealthyOnly(t *testing.T) {
	mgr, s1, s2 := newBondTestManager(t)
	clk := newPrimaryTestClock(mgr)
	clk.at(time.Minute, s1, s2)
	mgr.coach.observe("bond-1", "Pixel", proto.StatsPayload{Cell: sigLTE(-120, -3)}, clk.t)
	mgr.coach.observe("bond-2", "Galaxy", proto.StatsPayload{Cell: sigLTE(-80, 20)}, clk.t)
	mgr.mu.Lock()
	mgr.primary = ""
	sw := mgr.maintainPrimaryLocked(clk.t)
	mgr.mu.Unlock()
	if sw == nil || sw.to.Serial() != "bond-2" {
		t.Fatalf("pick with better signal = %+v", sw)
	}

	// Same signal: the plugged-in, cooler phone wins the tie.
	mgr.coach.observe("bond-1", "Pixel", proto.StatsPayload{Cell: sigLTE(-90, 10), Charging: sigB(true), BatteryTempC: sigF(30)}, clk.t)
	mgr.coach.observe("bond-2", "Galaxy", proto.StatsPayload{Cell: sigLTE(-90, 10), Charging: sigB(false), BatteryTempC: sigF(38)}, clk.t)
	mgr.mu.Lock()
	mgr.primary = ""
	sw = mgr.maintainPrimaryLocked(clk.t)
	mgr.mu.Unlock()
	if sw == nil || sw.to.Serial() != "bond-1" {
		t.Fatalf("tie-break pick = %+v", sw)
	}

	// bond-1 has excellent signal but is not fully healthy: health wins.
	mgr.coach.observe("bond-1", "Pixel", proto.StatsPayload{Cell: sigLTE(-75, 25)}, clk.t)
	mgr.coach.observe("bond-2", "Galaxy", proto.StatsPayload{Cell: sigLTE(-124, -6)}, clk.t)
	mgr.mu.Lock()
	h := mgr.healthLocked("bond-1")
	h.dialFails, h.lastFailAt = 1, clk.t
	mgr.primary = ""
	sw = mgr.maintainPrimaryLocked(clk.t)
	mgr.mu.Unlock()
	if sw == nil || sw.to.Serial() != "bond-2" {
		t.Fatalf("signal overrode health: %+v", sw)
	}
}

// Peer stats arriving on the wire reach the coach through the session hook.
func TestPeerStatsHookFeedsCoach(t *testing.T) {
	mgr, s1, _ := newBondTestManager(t)
	st := proto.StatsPayload{BatteryPct: 70, Cell: sigLTE(-88, 14)}
	f, err := proto.EncodeStats(st)
	if err != nil {
		t.Fatal(err)
	}
	s1.dispatchFrame(f)
	if r := mgr.coach.rank("bond-1", time.Now()); !r.Known || r.Quality == 0 {
		t.Fatalf("rank after stats frame = %+v", r)
	}
}
