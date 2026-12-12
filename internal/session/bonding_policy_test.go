package session

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func mbit(x float64) float64 { return x * 1e6 / 8 }

// autoSim drives a two-phone manager in auto mode with a fake clock: each tick adds
// the given bytes/s to each phone's counters and runs SampleRates, like the daemon.
type autoSim struct {
	t          *testing.T
	mgr        *Manager
	clk        *primaryTestClock
	prim, sec  *Session
	nextSubnet int
}

func newAutoSim(t *testing.T) *autoSim {
	mgr, s1, s2 := newBondTestManager(t)
	mgr.SetBondMode(BondAuto)
	clk := newPrimaryTestClock(mgr)
	clk.at(0, s1, s2)
	mgr.SampleRates(clk.t)
	return &autoSim{t: t, mgr: mgr, clk: clk, prim: s1, sec: s2, nextSubnet: 1}
}

// run advances secs seconds with the phones moving these bytes/s.
func (a *autoSim) run(secs int, primRate, secRate float64) {
	for range secs {
		a.clk.at(time.Second, a.prim, a.sec)
		a.prim.rxBytes.Add(uint64(primRate))
		a.sec.rxBytes.Add(uint64(secRate))
		a.mgr.SampleRates(a.clk.t)
	}
}

// newSites acquires one connection to each of n never-seen destinations (each in its
// own /24) and returns how many landed on each phone.
func (a *autoSim) newSites(n int) map[string]int {
	a.t.Helper()
	got := map[string]int{}
	for range n {
		dst := netip.AddrPortFrom(netip.AddrFrom4([4]byte{198, 18, byte(a.nextSubnet), 7}), 443)
		a.nextSubnet++
		s, rel := a.mgr.AcquireForwardTo(dst)
		if s == nil {
			a.t.Fatal("AcquireForwardTo returned nil")
		}
		got[s.Serial()]++
		rel()
	}
	return got
}

func (a *autoSim) spilling() bool {
	a.mgr.mu.RLock()
	defer a.mgr.mu.RUnlock()
	return a.mgr.bp.spill.active
}

// Auto never sends new connections to the other (slower) phone while the primary is
// healthy and not saturated by sustained bulk traffic.
func TestAutoNoSpillWhenPrimaryNotSaturated(t *testing.T) {
	cases := []struct {
		name      string
		holdConn  bool
		secs      int
		burst     float64 // one second at this rate first (learns the peak)
		primRate  float64
		secPeakMb float64
	}{
		{"idle", true, 30, 0, 0, 30},
		{"light load after a fast burst", true, 30, mbit(150), mbit(40), 30},
		{"saturated only briefly (page load)", true, 3, 0, mbit(100), 30},
		{"busy link but no open connections", false, 30, 0, mbit(100), 30},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newAutoSim(t)
			setSpeed(a.mgr, a.sec, mbit(tc.secPeakMb), 0) // secondary known and idle
			if tc.holdConn {
				_, rel := a.mgr.AcquireForwardTo(netip.MustParseAddrPort("203.0.113.5:443"))
				defer rel()
			}
			if tc.burst > 0 {
				a.run(1, tc.burst, 0)
			}
			a.run(tc.secs, tc.primRate, 0)
			if a.spilling() {
				t.Fatal("spilling with the primary not saturated")
			}
			if got := a.newSites(20); got["bond-2"] != 0 {
				t.Fatalf("new sites went to the secondary: %v", got)
			}
			if sh := a.mgr.BondShares(); sh["bond-1"] != 1 || sh["bond-2"] != 0 {
				t.Fatalf("BondShares = %v, want primary 1", sh)
			}
			if why := a.mgr.BondStatus().Why["bond-2"]; !strings.HasPrefix(why, "standby") {
				t.Fatalf("why(bond-2) = %q, want standby", why)
			}
		})
	}
}

