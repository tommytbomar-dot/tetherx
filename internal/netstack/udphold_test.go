package netstack

import (
	"bytes"
	"context"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/transport"
	"github.com/tetherx/tetherx/internal/uplink"
)

// holdPhone is a fake Forward phone: it answers the handshake and pings, echoes UDP
// datagrams prefixed with its tag, and accepts TCP opens.
type holdPhone struct {
	sess      *session.Session
	phoneLink transport.Link
	tcpOpens  atomic.Int32
}

func startHoldPhone(t *testing.T, ctx context.Context, mgr *session.Manager, serial, tag string) *holdPhone {
	t.Helper()
	linkPC, linkPhone := newPipeLinkPair(serial)
	p := &holdPhone{phoneLink: linkPhone}
	var wmu sync.Mutex
	send := func(f proto.Frame) {
		wmu.Lock()
		defer wmu.Unlock()
		var buf bytes.Buffer
		_ = proto.EncodeFrame(&buf, f)
		_, _ = linkPhone.Write(buf.Bytes())
	}
	go func() {
		for {
			f, err := proto.DecodeFrame(linkPhone)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, _ := proto.DecodeHello(f.Payload)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{Version: proto.Version, DeviceID: hp.DeviceID, Mode: hp.Mode, Status: "ok"})
				send(ack)
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				send(proto.EncodePing(proto.TypePong, ts))
			case proto.TypeUDPDatagram:
				if u, err := proto.DecodeUDPDatagram(f); err == nil {
					resp, _ := proto.EncodeUDPDatagram(f.StreamID, proto.UDPDatagramPayload{
						SrcPort: u.DstPort, DstIP: u.DstIP, DstPort: u.SrcPort,
						Data: append([]byte(tag+":"), u.Data...),
					})
					send(resp)
				}
			case proto.TypeTCPOpen:
				p.tcpOpens.Add(1)
				send(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{StatusCode: 0, InitialWindow: proto.InitialWindow}))
			}
		}
	}()
	p.sess = session.New(linkPC, session.Options{
		DeviceID: serial, Mode: "forward",
		IPv4:              netip.MustParseAddr("10.214.0.10"),
		KeepaliveInterval: 500 * time.Millisecond, DeadTimeout: 3 * time.Second,
	})
	if err := mgr.Register(p.sess); err != nil {
		t.Fatal(err)
	}
	go func() { _ = p.sess.Start(ctx) }()
	waitSessionConnected(t, p.sess)
	t.Cleanup(func() { _ = linkPC.Close(); _ = linkPhone.Close() })
	return p
}

// kill drops the phone link (the session sees its transport die).
func (p *holdPhone) kill(t *testing.T) {
	t.Helper()
	_ = p.phoneLink.Close()
	select {
	case <-p.sess.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("session did not notice its link closing")
	}
}

func newHoldStack(t *testing.T, mgr *session.Manager) (*Stack, chan []byte, *uplink.Gate) {
	t.Helper()
	stk, err := New(Config{}, mgr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stk.Close)
	gate := uplink.NewGate(0, 5*time.Second)
	gate.SetOpen(true)
	stk.SetUplinkGate(gate)
	tunOut := make(chan []byte, 256)
	stk.AttachTUN(chanWriter(tunOut))
	return stk, tunOut, gate
}

func nextUDP(t *testing.T, tunOut chan []byte, wait time.Duration) (string, bool) {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case pkt := <-tunOut:
			if len(pkt) >= 28 && pkt[9] == 17 {
				_, _, payload := parseIPv4UDPPacket(t, pkt)
				return string(payload), true
			}
		case <-deadline:
			return "", false
		}
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestForwardUDPWaitsAtGateAndFlushesInOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	mgr := session.NewManager(nil)
	stk, tunOut, gate := newHoldStack(t, mgr)

	pc, dst := netip.MustParseAddr("10.214.0.1"), netip.MustParseAddr("142.250.80.46")
	for _, d := range []string{"q1", "q2", "q3"} { // QUIC-like flow to :443, no phone yet
		stk.InjectForwardPacket(buildIPv4UDPPacket(pc, dst, 50443, 443, []byte(d)))
	}
	waitFor(t, "flow waiting at the gate", func() bool { return gate.Waiters() == 1 })
	if got, ok := nextUDP(t, tunOut, 100*time.Millisecond); ok {
		t.Fatalf("reply %q before any phone was up", got)
	}

	startHoldPhone(t, ctx, mgr, "hold-a", "A")
	gate.Notify()
	for _, want := range []string{"A:q1", "A:q2", "A:q3"} {
		got, ok := nextUDP(t, tunOut, 2*time.Second)
		if !ok || got != want {
			t.Fatalf("held datagram: got %q (ok=%v), want %q", got, ok, want)
		}
	}
}

