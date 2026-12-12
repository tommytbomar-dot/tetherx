package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/proto"
)

// resumePair is a daemon Session and a phone-role Session over one in-memory link.
type resumePair struct {
	daemon, phone *Session
	link          [2]io.Closer
	done          chan struct{}
}

func resumeCaps() []string { return []string{"forward", "reverse", "lan", "ipv6", proto.CapResume} }

func startResumePair(t *testing.T, serial string, dv, pv *ResumeVault, phoneCaps []string, token string, onOpen func(net.Conn, netip.AddrPort) error) *resumePair {
	t.Helper()
	ld, lp := newPipeLinkPair(serial, serial)
	cfg := ResumeConfig{Enabled: true, Window: 5 * time.Second}
	d := New(ld, Options{DeviceID: serial, Resume: cfg, ResumeVault: dv, KeepaliveInterval: 50 * time.Millisecond, DeadTimeout: 5 * time.Second})
	p := New(lp, Options{DeviceID: "tx-0123456789abcdef", Capabilities: phoneCaps, Resume: cfg, ResumeVault: pv,
		resumeClient: true, resumeClientToken: token, KeepaliveInterval: 50 * time.Millisecond, DeadTimeout: 5 * time.Second})
	if onOpen != nil {
		p.SetTCPOpenHandler(onOpen)
	}
	rp := &resumePair{daemon: d, phone: p, link: [2]io.Closer{ld, lp}, done: make(chan struct{})}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = d.Start(context.Background()) }()
	go func() { defer wg.Done(); _ = p.Start(context.Background()) }()
	go func() { wg.Wait(); close(rp.done) }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := d.waitReady(ctx); err != nil {
		t.Fatalf("daemon ready: %v", err)
	}
	if err := p.waitReady(ctx); err != nil {
		t.Fatalf("phone ready: %v", err)
	}
	return rp
}

// cut drops the transport (like a Wi-Fi loss) and waits until both sessions ended.
func (rp *resumePair) cut(t *testing.T) {
	t.Helper()
	_ = rp.link[0].Close()
	_ = rp.link[1].Close()
	select {
	case <-rp.done:
	case <-time.After(3 * time.Second):
		t.Fatal("sessions did not end after cut")
	}
}

func pattern(seed byte, n int) []byte {
	b := make([]byte, n)
	x := uint32(seed) + 1
	for i := range b {
		x = x*1664525 + 1013904223
		b[i] = byte(x >> 24)
	}
	return b
}

func resumeWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestResumeE2ECutBothDirections cuts the link mid-transfer in both directions,
// reconnects on a NEW link with a different serial (USB -> Wi-Fi), and checks the
// streams deliver every byte exactly once and in order.
func TestResumeE2ECutBothDirections(t *testing.T) {
	const size = 3 << 20
	up := pattern(1, size)   // daemon -> phone
	down := pattern(2, size) // phone -> daemon
	dv := NewResumeVault(ResumeConfig{Enabled: true, Window: 5 * time.Second})
	pv := NewResumeVault(ResumeConfig{Enabled: true, Window: 5 * time.Second})

	var mu sync.Mutex
	var phoneGot bytes.Buffer
	phoneDone := make(chan error, 2)
	onOpen := func(c net.Conn, _ netip.AddrPort) error {
		go func() {
			buf := make([]byte, 37*1024)
			for {
				n, err := c.Read(buf)
				mu.Lock()
				phoneGot.Write(buf[:n])
				mu.Unlock()
				if err == io.EOF {
					phoneDone <- nil
					return
				}
				if err != nil {
					phoneDone <- err
					return
				}
			}
		}()
		go func() {
			for off := 0; off < len(down); {
				n := min(50_000, len(down)-off)
				if _, err := c.Write(down[off : off+n]); err != nil {
					phoneDone <- err
					return
				}
				off += n
			}
			phoneDone <- c.(interface{ CloseWrite() error }).CloseWrite()
		}()
		return nil
	}

	rp := startResumePair(t, "usb-ABC", dv, pv, resumeCaps(), "", onOpen)
	if !rp.daemon.resumeActive() || !rp.phone.resumeActive() {
		t.Fatal("resume not negotiated")
	}
	conn, err := rp.daemon.OpenTCP(context.Background(), netip.MustParseAddrPort("93.184.216.34:443"))
	if err != nil {
		t.Fatal(err)
	}
	daemonDone := make(chan error, 2)
	var daemonGot bytes.Buffer
	var dmu sync.Mutex
	go func() {
		for off := 0; off < len(up); {
			n := min(40_000, len(up)-off)
			if _, err := conn.Write(up[off : off+n]); err != nil {
				daemonDone <- err
				return
			}
			off += n
		}
		daemonDone <- conn.(interface{ CloseWrite() error }).CloseWrite()
	}()
	go func() {
		buf := make([]byte, 29*1024)
		for {
			n, err := conn.Read(buf)
			dmu.Lock()
			daemonGot.Write(buf[:n])
			dmu.Unlock()
			if err == io.EOF {
				daemonDone <- nil
				return
			}
			if err != nil {
				daemonDone <- err
				return
			}
		}
	}()

	got := func(m *sync.Mutex, b *bytes.Buffer) int { m.Lock(); defer m.Unlock(); return b.Len() }
	// Cut twice: once early, once later in the transfer, each on a fresh link.
	for i, at := range []int{256 << 10, 1 << 20} {
		resumeWaitFor(t, "progress", func() bool { return got(&mu, &phoneGot) >= at && got(&dmu, &daemonGot) >= at })
		token := rp.phone.res.token
		rp.cut(t)
		resumeWaitFor(t, "parking", func() bool { return dv.Parked() == 1 && pv.Parked() == 1 })
		if s := dv.Status(); s.ParkedStreams != 1 {
			t.Fatalf("parked streams = %d", s.ParkedStreams)
		}
		rp = startResumePair(t, []string{"wifi-10.0.0.2", "usb-XYZ"}[i], dv, pv, resumeCaps(), token, nil)
		if !rp.daemon.res.resumed {
			t.Fatalf("cut %d: session did not resume", i)
		}
	}
	for i := 0; i < 2; i++ {
		select {
		case err := <-daemonDone:
			if err != nil {
				t.Fatalf("daemon side: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("daemon side timeout")
		}
		select {
		case err := <-phoneDone:
			if err != nil {
				t.Fatalf("phone side: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("phone side timeout")
		}
	}
	if !bytes.Equal(phoneGot.Bytes(), up) {
		t.Fatalf("daemon->phone corrupted: got %d bytes want %d", phoneGot.Len(), len(up))
	}
	if !bytes.Equal(daemonGot.Bytes(), down) {
		t.Fatalf("phone->daemon corrupted: got %d bytes want %d", daemonGot.Len(), len(down))
	}
	if s := dv.Status(); s.ResumedTotal != 2 || s.ParkedSessions != 0 {
		t.Fatalf("status %+v", s)
	}
	_ = conn.Close()
	_ = rp.daemon.Close()
	_ = rp.phone.Close()
}

// TestResumeE2ECreditOwedWhileParked: the phone fills the daemon's whole receive
// window, the link drops, and the daemon app drains its buffer while the stream is
// parked. The TCP_WINDOW credit for those reads must reach the phone after the
// resume, or the phone never sends again and the stream stalls forever.
func TestResumeE2ECreditOwedWhileParked(t *testing.T) {
	data := pattern(3, int(maxRecvWindow)+512<<10) // phone -> daemon, more than one window
	dv := NewResumeVault(ResumeConfig{Enabled: true, Window: 5 * time.Second})
	pv := NewResumeVault(ResumeConfig{Enabled: true, Window: 5 * time.Second})

	phoneDone := make(chan error, 1)
	onOpen := func(c net.Conn, _ netip.AddrPort) error {
		go func() {
			if _, err := c.Write(data); err != nil {
				phoneDone <- err
				return
			}
			phoneDone <- c.(interface{ CloseWrite() error }).CloseWrite()
		}()
		return nil
	}
	rp := startResumePair(t, "usb-ABC", dv, pv, resumeCaps(), "", onOpen)
	conn, err := rp.daemon.OpenTCP(context.Background(), netip.MustParseAddrPort("93.184.216.34:443"))
	if err != nil {
		t.Fatal(err)
	}
	st := conn.(*tcpStream)
	window := int(st.rxGranted) // the adaptive window advertised in TCP_OPEN
	buffered := func() int { st.rxMu.Lock(); defer st.rxMu.Unlock(); return len(st.rxBuf) - st.rxOff }
	// The app has not read: the phone used the whole window and now waits for credit.
	resumeWaitFor(t, "window full", func() bool { return buffered() == window })

	token := rp.phone.res.token
	rp.cut(t)
	resumeWaitFor(t, "parking", func() bool { return dv.Parked() == 1 && pv.Parked() == 1 })
	if !st.isParked() {
		t.Fatal("daemon stream not parked")
	}
	// The app drains the buffer while parked: the credit it owes cannot be sent yet.
	got := make([]byte, 0, len(data))
	buf := make([]byte, window)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("drain while parked: %v", err)
	}
	got = append(got, buf...)
	if st.pendingAck.Load() == 0 {
		t.Fatal("no credit owed after draining while parked")
	}

	rp = startResumePair(t, "wifi-10.0.0.2", dv, pv, resumeCaps(), token, nil)
	if !rp.daemon.res.resumed {
		t.Fatal("session did not resume")
	}
	readDone := make(chan error, 1)
	go func() {
		for {
			n, err := conn.Read(buf)
			got = append(got, buf[:n]...)
			if err != nil {
				if err == io.EOF {
					err = nil
				}
				readDone <- err
				return
			}
		}
	}()
	select {
	case err := <-readDone:
		if err != nil {
			t.Fatalf("daemon read: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("stream stalled after resume: credit owed while parked never sent (pendingAck=%d)", st.pendingAck.Load())
	}
	select {
	case err := <-phoneDone:
		if err != nil {
			t.Fatalf("phone write: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("phone write timeout")
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("phone->daemon corrupted: got %d bytes want %d", len(got), len(data))
	}
	_ = conn.Close()
	_ = rp.daemon.Close()
	_ = rp.phone.Close()
}

// TestResumeE2EExpiry: the phone never comes back; parked streams reset after the window.
func TestResumeE2EExpiry(t *testing.T) {
	dv := NewResumeVault(ResumeConfig{Enabled: true, Window: 100 * time.Millisecond})
	pv := NewResumeVault(ResumeConfig{Enabled: true, Window: 100 * time.Millisecond})
	dv.v.cfg.Window, pv.v.cfg.Window = 100*time.Millisecond, 100*time.Millisecond
	accepted := make(chan net.Conn, 1)
	rp := startResumePair(t, "usb-ABC", dv, pv, resumeCaps(), "", func(c net.Conn, _ netip.AddrPort) error { accepted <- c; return nil })
	conn, err := rp.daemon.OpenTCP(context.Background(), netip.MustParseAddrPort("1.1.1.1:80"))
	if err != nil {
		t.Fatal(err)
	}
	<-accepted
	rp.cut(t)
	readErr := make(chan error, 1)
	go func() { _, err := conn.Read(make([]byte, 10)); readErr <- err }()
	select {
	case err := <-readErr:
		if !errors.Is(err, ErrResumeExpired) {
			t.Fatalf("read err = %v, want ErrResumeExpired", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("parked stream never expired")
	}
	if _, err := conn.Write([]byte("x")); err == nil {
		t.Fatal("write after expiry succeeded")
	}
	if s := dv.Status(); s.ExpiredTotal != 1 || s.ParkedSessions != 0 {
		t.Fatalf("status %+v", s)
	}
}

// TestResumeE2EOldPeer: a phone without "resume" gets today's behavior: no resume
// fields or capability in HELLO_ACK, and streams fail at once on link loss.
func TestResumeE2EOldPeer(t *testing.T) {
	dv := NewResumeVault(ResumeConfig{Enabled: true})
	pv := NewResumeVault(ResumeConfig{Enabled: true})
	accepted := make(chan net.Conn, 1)
	rp := startResumePair(t, "usb-ABC", dv, pv, nil, "", func(c net.Conn, _ netip.AddrPort) error { accepted <- c; return nil })
	if rp.daemon.resumeActive() || rp.phone.resumeActive() {
		t.Fatal("resume negotiated with an old peer")
	}
	if proto.HasCapability(rp.daemon.buildHelloAck().Capabilities, proto.CapResume) {
		t.Fatal("old peer saw resume capability")
	}
	conn, err := rp.daemon.OpenTCP(context.Background(), netip.MustParseAddrPort("1.1.1.1:80"))
	if err != nil {
		t.Fatal(err)
	}
	<-accepted
	if conn.(*tcpStream).rs != nil {
		t.Fatal("old-peer stream has resume state")
	}
	rp.cut(t)
	readErr := make(chan error, 1)
	go func() { _, err := conn.Read(make([]byte, 10)); readErr <- err }()
	select {
	case err := <-readErr:
		if err == nil {
			t.Fatal("read succeeded after cut")
		}
	case <-time.After(time.Second):
		t.Fatal("old-peer stream blocked instead of failing")
	}
	if dv.Parked() != 0 {
		t.Fatal("old-peer session parked")
	}
}
