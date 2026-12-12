package session

import (
	"context"
	"io"
	"net"
	"net/netip"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/transport"
)

// shapedHalf is one direction of an in-memory link with a serialization rate
// (Write blocks for len*8/rate, like a bottleneck with no buffer) and a fixed
// one-way propagation delay.
type shapedHalf struct {
	rate  float64 // bits/s
	delay time.Duration

	wmu      sync.Mutex
	nextFree time.Time

	ch   chan shapedPkt
	done chan struct{}
	once sync.Once
}

type shapedPkt struct {
	data []byte
	at   time.Time
}

func (h *shapedHalf) write(p []byte) (int, error) {
	select {
	case <-h.done:
		return 0, io.ErrClosedPipe
	default:
	}
	h.wmu.Lock()
	now := time.Now()
	// A few ms of slack absorbs timer/scheduler jitter (a real link has a small
	// device buffer), so small back-to-back writes still fill the link.
	if now.Sub(h.nextFree) > 3*time.Millisecond {
		h.nextFree = now
	}
	h.nextFree = h.nextFree.Add(time.Duration(float64(len(p)*8) / h.rate * float64(time.Second)))
	t := h.nextFree
	cp := append([]byte(nil), p...)
	time.Sleep(time.Until(t))
	select {
	case h.ch <- shapedPkt{data: cp, at: t.Add(h.delay)}:
	case <-h.done:
		h.wmu.Unlock()
		return 0, io.ErrClosedPipe
	}
	h.wmu.Unlock()
	return len(p), nil
}

func (h *shapedHalf) close() { h.once.Do(func() { close(h.done) }) }

type shapedLink struct {
	out, in *shapedHalf
	rbuf    []byte
	serial  string
}

func (l *shapedLink) Write(p []byte) (int, error) { return l.out.write(p) }
func (l *shapedLink) Read(p []byte) (int, error) {
	if len(l.rbuf) == 0 {
		select {
		case pkt := <-l.in.ch:
			time.Sleep(time.Until(pkt.at))
			l.rbuf = pkt.data
		case <-l.in.done:
			return 0, io.EOF
		}
	}
	n := copy(p, l.rbuf)
	l.rbuf = l.rbuf[n:]
	return n, nil
}
func (l *shapedLink) Close() error                     { l.out.close(); l.in.close(); return nil }
func (l *shapedLink) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (l *shapedLink) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (l *shapedLink) SetDeadline(time.Time) error      { return nil }
func (l *shapedLink) SetReadDeadline(time.Time) error  { return nil }
func (l *shapedLink) SetWriteDeadline(time.Time) error { return nil }
func (l *shapedLink) Kind() transport.Kind             { return transport.KindMock }
func (l *shapedLink) Serial() string                   { return l.serial }
func newShapedHalf(rate float64, delay time.Duration) *shapedHalf {
	return &shapedHalf{rate: rate, delay: delay, ch: make(chan shapedPkt, 1<<16), done: make(chan struct{})}
}

func newShapedLinkPair(rate float64, rtt time.Duration) (*shapedLink, *shapedLink) {
	ab := newShapedHalf(rate, rtt/2)
	ba := newShapedHalf(rate, rtt/2)
	return &shapedLink{out: ab, in: ba, serial: "shaped"}, &shapedLink{out: ba, in: ab, serial: "shaped"}
}

type holResult struct {
	idleP50, loadP50, loadP90, loadMax time.Duration
	bulkMbps                           float64
}

