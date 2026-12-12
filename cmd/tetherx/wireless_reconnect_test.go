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
	"github.com/tetherx/tetherx/internal/license"
	"github.com/tetherx/tetherx/internal/netstack"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/transport"
	"github.com/tetherx/tetherx/internal/transport/wireless"
)

// fakeWifiPhone stands in for a paired phone reachable over Wi-Fi.
type fakeWifiPhone struct {
	mu        sync.Mutex
	reachable bool
	dialErr   error
	probes    []time.Time
	dials     int
	phoneEnds []net.Conn
}

func (f *fakeWifiPhone) probe(_ context.Context, peer wireless.Peer) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.probes = append(f.probes, time.Now())
	return peer.Host, f.reachable
}

func (f *fakeWifiPhone) dial(_ context.Context, peer wireless.Peer) (transport.Link, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dials++
	if f.dialErr != nil {
		return nil, f.dialErr
	}
	c1, c2 := net.Pipe()
	f.phoneEnds = append(f.phoneEnds, c2)
	go serveMockAOAPeer(c2)
	return &cliTestLink{Conn: c1, kind: transport.KindWireless, serial: peer.DeviceID}, nil
}

// drop cuts the Wi-Fi link from the phone side, like a dead weak link.
func (f *fakeWifiPhone) drop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.phoneEnds {
		_ = c.Close()
	}
	f.phoneEnds = nil
}

func (f *fakeWifiPhone) counts() (probes, dials int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.probes), f.dials
}

func newWifiReconnectTestDaemon(t *testing.T, ctx context.Context, serial string) (*daemonRuntime, *fakeWifiPhone) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	mgr := session.NewManager(nil)
	d := newDaemonRuntime(cfg, config.Paths{StateDir: dir}, mgr, nil, nil, nil, nil, netstack.Config{}, "")
	d.licenseStore = license.NewUnlockedForTest()
	d.runCtx = ctx
	if d.wirelessStore == nil {
		st, err := wireless.NewStore(filepath.Join(dir, "wireless_peers.json"))
		if err != nil {
			t.Fatal(err)
		}
		d.wirelessStore = st
	}
	peer := wireless.Peer{DeviceID: serial, Name: "SM-S938U", Host: "10.42.0.50", Port: wireless.DefaultPort,
		Fingerprint: "fp", ClientID: "cid", ClientSecret: "secret"}
	if err := d.wirelessStore.Upsert(peer); err != nil {
		t.Fatal(err)
	}
	phone := &fakeWifiPhone{reachable: true}
	d.wirelessProbeFn = phone.probe
	d.wirelessDialFn = phone.dial
	d.devMu.Lock()
	d.wirelessObserved[serial] = peer
	d.devMu.Unlock()
	t.Cleanup(func() {
		phone.drop()
		d.closeAllSessions()
		d.wg.Wait()
	})
	return d, phone
}

// setWirelessRetryTiming shrinks the reconnect schedule for a test.
func setWirelessRetryTiming(t *testing.T, first, minGap, maxGap, window time.Duration) {
	t.Helper()
	of, omin, omax, ow := wirelessRetryFirst, wirelessRetryMin, wirelessRetryMax, wirelessRetryWindow
	wirelessRetryFirst, wirelessRetryMin, wirelessRetryMax, wirelessRetryWindow = first, minGap, maxGap, window
	t.Cleanup(func() {
		wirelessRetryFirst, wirelessRetryMin, wirelessRetryMax, wirelessRetryWindow = of, omin, omax, ow
	})
}