// A primary saturated by sustained traffic spills new sites to the other phone (by
// spare capacity); sites already on the primary stay there. If total speed rises the
// spill continues; if the phones share one tower (no gain) it backs off.
func TestAutoSpillsWhenSaturatedAndChecksGain(t *testing.T) {
	cases := []struct {
		name           string
		primAfter      float64 // primary rate once the secondary carries traffic
		secAfter       float64
		wantKeepSpill  bool
		wantWhyContain string
	}{
		{"independent towers: gain", mbit(100), mbit(50), true, "spill: primary saturated"},
		{"shared tower: no gain", mbit(70), mbit(30), false, "spilling paused"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newAutoSim(t)
			bulk := netip.MustParseAddrPort("203.0.113.5:443")
			_, rel := a.mgr.AcquireForwardTo(bulk) // long-lived bulk download on the primary
			defer rel()
			a.run(4, mbit(100), 0)
			if a.spilling() {
				t.Fatal("spilled before the saturation hold time")
			}
			a.run(12, mbit(100), 0)
			if !a.spilling() {
				t.Fatalf("not spilling after 16 s saturated: %+v", a.mgr.bp.spill)
			}
			st := a.mgr.BondStatus()
			if !st.Spilling || !strings.Contains(st.Why["bond-2"], "spill: primary saturated") {
				t.Fatalf("status = %+v", st)
			}
			got := a.newSites(10)
			if got["bond-2"] < 3 || got["bond-1"] < 1 {
				t.Fatalf("spill split %v, want most new sites on bond-2 and some on bond-1", got)
			}
			// The bulk site (same /24) keeps its phone: public IP stays stable.
			if s, r := a.mgr.AcquireForwardTo(netip.MustParseAddrPort("203.0.113.77:443")); s != a.prim {
				t.Fatalf("sticky site moved to %v during spill", s.Serial())
			} else {
				r()
			}
			a.run(25, tc.primAfter, tc.secAfter)
			if a.spilling() != tc.wantKeepSpill {
				t.Fatalf("spilling = %v after gain check, want %v (%+v)", a.spilling(), tc.wantKeepSpill, a.mgr.bp.spill)
			}
			if why := a.mgr.BondStatus().Why["bond-2"]; !strings.Contains(why, tc.wantWhyContain) {
				t.Fatalf("why(bond-2) = %q, want %q", why, tc.wantWhyContain)
			}
			if !tc.wantKeepSpill {
				if got := a.newSites(10); got["bond-2"] != 0 {
					t.Fatalf("new sites still spill during backoff: %v", got)
				}
			}
		})
	}
}

// A measured secondary with little spare speed does not get spilled connections.
func TestAutoDoesNotSpillToTooSlowPhone(t *testing.T) {
	a := newAutoSim(t)
	_, rel := a.mgr.AcquireForwardTo(netip.MustParseAddrPort("203.0.113.5:443"))
	defer rel()
	a.run(16, mbit(100), 0)
	setSpeed(a.mgr, a.sec, mbit(5), 0) // 5 Mbit/s: under 10% of the primary's peak
	a.run(1, mbit(100), 0)
	setSpeed(a.mgr, a.sec, mbit(5), 0)
	if got := a.newSites(10); got["bond-2"] != 0 {
		t.Fatalf("slow phone got spilled sites: %v", got)
	}
}

// An unhealthy primary (failing dials, flapping, silent) fails new sites over to a
// healthy phone even before the primary role moves; sticky sites follow health.
func TestAutoFailoverAndStickiness(t *testing.T) {
	a := newAutoSim(t)
	site := netip.MustParseAddrPort("192.0.2.10:443")
	if s, r := a.mgr.AcquireForwardTo(site); s != a.prim {
		t.Fatalf("healthy primary not used: %v", s.Serial())
	} else {
		r()
	}
	// Dials time out on the primary: health 25%; bond-2 just connected, so the
	// primary role stays, but auto sends new sites (and the sticky one) to bond-2.
	a.mgr.noteDial(a.prim, context.DeadlineExceeded)
	a.mgr.noteDial(a.prim, context.DeadlineExceeded)
	if got := primarySerial(t, a.mgr); got != "bond-1" {
		t.Fatalf("primary = %q, want bond-1 kept (no stable alternative)", got)
	}
	if got := a.newSites(6); got["bond-1"] != 0 {
		t.Fatalf("unhealthy primary still got new sites: %v", got)
	}
	if s, r := a.mgr.AcquireForwardTo(netip.MustParseAddrPort("192.0.2.99:443")); s != a.sec {
		t.Fatalf("site stuck to an unhealthy phone: %v", s.Serial())
	} else {
		r()
	}
	if why := a.mgr.BondStatus().Why["bond-1"]; !strings.HasPrefix(why, "failover") {
		t.Fatalf("why(bond-1) = %q", why)
	}
	// Primary healthy again (penalty lapses): new sites go back to it, but the site
	// now on bond-2 stays there (same public IP) until the sticky time runs out.
	a.run(31, 0, 0)
	if got := a.newSites(4); got["bond-1"] != 4 {
		t.Fatalf("recovered primary: new sites %v, want all on bond-1", got)
	}
	if s, r := a.mgr.AcquireForwardTo(site); s != a.sec {
		t.Fatalf("sticky site moved back to %v before its sticky time ran out", s.Serial())
	} else {
		r()
	}
	if st := a.mgr.BondStatus(); st.Sticky["bond-2"] < 1 {
		t.Fatalf("sticky count = %v", st.Sticky)
	}
	a.run(int(DefaultBondSticky/time.Second)+1, 0, 0)
	if s, r := a.mgr.AcquireForwardTo(site); s != a.prim {
		t.Fatalf("after sticky expiry: %v, want primary", s.Serial())
	} else {
		r()
	}
	// Silent primary: the role moves and new sites follow at once.
	a.clk.at(6*time.Second, a.sec)
	if got := a.newSites(3); got["bond-2"] != 3 {
		t.Fatalf("silent primary: %v", got)
	}
}

