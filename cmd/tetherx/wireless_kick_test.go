package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/transport"
	"github.com/tetherx/tetherx/internal/transport/wireless"
)

// gatedPhone wraps fakeWifiPhone: while away, probes fail after a slow timeout (like a
// TCP connect to an absent station), and it can come back at a different address.
type gatedPhone struct {
	*fakeWifiPhone
	mu       sync.Mutex
	away     bool
	host     string // address the phone answers at once back
	slow     time.Duration
	dialHost []string
}

func (g *gatedPhone) probe(ctx context.Context, peer wireless.Peer) (string, bool) {
	g.mu.Lock()
	away, host, slow := g.away, g.host, g.slow
	g.mu.Unlock()
	g.fakeWifiPhone.probe(ctx, peer)
	if away {
		time.Sleep(slow)
		return "", false
	}
	return host, true
}

func (g *gatedPhone) dial(ctx context.Context, peer wireless.Peer) (transport.Link, error) {
	g.mu.Lock()
	g.dialHost = append(g.dialHost, peer.Host)
	g.mu.Unlock()
	return g.fakeWifiPhone.dial(ctx, peer)
}

func (g *gatedPhone) set(away bool, host string) {
	g.mu.Lock()
	g.away, g.host = away, host
	g.mu.Unlock()
}

func newGatedPhoneDaemon(t *testing.T, ctx context.Context, serial string) (*daemonRuntime, *gatedPhone) {
	d, phone := newWifiReconnectTestDaemon(t, ctx, serial)
	g := &gatedPhone{fakeWifiPhone: phone, host: "10.42.0.50"}
	d.wirelessProbeFn = g.probe
	d.wirelessDialFn = g.dial
	return d, g
}

// The hotspot vanishes for a long time (many backoff periods; suspend, AP restart) and
// comes back: the loop never gives up, keeps probing at <= max gap even though each
// failed probe is slow, and reconnects within one max gap of the phone being reachable.
// Scaled: max gap 150 ms stands for the 3 s production cap.
func TestWirelessAPGoneThenBackReconnectsWithinMaxGap(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setWirelessRetryTiming(t, 10*time.Millisecond, 50*time.Millisecond, 150*time.Millisecond, 0)
	const serial = "tx-1391152034d4"
	d, phone := newGatedPhoneDaemon(t, ctx, serial)
	phone.slow = 100 * time.Millisecond
	if err := d.tryConnect(ctx, serial, "", "wifi", false); err != nil {
		t.Fatal(err)
	}
	first := waitLive(t, d.mgr, serial, 2*time.Second)

	phone.set(true, "10.42.0.50")
	phone.drop()
	<-first.Done()
	time.Sleep(1500 * time.Millisecond) // 10x the max gap: the old loop gave up here

	d.devMu.Lock()
	running := d.wirelessRetrying[serial] != nil
	d.devMu.Unlock()
	if !running {
		t.Fatal("reconnect loop gave up while the phone was away")
	}
	phone.fakeWifiPhone.mu.Lock()
	probes := append([]time.Time(nil), phone.fakeWifiPhone.probes...)
	phone.fakeWifiPhone.mu.Unlock()
	for i := 3; i < len(probes); i++ {
		if gap := probes[i].Sub(probes[i-1]); gap > 200*time.Millisecond {
			t.Fatalf("probe gap %v while away exceeds the max gap (150 ms + jitter) despite 100 ms probes", gap)
		}
	}

	back := time.Now()
	phone.set(false, "10.42.0.50")
	s := waitLive(t, d.mgr, serial, 2*time.Second)
	if took := time.Since(back); took > 300*time.Millisecond {
		t.Fatalf("reconnect %v after the phone was reachable, want <= one max gap", took)
	}
	if s == first {
		t.Fatal("still on the dropped session")
	}
}