func waitLive(t *testing.T, mgr *session.Manager, serial string, within time.Duration) *session.Session {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if s := mgr.BySerial(serial); s != nil && !s.IsClosed() && s.Stats().Connected {
			return s
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s not connected within %v", serial, within)
	return nil
}

// After a Wi-Fi session drops, the phone is redialed right away (no periodic scan is
// running in this test at all), with the weak-link session timing.
func TestWirelessDropReconnectsPromptly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setWirelessRetryTiming(t, 10*time.Millisecond, 2*time.Second, 5*time.Second, time.Minute)
	const serial = "tx-5ef9ab29ddd4"
	d, phone := newWifiReconnectTestDaemon(t, ctx, serial)

	if err := d.tryConnect(ctx, serial, "", "wifi", false); err != nil {
		t.Fatal(err)
	}
	first := waitLive(t, d.mgr, serial, 2*time.Second)

	start := time.Now()
	phone.drop()
	select {
	case <-first.Done():
	case <-time.After(time.Second):
		t.Fatal("dropped session did not close")
	}
	second := waitLive(t, d.mgr, serial, time.Second)
	if second == first {
		t.Fatal("still on the dropped session")
	}
	if took := time.Since(start); took > 900*time.Millisecond {
		t.Fatalf("reconnect took %v, want well under the 3 s scan interval", took)
	}
	if _, dials := phone.counts(); dials != 2 {
		t.Fatalf("dials = %d, want 2 (initial + one reconnect)", dials)
	}
	// The loop stops once the phone is back: no further probes.
	p, _ := phone.counts()
	time.Sleep(100 * time.Millisecond)
	if p2, _ := phone.counts(); p2 != p {
		t.Fatalf("reconnect loop kept probing after reconnect: %d -> %d", p, p2)
	}
}

// While the phone stays unreachable the loop backs off (never faster than the minimum
// gap), gives up after its window, and failed connects are logged once, not per try.
func TestWirelessReconnectBacksOffAndLogsFailuresRateLimited(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setWirelessRetryTiming(t, 10*time.Millisecond, 60*time.Millisecond, 120*time.Millisecond, 700*time.Millisecond)
	const serial = "tx-5ef9ab29ddd4"
	d, phone := newWifiReconnectTestDaemon(t, ctx, serial)
	if err := d.tryConnect(ctx, serial, "", "wifi", false); err != nil {
		t.Fatal(err)
	}
	waitLive(t, d.mgr, serial, 2*time.Second)

	phone.mu.Lock()
	phone.dialErr = errors.New("wireless: dial 10.42.0.50:17421: i/o timeout") // probe ok, dial fails
	phone.mu.Unlock()
	phone.drop()

	deadline := time.Now().Add(3 * time.Second)
	for {
		d.devMu.Lock()
		running := d.wirelessRetrying[serial] != nil
		d.devMu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reconnect loop did not give up after its window")
		}
		time.Sleep(10 * time.Millisecond)
	}
	d.wg.Wait()

	phone.mu.Lock()
	probes := append([]time.Time(nil), phone.probes...)
	dials := phone.dials
	phone.mu.Unlock()
	if len(probes) < 4 || len(probes) > 12 {
		t.Fatalf("probes = %d over a 700 ms window with 60-120 ms gaps", len(probes))
	}
	for i := 2; i < len(probes); i++ {
		if gap := probes[i].Sub(probes[i-1]); gap < 50*time.Millisecond {
			t.Fatalf("probe %d only %v after the previous one (min gap 60 ms)", i, gap)
		}
	}
	if dials < 3 {
		t.Fatalf("dials = %d, want a redial per reachable probe", dials)
	}
	var warns []string
	for _, e := range d.recentLogs(0) {
		if e.Level == "warn" && strings.Contains(e.Message, "connect "+serial) {
			warns = append(warns, e.Message)
		}
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "i/o timeout") {
		t.Fatalf("want exactly one rate-limited failure log, got %q", warns)
	}
}