// DialForward keys stickiness by the proxy's hostname (registrable domain), so a
// site's subdomains on different networks keep one phone.
func TestAutoStickinessByHostname(t *testing.T) {
	a := newAutoSim(t)
	fakeOpen(t, a.mgr)
	a.mgr.noteDial(a.prim, context.DeadlineExceeded)
	a.mgr.noteDial(a.prim, context.DeadlineExceeded) // primary unhealthy: failover
	ctx := WithDestHost(context.Background(), "www.bank.example.co.uk")
	conn, sess, err := a.mgr.DialForward(ctx, netip.MustParseAddrPort("192.0.2.10:443"), time.Second)
	if err != nil || sess != a.sec {
		t.Fatalf("dial = %v, %v", sess, err)
	}
	_ = conn.Close()
	a.run(31, 0, 0) // primary healthy again
	ctx = WithDestHost(context.Background(), "API.bank.example.co.uk.")
	conn, sess, err = a.mgr.DialForward(ctx, netip.MustParseAddrPort("198.51.100.3:443"), time.Second)
	if err != nil || sess != a.sec {
		t.Fatalf("subdomain on another network: %v (%v), want sticky bond-2", sess.Serial(), err)
	}
	_ = conn.Close()
	// Turning stickiness off: back to the primary.
	a.mgr.SetBondSticky(0)
	if s, r := a.mgr.AcquireForwardTo(netip.MustParseAddrPort("192.0.2.10:443")); s != a.prim {
		t.Fatalf("stickiness off: %v", s.Serial())
	} else {
		r()
	}
}

// Spread mode is the original behavior: no stickiness, per-connection spreading.
func TestSpreadModeIgnoresStickinessAndAutoOffModes(t *testing.T) {
	mgr, _, _ := newBondTestManager(t)
	mgr.SetBondMode(BondSpread)
	if !mgr.Bonding() || mgr.BondMode() != BondSpread {
		t.Fatalf("mode = %v", mgr.BondMode())
	}
	got := map[string]int{}
	for range 10 {
		s, r := mgr.AcquireForwardTo(netip.MustParseAddrPort("192.0.2.10:443"))
		got[s.Serial()]++
		r()
	}
	if got["bond-1"] != 5 || got["bond-2"] != 5 {
		t.Fatalf("spread with one destination: %v, want 5/5", got)
	}
	mgr.SetBondMode(BondOff)
	if mgr.Bonding() || mgr.BondShares() != nil || !strings.Contains(mgr.BondStatus().Why["bond-1"], "bonding off") {
		t.Fatalf("off: bonding=%v shares=%v", mgr.Bonding(), mgr.BondShares())
	}
	mgr.SetBonding(true) // legacy switch = spread
	if mgr.BondMode() != BondSpread {
		t.Fatalf("SetBonding(true) mode = %v", mgr.BondMode())
	}
	for _, in := range []string{"AUTO", " spread", "off"} {
		if _, err := ParseBondMode(in); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ParseBondMode("fast"); err == nil {
		t.Fatal("ParseBondMode accepted junk")
	}
}

func TestBondKey(t *testing.T) {
	for _, tc := range []struct {
		host, dst, want string
	}{
		{"", "203.0.113.9:443", "net:203.0.113.0/24"},
		{"", "[2001:db8:1:2::5]:443", "net:2001:db8:1::/48"},
		{"Login.Bank.Example.com.", "203.0.113.9:443", "host:example.com"},
		{"203.0.113.9", "203.0.113.9:443", "net:203.0.113.0/24"},
		{"", "0.0.0.0:0", "net:0.0.0.0/24"},
	} {
		if got := bondKey(tc.host, netip.MustParseAddrPort(tc.dst)); got != tc.want {
			t.Errorf("bondKey(%q, %s) = %q, want %q", tc.host, tc.dst, got, tc.want)
		}
	}
	if got := bondKey("", netip.AddrPort{}); got != "" {
		t.Errorf("invalid dst key = %q", got)
	}
	_ = fmt.Sprint()
}