func TestForwardUDPRehomesWhenPhoneDrops(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	mgr := session.NewManager(nil)
	stk, tunOut, gate := newHoldStack(t, mgr)

	a := startHoldPhone(t, ctx, mgr, "rehome-a", "A")
	pc, dst := netip.MustParseAddr("10.214.0.1"), netip.MustParseAddr("142.250.80.46")
	stk.InjectForwardPacket(buildIPv4UDPPacket(pc, dst, 50444, 443, []byte("x1")))
	if got, _ := nextUDP(t, tunOut, 2*time.Second); got != "A:x1" {
		t.Fatalf("got %q, want A:x1", got)
	}
	flowsBefore := stk.ActiveFlows()

	a.kill(t)
	// Same 5-tuple, no phone: the flow is unbound (not closed) and waits.
	stk.InjectForwardPacket(buildIPv4UDPPacket(pc, dst, 50444, 443, []byte("x2")))
	waitFor(t, "re-homing flow waiting at the gate", func() bool { return gate.Waiters() == 1 })

	startHoldPhone(t, ctx, mgr, "rehome-b", "B")
	gate.Notify()
	if got, _ := nextUDP(t, tunOut, 2*time.Second); got != "B:x2" {
		t.Fatalf("after re-home got %q, want B:x2", got)
	}
	stk.InjectForwardPacket(buildIPv4UDPPacket(pc, dst, 50444, 443, []byte("x3")))
	if got, _ := nextUDP(t, tunOut, 2*time.Second); got != "B:x3" {
		t.Fatalf("got %q, want B:x3", got)
	}
	after := stk.ActiveFlows()
	if len(flowsBefore) != 1 || len(after) != 1 || after[0].ID != flowsBefore[0].ID || after[0].Serial != "rehome-b" {
		t.Fatalf("flow not re-homed in place: before=%+v after=%+v", flowsBefore, after)
	}
}

func TestForwardUDPClosedGateFailsFast(t *testing.T) {
	mgr := session.NewManager(nil)
	stk, tunOut, gate := newHoldStack(t, mgr)
	gate.SetOpen(false)
	stk.InjectForwardPacket(buildIPv4UDPPacket(netip.MustParseAddr("10.214.0.1"), netip.MustParseAddr("1.2.3.4"), 50445, 443, []byte("z")))
	waitFor(t, "flow dropped", func() bool { return len(stk.ActiveFlows()) == 0 })
	if gate.Waiters() != 0 {
		t.Fatal("flow waited at a closed gate")
	}
	if got, ok := nextUDP(t, tunOut, 50*time.Millisecond); ok {
		t.Fatalf("unexpected reply %q", got)
	}
}

func TestUDPHoldQueueDropsOldest(t *testing.T) {
	var q udpHoldQueue
	for i := 0; i < udpHoldMaxPackets+10; i++ {
		q.push([]byte{byte(i)})
	}
	pkts := q.take()
	if len(pkts) != udpHoldMaxPackets || pkts[0][0] != 10 || q.dropped != 10 {
		t.Fatalf("len=%d first=%d dropped=%d", len(pkts), pkts[0][0], q.dropped)
	}
	big := make([]byte, 100<<10)
	q.push(big)
	q.push(big)
	q.push(big) // 300 KB > 256 KB: the first is dropped
	if pkts := q.take(); len(pkts) != 2 {
		t.Fatalf("byte cap: kept %d", len(pkts))
	}
	q.push(make([]byte, udpHoldMaxBytes+1))
	if len(q.take()) != 0 {
		t.Fatal("oversized datagram queued")
	}
}

// The hold-down delays the SYN-ACK of a new TCP connect until a phone is up.
func TestForwardTCPSynAckDelayedUntilPhone(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	mgr := session.NewManager(nil)
	stk, tunOut, gate := newHoldStack(t, mgr)

	pc, dst := netip.MustParseAddr("10.214.0.1"), netip.MustParseAddr("93.184.216.34")
	stk.InjectForwardPacket(buildIPv4TCPPacket(pc, dst, 41000, 80, 5000, 0, tcpFlagSYN, nil))
	waitFor(t, "connect waiting at the gate", func() bool { return gate.Waiters() == 1 })
	select {
	case pkt := <-tunOut:
		_, _, _, _, flags, _ := parseIPv4TCPPacket(t, pkt)
		t.Fatalf("got TCP flags 0x%02x before a phone was up (want no SYN-ACK/RST yet)", flags)
	case <-time.After(200 * time.Millisecond):
	}

	p := startHoldPhone(t, ctx, mgr, "syn-a", "A")
	gate.Notify()
	select {
	case pkt := <-tunOut:
		sport, dport, _, ack, flags, _ := parseIPv4TCPPacket(t, pkt)
		if flags&(tcpFlagSYN|tcpFlagACK) != tcpFlagSYN|tcpFlagACK || sport != 80 || dport != 41000 || ack != 5001 {
			t.Fatalf("want SYN-ACK 80->41000 ack 5001, got flags 0x%02x %d->%d ack %d", flags, sport, dport, ack)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no SYN-ACK after the phone came up")
	}
	if p.tcpOpens.Load() != 1 {
		t.Fatalf("phone saw %d TCP opens, want 1", p.tcpOpens.Load())
	}
}