// A hotspot/neighbor event resets the backoff: the phone is redialed at once, not at
// the loop's next (long) tick.
func TestWirelessNetEventResetsBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setWirelessRetryTiming(t, 10*time.Millisecond, 5*time.Second, 5*time.Second, 0)
	const serial = "tx-1391152034d4"
	d, phone := newGatedPhoneDaemon(t, ctx, serial)
	if err := d.tryConnect(ctx, serial, "", "wifi", false); err != nil {
		t.Fatal(err)
	}
	first := waitLive(t, d.mgr, serial, 2*time.Second)
	phone.set(true, "10.42.0.50")
	phone.drop()
	<-first.Done()
	time.Sleep(100 * time.Millisecond) // first retry failed; loop now sleeps ~5 s

	phone.set(false, "10.42.0.50")
	start := time.Now()
	d.onWirelessNetEvent(ctx, wireless.NetEvent{Kind: wireless.NetNeighAppeared, Ifname: "wlp0s20f3", Addr: "10.42.0.50", MAC: "64:9d:38:2b:f2:be"})
	waitLive(t, d.mgr, serial, 2*time.Second)
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Fatalf("reconnect took %v after the neighbor event, want immediate", took)
	}
	// Public addresses and tetherx-side noise do not kick.
	d.onWirelessNetEvent(ctx, wireless.NetEvent{Kind: wireless.NetNeighAppeared, Addr: "8.8.8.8"})
}

// The phone rejoins with a new DHCP address: the probe finds it there, the store is
// updated, and the dial goes to the new address.
func TestWirelessReconnectFollowsIPChange(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setWirelessRetryTiming(t, 10*time.Millisecond, 50*time.Millisecond, 150*time.Millisecond, 0)
	const serial = "tx-1391152034d4"
	d, phone := newGatedPhoneDaemon(t, ctx, serial)
	if err := d.tryConnect(ctx, serial, "", "wifi", false); err != nil {
		t.Fatal(err)
	}
	first := waitLive(t, d.mgr, serial, 2*time.Second)
	phone.set(true, "")
	phone.drop()
	<-first.Done()
	time.Sleep(50 * time.Millisecond)
	phone.set(false, "10.42.0.77")
	waitLive(t, d.mgr, serial, 2*time.Second)

	if p, _ := d.wirelessStore.Get(serial); p.Host != "10.42.0.77" {
		t.Fatalf("stored host = %q, want the new address 10.42.0.77", p.Host)
	}
	phone.mu.Lock()
	last := phone.dialHost[len(phone.dialHost)-1]
	phone.mu.Unlock()
	if last != "10.42.0.77" {
		t.Fatalf("redialed %q, want 10.42.0.77", last)
	}
}

// wireless.Kick (e.g. from a resume hook) reaches the daemon and redials at once; it
// also starts a loop for a paired phone that had none (never connected this run).
func TestWirelessKickRedialsAtOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setWirelessRetryTiming(t, 10*time.Millisecond, 5*time.Second, 5*time.Second, 0)
	const serial = "tx-5ef9ab29ddd4"
	d, phone := newGatedPhoneDaemon(t, ctx, serial)
	d.runWirelessWatch(ctx)
	for len(wireless.Kicks()) > 0 { // drop a kick left by another test
		<-wireless.Kicks()
	}

	// Never connected, no loop running: a Kick must start one.
	start := time.Now()
	wireless.Kick("resume")
	waitLive(t, d.mgr, serial, 2*time.Second)
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Fatalf("kick-to-connected %v, want immediate", took)
	}

	// Drop with the phone away: the loop backs off to 5 s; a Kick resets it.
	s := d.mgr.BySerial(serial)
	phone.set(true, "10.42.0.50")
	phone.drop()
	<-s.Done()
	time.Sleep(100 * time.Millisecond)
	phone.set(false, "10.42.0.50")
	start = time.Now()
	wireless.Kick("resume")
	waitLive(t, d.mgr, serial, 2*time.Second)
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Fatalf("kick-to-reconnected %v, want immediate", took)
	}
}

func TestNextWirelessRetryDelayCapped(t *testing.T) {
	d := wirelessRetryFirst
	for range 50 {
		d = nextWirelessRetryDelay(d)
		if d < wirelessRetryMin*9/10 || d > wirelessRetryMax*11/10 {
			t.Fatalf("delay %v outside [%v, %v] +-10%%", d, wirelessRetryMin, wirelessRetryMax)
		}
	}
	if wirelessRetryMax > 3*time.Second || wirelessRetryWindow != 0 {
		t.Fatalf("production cap %v window %v, want <= 3 s and never give up", wirelessRetryMax, wirelessRetryWindow)
	}
}