// 'tetherx down' and unpairing stop the reconnect loop.
func TestWirelessReconnectRespectsDownAndUnpair(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setWirelessRetryTiming(t, 10*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond, time.Minute)
	const serial = "tx-5ef9ab29ddd4"
	d, phone := newWifiReconnectTestDaemon(t, ctx, serial)
	if err := d.tryConnect(ctx, serial, "", "wifi", false); err != nil {
		t.Fatal(err)
	}
	waitLive(t, d.mgr, serial, 2*time.Second)

	if err := d.downDevice(ctx, serial); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if s := d.mgr.BySerial(serial); s != nil {
		t.Fatal("phone reconnected after 'tetherx down'")
	}
	if _, dials := phone.counts(); dials != 1 {
		t.Fatalf("dials after down = %d, want 1", dials)
	}

	// Bring it back, then unpair: the loop must stop instead of redialing.
	d.devMu.Lock()
	delete(d.suppressed, serial)
	d.devMu.Unlock()
	if err := d.tryConnect(ctx, serial, "", "wifi", false); err != nil {
		t.Fatal(err)
	}
	waitLive(t, d.mgr, serial, 2*time.Second)
	if err := d.removeWirelessPeer(serial); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if s := d.mgr.BySerial(serial); s != nil {
		t.Fatal("unpaired phone reconnected")
	}
	d.devMu.Lock()
	running := d.wirelessRetrying[serial] != nil
	d.devMu.Unlock()
	if running {
		t.Fatal("reconnect loop still running for an unpaired phone")
	}
}

// A scan that missed a phone (probe failed) must not close a session that connected
// after the scan looked, e.g. one a reconnect retry just brought up.
func TestWirelessScanKeepsSessionConnectedMeanwhile(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const serial = "tx-5ef9ab29ddd4"
	d, _ := newWifiReconnectTestDaemon(t, ctx, serial)
	d.devMu.Lock()
	gen := d.wirelessGen
	d.devMu.Unlock()
	if err := d.tryConnect(ctx, serial, "", "wifi", false); err != nil {
		t.Fatal(err)
	}
	sess := waitLive(t, d.mgr, serial, 2*time.Second)
	d.handleWirelessSnapshot(ctx, map[string]wireless.Peer{}, gen, nil) // stale scan: phone absent
	if sess.IsClosed() || d.mgr.BySerial(serial) != sess {
		t.Fatal("stale scan closed a live Wi-Fi session")
	}
	d.devMu.Lock()
	_, observed := d.wirelessObserved[serial]
	d.devMu.Unlock()
	if !observed {
		t.Fatal("live Wi-Fi phone dropped from the observed set")
	}
}

// Wi-Fi sessions ride out long silences (weak link), while bonding stops sending new
// connections after 5 s; USB keeps the session defaults.
func TestWirelessSessionTiming(t *testing.T) {
	ka, dead := sessionTimingFor(transport.KindWireless)
	if ka != 2*time.Second || dead < 20*time.Second || dead > 30*time.Second {
		t.Fatalf("wifi timing = %v / %v, want 2 s keepalive and 20-30 s dead timeout", ka, dead)
	}
	if ka, dead := sessionTimingFor(transport.KindADB); ka != 0 || dead != 0 {
		t.Fatalf("adb timing = %v / %v, want session defaults", ka, dead)
	}
}

// A phone that reconnects and drops again before its reconnect loop looked again is
// still retried right away, not after the loop's current backoff.
func TestWirelessSecondDropWhileLoopRunningRetriesAtOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setWirelessRetryTiming(t, 10*time.Millisecond, 2*time.Second, 2*time.Second, time.Minute)
	const serial = "tx-5ef9ab29ddd4"
	d, phone := newWifiReconnectTestDaemon(t, ctx, serial)
	if err := d.tryConnect(ctx, serial, "", "wifi", false); err != nil {
		t.Fatal(err)
	}
	s1 := waitLive(t, d.mgr, serial, 2*time.Second)
	phone.drop()
	<-s1.Done()
	s2 := waitLive(t, d.mgr, serial, time.Second) // loop now sleeping 2 s before its next look
	start := time.Now()
	phone.drop()
	<-s2.Done()
	s3 := waitLive(t, d.mgr, serial, time.Second)
	if s3 == s2 {
		t.Fatal("still on the dropped session")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("second reconnect took %v, want an immediate retry", took)
	}
}