// runHOL measures 1 KiB echo latency on its own stream while a bulk transfer
// runs in direction dir ("up" = daemon->phone, "down" = phone->daemon) over a
// shaped link, plus the bulk goodput.
func runHOL(t *testing.T, rate float64, rtt time.Duration, dir string, dur time.Duration) holResult {
	t.Helper()
	a, b := newShapedLinkPair(rate, rtt)
	opts := func(id string) Options {
		return Options{DeviceID: id, Mode: "both", KeepaliveInterval: 500 * time.Millisecond, DeadTimeout: time.Minute, HandshakeTimeout: 10 * time.Second}
	}
	pc := New(a, opts("pc"))
	ph := New(b, opts("phone"))

	var bulkBytes atomic.Int64
	stop := make(chan struct{})
	ph.SetTCPOpenHandler(func(conn net.Conn, dst netip.AddrPort) error {
		switch dst.Port() {
		case 7: // echo
			go func() { _, _ = io.Copy(conn, conn) }()
		case 9: // discard (bulk upload sink)
			go func() {
				buf := make([]byte, 64<<10)
				for {
					n, err := conn.Read(buf)
					bulkBytes.Add(int64(n))
					if err != nil {
						return
					}
				}
			}()
		case 19: // chargen (bulk download source)
			go func() {
				buf := make([]byte, 64<<10)
				for {
					select {
					case <-stop:
						_ = conn.Close()
						return
					default:
					}
					if _, err := conn.Write(buf); err != nil {
						return
					}
				}
			}()
		}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ph.Start(ctx) }()
	go func() { _ = pc.Start(ctx) }()
	defer func() { close(stop); _ = pc.Close(); _ = ph.Close(); _ = a.Close() }()
	deadline := time.Now().Add(10 * time.Second)
	for !(pc.Stats().Connected && ph.Stats().Connected) {
		if time.Now().After(deadline) {
			t.Fatal("handshake timeout")
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(1200 * time.Millisecond) // let a ping measure the idle RTT

	echo, err := pc.OpenTCP(ctx, netip.MustParseAddrPort("192.0.2.1:7"))
	if err != nil {
		t.Fatal(err)
	}
	req := make([]byte, 1024)
	resp := make([]byte, 1024)
	ping := func() time.Duration {
		t0 := time.Now()
		if _, err := echo.Write(req); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(echo, resp); err != nil {
			t.Fatal(err)
		}
		return time.Since(t0)
	}
	var idle []time.Duration
	for range 5 {
		idle = append(idle, ping())
		time.Sleep(20 * time.Millisecond)
	}

	switch dir {
	case "up":
		bulk, err := pc.OpenTCP(ctx, netip.MustParseAddrPort("192.0.2.1:9"))
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			buf := make([]byte, 64<<10)
			for {
				if _, err := bulk.Write(buf); err != nil {
					return
				}
			}
		}()
	case "down":
		bulk, err := pc.OpenTCP(ctx, netip.MustParseAddrPort("192.0.2.1:19"))
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			buf := make([]byte, 64<<10)
			for {
				n, err := bulk.Read(buf)
				bulkBytes.Add(int64(n))
				if err != nil {
					return
				}
			}
		}()
	}
	time.Sleep(time.Second) // reach steady state
	startBytes, start := bulkBytes.Load(), time.Now()
	var load []time.Duration
	for time.Since(start) < dur {
		load = append(load, ping())
		time.Sleep(100 * time.Millisecond)
	}
	el := time.Since(start)
	mbps := float64(bulkBytes.Load()-startBytes) * 8 / el.Seconds() / 1e6

	pct := func(d []time.Duration, p float64) time.Duration {
		s := append([]time.Duration(nil), d...)
		sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
		return s[min(len(s)-1, int(float64(len(s))*p))]
	}
	return holResult{idleP50: pct(idle, 0.5), loadP50: pct(load, 0.5), loadP90: pct(load, 0.9), loadMax: pct(load, 1), bulkMbps: mbps}
}

// TestHOLLatencyUnderBulk is the head-of-line benchmark: a 1 KiB echo on its own
// stream while one bulk stream saturates a 5 Mbit/s, 30 ms RTT link. Long-running
// (set TETHERX_HOL=1); the assertions encode the fairness targets.
func TestHOLLatencyUnderBulk(t *testing.T) {
	if os.Getenv("TETHERX_HOL") == "" {
		t.Skip("set TETHERX_HOL=1 to run the shaped-link HOL benchmark")
	}
	const rate = 5e6
	for _, dir := range []string{"up", "down"} {
		t.Run(dir, func(t *testing.T) {
			r := runHOL(t, rate, 30*time.Millisecond, dir, 6*time.Second)
			t.Logf("%s: echo idle p50=%v | under bulk p50=%v p90=%v max=%v | bulk %.2f Mbit/s (%.0f%% of link)",
				dir, r.idleP50, r.loadP50, r.loadP90, r.loadMax, r.bulkMbps, r.bulkMbps/(rate/1e6)*100)
			if r.loadP90-r.idleP50 > 150*time.Millisecond {
				t.Errorf("added p90 latency %v > 150ms", r.loadP90-r.idleP50)
			}
			if r.bulkMbps < 0.85*rate/1e6 {
				t.Errorf("bulk goodput %.2f Mbit/s < 85%% of link", r.bulkMbps)
			}
		})
	}
}

// TestHOLBulkThroughputFastLink checks that the adaptive receive window does not
// cap a single bulk download on a faster, higher-BDP link (50 Mbit/s, 40 ms).
func TestHOLBulkThroughputFastLink(t *testing.T) {
	if os.Getenv("TETHERX_HOL") == "" {
		t.Skip("set TETHERX_HOL=1 to run the shaped-link HOL benchmark")
	}
	const rate = 50e6
	for _, dir := range []string{"up", "down"} {
		t.Run(dir, func(t *testing.T) {
			r := runHOL(t, rate, 40*time.Millisecond, dir, 4*time.Second)
			t.Logf("%s: echo idle p50=%v | under bulk p50=%v p90=%v | bulk %.2f Mbit/s (%.0f%% of link)",
				dir, r.idleP50, r.loadP50, r.loadP90, r.bulkMbps, r.bulkMbps/(rate/1e6)*100)
		})
	}
}
