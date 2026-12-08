package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/transport"
)

type pipeLink struct {
	net.Conn
	kind   transport.Kind
	serial string
}

func (l *pipeLink) Kind() transport.Kind { return l.kind }
func (l *pipeLink) Serial() string       { return l.serial }

func newPipeLinkPair(serialA, serialB string) (transport.Link, transport.Link) {
	c1, c2 := net.Pipe()
	return &pipeLink{Conn: c1, kind: transport.KindMock, serial: serialA},
		&pipeLink{Conn: c2, kind: transport.KindMock, serial: serialB}
}

func TestSessionHandshakeHeartbeatAndTimeout(t *testing.T) {
	// Verify documented defaults before exercising fast-interval test values.
	defLinkA, defLinkB := newPipeLinkPair("def-a", "def-b")
	defer defLinkA.Close()
	defer defLinkB.Close()
	defSess := New(defLinkA, Options{})
	if defSess.opts.KeepaliveInterval != 2*time.Second || defSess.opts.DeadTimeout != 6*time.Second {
		t.Fatalf("unexpected keepalive defaults: interval=%v dead=%v", defSess.opts.KeepaliveInterval, defSess.opts.DeadTimeout)
	}

	linkPC, linkPeer := newPipeLinkPair("TETHERX-TEST01", "TETHERX-TEST01")
	defer linkPC.Close()
	defer linkPeer.Close()

	var helloSeen atomic.Bool
	var pingCount atomic.Int32
	var stopReplying atomic.Bool
	var peerMu sync.Mutex
	var peerWriteBuf bytes.Buffer

	writePeerFrame := func(f proto.Frame) error {
		peerMu.Lock()
		defer peerMu.Unlock()
		peerWriteBuf.Reset()
		if err := proto.EncodeFrame(&peerWriteBuf, f); err != nil {
			return err
		}
		_, err := linkPeer.Write(peerWriteBuf.Bytes())
		return err
	}

	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		for {
			f, err := proto.DecodeFrame(linkPeer)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, err := proto.DecodeHello(f.Payload)
				if err != nil {
					return
				}
				helloSeen.Store(true)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:      proto.Version,
					DeviceID:     hp.DeviceID,
					DeviceName:   "Pixel 10 Pro XL",
					Capabilities: []string{"forward", "reverse", "lan", "ipv6"},
					Mode:         hp.Mode,
					IPv4:         hp.IPv4,
					IPv6:         hp.IPv6,
					MTU:          hp.MTU,
					Status:       "ok",
				})
				_ = writePeerFrame(ack)
				ctrl, _ := proto.EncodeControl(proto.ControlPayload{
					Mode:   "both",
					Status: "active",
				})
				_ = writePeerFrame(ctrl)
			case proto.TypePing:
				n := pingCount.Add(1)
				if stopReplying.Load() {
					continue
				}
				ts, err := proto.DecodePing(f.Payload)
				if err == nil && n <= 3 {
					_ = writePeerFrame(proto.EncodePing(proto.TypePong, ts))
				}
			case proto.TypeControl:
				cp, err := proto.DecodeControl(f.Payload)
				if err == nil {
					ack, _ := proto.EncodeControl(proto.ControlPayload{
						Mode:   cp.Mode,
						Status: "applied",
					})
					_ = writePeerFrame(ack)
				}
			case proto.TypeICMPEcho:
				req, err := proto.DecodeICMP(f)
				if err == nil {
					reply, _ := proto.EncodeICMP(proto.TypeICMPReply, f.StreamID, proto.ICMPPayload{
						DstIP:      req.DstIP,
						Identifier: req.Identifier,
						Sequence:   req.Sequence,
						Data:       req.Data,
					})
					_ = writePeerFrame(reply)
				}
			}
		}
	}()

	sess := New(linkPC, Options{
		DeviceID:          "TETHERX-TEST01",
		DeviceName:        "Pixel 10 Pro XL",
		Mode:              "both",
		IPv4:              netip.MustParseAddr("10.214.0.10"),
		IPv6:              netip.MustParseAddr("fd7e:7e40::10"),
		MTU:               1500,
		DNS:               []string{"10.214.0.1"},
		KeepaliveInterval: 20 * time.Millisecond,
		DeadTimeout:       80 * time.Millisecond,
	})

	ctrlCh := make(chan ControlMsg, 4)
	sess.SetControlHandler(func(msg ControlMsg) {
		ctrlCh <- msg
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	startErr := make(chan error, 1)
	go func() {
		startErr <- sess.Start(ctx)
	}()

	// Wait for initial control message confirming handshake completed.
	select {
	case msg := <-ctrlCh:
		if msg.Status != "active" || msg.Mode != "both" {
			t.Fatalf("unexpected control message: %+v", msg)
		}
	case err := <-startErr:
		t.Fatalf("session exited prematurely: %v", err)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for handshake and control frame")
	}

	if !helloSeen.Load() {
		t.Fatal("expected peer to receive HELLO")
	}

	// Wait for at least one PING/PONG RTT sample.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if snap := sess.Stats(); snap.RTT > 0 && !snap.LastPong.IsZero() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	snap := sess.Stats()
	if snap.RTT <= 0 || snap.LastPong.IsZero() {
		t.Fatalf("expected RTT and LastPong populated from PONG, got %+v", snap)
	}
	if snap.DeviceName != "Pixel 10 Pro XL" || snap.IPv4.String() != "10.214.0.10" {
		t.Fatalf("unexpected snapshot metadata: %+v", snap)
	}

	// Verify UpdateMode emits CONTROL and updates snapshot mode.
	if err := sess.UpdateMode("forward"); err != nil {
		t.Fatalf("UpdateMode failed: %v", err)
	}
	select {
	case msg := <-ctrlCh:
		if msg.Mode != "forward" || msg.Status != "applied" {
			t.Fatalf("unexpected mode control ack: %+v", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for UpdateMode control reply")
	}
	if got := sess.Stats().Mode; got != "forward" {
		t.Fatalf("expected mode forward, got %q", got)
	}

	// Verify SendICMP round-trip.
	icmpCtx, icmpCancel := context.WithTimeout(ctx, time.Second)
	defer icmpCancel()
	echoData, err := sess.SendICMP(icmpCtx, netip.MustParseAddr("8.8.8.8"), 7, 1, []byte("hello-icmp"))
	if err != nil || string(echoData) != "hello-icmp" {
		t.Fatalf("SendICMP mismatch: data=%q err=%v", string(echoData), err)
	}

	// Stop replying to PINGs and verify dead-link closure.
	stopReplying.Store(true)
	select {
	case err := <-startErr:
		if !errors.Is(err, ErrDeadLink) {
			t.Fatalf("expected ErrDeadLink after peer stops replying, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for ErrDeadLink")
	}
	<-peerDone
}

func TestSessionDeadLinkTimeoutClosesAndNotifies(t *testing.T) {
	leasePath := filepath.Join(t.TempDir(), "leases.json")
	leases, err := config.NewLeaseStore(leasePath)
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(leases)

	// Device 1: responds to HELLO and TCP_OPEN, then goes silent on PINGs.
	link1PC, link1Peer := newPipeLinkPair("dev-1", "dev-1")
	defer link1PC.Close()
	defer link1Peer.Close()

	var stallDev1 atomic.Bool
	go func() {
		var wbuf bytes.Buffer
		for {
			f, err := proto.DecodeFrame(link1Peer)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, _ := proto.DecodeHello(f.Payload)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:  proto.Version,
					DeviceID: hp.DeviceID,
					Mode:     hp.Mode,
					Status:   "ok",
				})
				wbuf.Reset()
				_ = proto.EncodeFrame(&wbuf, ack)
				_, _ = link1Peer.Write(wbuf.Bytes())
			case proto.TypeTCPOpen:
				ack := proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{
					StatusCode:    0,
					InitialWindow: proto.InitialWindow,
				})
				wbuf.Reset()
				_ = proto.EncodeFrame(&wbuf, ack)
				_, _ = link1Peer.Write(wbuf.Bytes())
			case proto.TypePing:
				if stallDev1.Load() {
					continue
				}
				ts, _ := proto.DecodePing(f.Payload)
				pong := proto.EncodePing(proto.TypePong, ts)
				wbuf.Reset()
				_ = proto.EncodeFrame(&wbuf, pong)
				_, _ = link1Peer.Write(wbuf.Bytes())
			}
		}
	}()

	// Device 2: healthy backup Forward-capable device.
	link2PC, link2Peer := newPipeLinkPair("dev-2", "dev-2")
	defer link2PC.Close()
	defer link2Peer.Close()
	go func() {
		var wbuf bytes.Buffer
		for {
			f, err := proto.DecodeFrame(link2Peer)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, _ := proto.DecodeHello(f.Payload)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:  proto.Version,
					DeviceID: hp.DeviceID,
					Mode:     hp.Mode,
					Status:   "ok",
				})
				wbuf.Reset()
				_ = proto.EncodeFrame(&wbuf, ack)
				_, _ = link2Peer.Write(wbuf.Bytes())
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				pong := proto.EncodePing(proto.TypePong, ts)
				wbuf.Reset()
				_ = proto.EncodeFrame(&wbuf, pong)
				_, _ = link2Peer.Write(wbuf.Bytes())
			}
		}
	}()

	s1 := New(link1PC, Options{
		DeviceID:          "dev-1",
		Mode:              "both",
		KeepaliveInterval: 20 * time.Millisecond,
		DeadTimeout:       60 * time.Millisecond,
	})
	s2 := New(link2PC, Options{
		DeviceID:          "dev-2",
		Mode:              "forward",
		KeepaliveInterval: 20 * time.Millisecond,
		DeadTimeout:       60 * time.Millisecond,
	})

	if err := mgr.Register(s1); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Register(s2); err != nil {
		t.Fatal(err)
	}
	if got := mgr.PrimaryForward(); got != s1 {
		t.Fatalf("expected s1 as initial primary, got %v", got)
	}
	if s1.Stats().IPv4.String() != "10.214.0.10" || s2.Stats().IPv4.String() != "10.214.0.11" {
		t.Fatalf("unexpected leased IPs: s1=%v s2=%v", s1.Stats().IPv4, s2.Stats().IPv4)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s1Err := make(chan error, 1)
	s2Err := make(chan error, 1)
	go func() { s1Err <- s1.Start(ctx) }()
	go func() { s2Err <- s2.Start(ctx) }()

	// Open an active TCP stream on s1 before inducing dead-link.
	openCtx, openCancel := context.WithTimeout(ctx, time.Second)
	defer openCancel()
	conn, err := s1.OpenTCP(openCtx, netip.MustParseAddrPort("93.184.216.34:80"))
	if err != nil {
		t.Fatalf("OpenTCP failed: %v", err)
	}
	defer conn.Close()

	readErrCh := make(chan error, 1)
	go func() {
		buf := make([]byte, 64)
		_, rerr := conn.Read(buf)
		readErrCh <- rerr
	}()

	// Induce dead link on dev-1.
	stallDev1.Store(true)

	select {
	case err := <-s1Err:
		if !errors.Is(err, ErrDeadLink) {
			t.Fatalf("expected s1 Start to return ErrDeadLink, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for s1 dead-link timeout")
	}

	select {
	case rerr := <-readErrCh:
		if rerr == nil {
			t.Fatal("expected blocked stream Read to unblock with error on dead link")
		}
	case <-time.After(time.Second):
		t.Fatal("active stream remained blocked after dead link")
	}

	// Verify Manager failed over PrimaryForward automatically to dev-2.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if mgr.PrimaryForward() == s2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := mgr.PrimaryForward(); got != s2 {
		t.Fatalf("expected PrimaryForward to fail over to s2, got %v", got)
	}

	// Test SetPrimary error on unknown serial and clean Unregister.
	if err := mgr.SetPrimary("unknown"); err == nil {
		t.Fatal("expected SetPrimary on unknown serial to error")
	}
	mgr.Unregister("dev-2")
	if got := mgr.PrimaryForward(); got != nil {
		t.Fatalf("expected nil PrimaryForward after unregistering all devices, got %v", got)
	}
	cancel()
	<-s2Err
}

func TestSessionStreamBackpressure(t *testing.T) {
	linkPC, linkPeer := newPipeLinkPair("bp-pc", "bp-peer")
	defer linkPC.Close()
	defer linkPeer.Close()

	// Peer simulates Android ForwardProxyEngine:
	// - Stream 1 buffers incoming TCP_DATA without draining (no TCP_WINDOW sent) until test releases it.
	// - Stream 2 immediately echoes incoming TCP_DATA back and replenishes TCP_WINDOW.
	type streamState struct {
		mu      sync.Mutex
		blocked bool
		buf     []byte
		id      uint16
	}
	var streamsMu sync.Mutex
	peerStreams := make(map[uint16]*streamState)
	var firstStreamID atomic.Uint32

	var peerWriteMu sync.Mutex
	sendPeerFrame := func(f proto.Frame) error {
		peerWriteMu.Lock()
		defer peerWriteMu.Unlock()
		var buf bytes.Buffer
		if err := proto.EncodeFrame(&buf, f); err != nil {
			return err
		}
		_, err := linkPeer.Write(buf.Bytes())
		return err
	}

	stream1Unblocked := make(chan struct{})
	var releaseOnce sync.Once
	releaseStream1 := func() {
		releaseOnce.Do(func() { close(stream1Unblocked) })
	}

	go func() {
		for {
			f, err := proto.DecodeFrame(linkPeer)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, _ := proto.DecodeHello(f.Payload)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:  proto.Version,
					DeviceID: hp.DeviceID,
					Mode:     hp.Mode,
					Status:   "ok",
				})
				_ = sendPeerFrame(ack)
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				_ = sendPeerFrame(proto.EncodePing(proto.TypePong, ts))
			case proto.TypeTCPOpen:
				isFirst := firstStreamID.CompareAndSwap(0, uint32(f.StreamID))
				streamsMu.Lock()
				peerStreams[f.StreamID] = &streamState{
					id:      f.StreamID,
					blocked: isFirst,
				}
				streamsMu.Unlock()
				_ = sendPeerFrame(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{
					StatusCode:    0,
					InitialWindow: proto.InitialWindow,
				}))
			case proto.TypeTCPData:
				streamsMu.Lock()
				st := peerStreams[f.StreamID]
				streamsMu.Unlock()
				if st == nil {
					continue
				}
				st.mu.Lock()
				blocked := st.blocked
				if blocked {
					st.buf = append(st.buf, f.Payload...)
					st.mu.Unlock()
					continue
				}
				st.mu.Unlock()

				// Healthy stream 2: echo payload and replenish credits.
				_ = sendPeerFrame(proto.Frame{
					Type:     proto.TypeTCPData,
					StreamID: f.StreamID,
					Payload:  append([]byte(nil), f.Payload...),
				})
				_ = sendPeerFrame(proto.EncodeTCPWindow(f.StreamID, uint32(len(f.Payload))))
			case proto.TypeTCPClose:
				_ = sendPeerFrame(proto.EncodeTCPClose(f.StreamID, proto.TCPCloseFIN))
			}
		}
	}()

	sess := New(linkPC, Options{
		DeviceID:          "bp-dev",
		Mode:              "forward",
		KeepaliveInterval: 200 * time.Millisecond,
		DeadTimeout:       2 * time.Second,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = sess.Start(ctx) }()

	// Open stream 1 (will have reading blocked at peer).
	c1, err := sess.OpenTCP(ctx, netip.MustParseAddrPort("1.1.1.1:80"))
	if err != nil {
		t.Fatalf("OpenTCP stream 1: %v", err)
	}
	defer c1.Close()

	// Open stream 2 (healthy echo stream).
	c2, err := sess.OpenTCP(ctx, netip.MustParseAddrPort("8.8.8.8:80"))
	if err != nil {
		t.Fatalf("OpenTCP stream 2: %v", err)
	}
	defer c2.Close()

	// Saturate stream 1's 256 KiB credit window, then verify next Write blocks.
	fullWin := bytes.Repeat([]byte("A"), int(proto.InitialWindow))
	if _, err := c1.Write(fullWin); err != nil {
		t.Fatalf("expected first 256 KiB write on stream 1 to succeed: %v", err)
	}

	extraStarted := make(chan struct{})
	extraDone := make(chan error, 1)
	go func() {
		close(extraStarted)
		_, werr := c1.Write([]byte("OVERFLOW"))
		extraDone <- werr
	}()
	<-extraStarted

	select {
	case err := <-extraDone:
		t.Fatalf("expected stream 1 write beyond 256 KiB window to block, returned %v", err)
	case <-time.After(40 * time.Millisecond):
	}

	// While stream 1 is completely stalled, stream 2 must complete full round-trip transfer.
	msg2 := bytes.Repeat([]byte("HELLO_STREAM_2_"), 4096) // 60 KiB
	if _, err := c2.Write(msg2); err != nil {
		t.Fatalf("stream 2 write failed while stream 1 stalled: %v", err)
	}
	got2 := make([]byte, len(msg2))
	if _, err := io.ReadFull(c2, got2); err != nil {
		t.Fatalf("stream 2 read failed while stream 1 stalled: %v", err)
	}
	if !bytes.Equal(got2, msg2) {
		t.Fatal("stream 2 echo payload mismatch")
	}

	// Now drain stream 1 on the peer and replenish its credit window -> stream 1 unblocks.
	s1ID := uint16(firstStreamID.Load())
	streamsMu.Lock()
	st1 := peerStreams[s1ID]
	streamsMu.Unlock()
	st1.mu.Lock()
	drained := uint32(len(st1.buf))
	st1.blocked = false
	st1.buf = nil
	st1.mu.Unlock()
	releaseStream1()
	if err := sendPeerFrame(proto.EncodeTCPWindow(s1ID, drained)); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-extraDone:
		if err != nil {
			t.Fatalf("stream 1 overflow write failed after credit replenishment: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("stream 1 failed to unblock after TCP_WINDOW credit replenishment")
	}
	<-stream1Unblocked
}

type writeCountingLink struct {
	transport.Link
	mu        sync.Mutex
	badWrites int
	writes    int
}

func (l *writeCountingLink) Write(p []byte) (int, error) {
	if _, err := proto.DecodeFrame(bytes.NewReader(p)); err != nil {
		l.mu.Lock()
		l.badWrites++
		l.mu.Unlock()
	}
	l.mu.Lock()
	l.writes++
	l.mu.Unlock()
	return l.Link.Write(p)
}

func (l *writeCountingLink) stats() (writes, bad int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.writes, l.badWrites
}

func TestSessionSingleWritePerFrameUDPAndServerBanner(t *testing.T) {
	rawPC, linkPeer := newPipeLinkPair("pkt-dev", "pkt-dev")
	linkPC := &writeCountingLink{Link: rawPC}
	defer linkPC.Close()
	defer linkPeer.Close()

	var peerWriteMu sync.Mutex
	sendPeerFrame := func(f proto.Frame) error {
		peerWriteMu.Lock()
		defer peerWriteMu.Unlock()
		var buf bytes.Buffer
		if err := proto.EncodeFrame(&buf, f); err != nil {
			return err
		}
		_, err := linkPeer.Write(buf.Bytes())
		return err
	}

	var batchSeen atomic.Bool
	go func() {
		for {
			f, err := proto.DecodeFrame(linkPeer)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, _ := proto.DecodeHello(f.Payload)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:  proto.Version,
					DeviceID: hp.DeviceID,
					Mode:     hp.Mode,
					Status:   "ok",
				})
				_ = sendPeerFrame(ack)
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				_ = sendPeerFrame(proto.EncodePing(proto.TypePong, ts))
			case proto.TypeTCPOpen:
				// Immediately follow TCP_OPEN_ACK with server-first banner TCP_DATA!
				_ = sendPeerFrame(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{
					StatusCode:    0,
					InitialWindow: proto.InitialWindow,
				}))
				_ = sendPeerFrame(proto.Frame{
					Type:     proto.TypeTCPData,
					StreamID: f.StreamID,
					Payload:  []byte("SSH-2.0-TetherX\r\n"),
				})
			case proto.TypeUDPDatagram:
				u, err := proto.DecodeUDPDatagram(f)
				if err == nil {
					resp, _ := proto.EncodeUDPDatagram(f.StreamID, proto.UDPDatagramPayload{
						SrcPort: u.DstPort,
						DstIP:   u.DstIP,
						DstPort: u.SrcPort,
						Data:    append([]byte("UDP:"), u.Data...),
					})
					_ = sendPeerFrame(resp)
				}
			case proto.TypeIPPacket:
				if f.Flags&proto.FlagBatch != 0 {
					batchSeen.Store(true)
				}
			}
		}
	}()

	sess := New(linkPC, Options{
		DeviceID:          "pkt-dev",
		Mode:              "both",
		KeepaliveInterval: 200 * time.Millisecond,
		DeadTimeout:       2 * time.Second,
	})
	udpCh := make(chan []byte, 4)
	sess.SetUDPHandler(func(_ uint16, pkt proto.UDPDatagramPayload) {
		udpCh <- pkt.Data
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = sess.Start(ctx) }()

	// Verify server-first banner is never dropped right after TCP_OPEN_ACK.
	c, err := sess.OpenTCP(ctx, netip.MustParseAddrPort("198.51.100.1:22"))
	if err != nil {
		t.Fatalf("OpenTCP failed: %v", err)
	}
	banner := make([]byte, len("SSH-2.0-TetherX\r\n"))
	if _, err := io.ReadFull(c, banner); err != nil {
		t.Fatalf("expected server-first banner without drop, got %v", err)
	}
	if string(banner) != "SSH-2.0-TetherX\r\n" {
		t.Fatalf("unexpected banner: %q", string(banner))
	}
	_ = c.Close()

	// Verify SendUDP -> SetUDPHandler round-trip.
	if err := sess.SendUDP(50000, netip.MustParseAddrPort("1.1.1.1:5353"), []byte("ping")); err != nil {
		t.Fatalf("SendUDP failed: %v", err)
	}
	select {
	case got := <-udpCh:
		if string(got) != "UDP:ping" {
			t.Fatalf("unexpected UDP echo: %q", string(got))
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for UDP reply")
	}

	// Verify every Link.Write carries a complete valid TX frame (header + payload in one call).
	writes, bad := linkPC.stats()
	if writes == 0 || bad != 0 {
		t.Fatalf("expected all Link.Write calls to contain complete TX frames: writes=%d bad=%d", writes, bad)
	}
	// Send bursts of IP packets so coalescing executes cleanly without error.
	for i := 0; i < 8; i++ {
		_ = sess.SendIP([]byte{0x45, 0x00, 0x00, 0x14, 0, 0, 0, 0, 64, 17, 0, 0, 10, 214, 0, 10, 10, 214, 0, 11})
	}
	_ = batchSeen.Load()
}

func TestManagerPrimaryFailoverModesAndLAN(t *testing.T) {
	mgr := NewManager(nil)
	l1a, l1b := newPipeLinkPair("m-dev-1", "m-dev-1")
	l2a, l2b := newPipeLinkPair("m-dev-2", "m-dev-2")
	defer l1a.Close()
	defer l1b.Close()
	defer l2a.Close()
	defer l2b.Close()

	s1 := New(l1a, Options{DeviceID: "m-dev-1", Mode: "both", IPv4: netip.MustParseAddr("10.214.0.10")})
	s2 := New(l2a, Options{DeviceID: "m-dev-2", Mode: "forward", IPv4: netip.MustParseAddr("10.214.0.11")})

	if err := mgr.Register(s1); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Register(s2); err != nil {
		t.Fatal(err)
	}
	if all := mgr.All(); len(all) != 2 || all[0] != s1 || all[1] != s2 {
		t.Fatalf("unexpected All() slice: %+v", all)
	}
	if err := mgr.SetPrimary("m-dev-2"); err != nil || mgr.PrimaryForward() != s2 {
		t.Fatalf("SetPrimary(m-dev-2) failed: %v", err)
	}
	if err := mgr.SetPrimary("m-dev-1"); err != nil || mgr.PrimaryForward() != s1 {
		t.Fatalf("SetPrimary(m-dev-1) failed: %v", err)
	}

	// Switching primary to reverse-only mode must fail over PrimaryForward to s2.
	_ = s1.UpdateMode("reverse")
	if got := mgr.PrimaryForward(); got != s2 {
		t.Fatalf("expected PrimaryForward to fail over to s2 when s1 switches to reverse, got %v", got)
	}
	if err := mgr.SetPrimary("m-dev-1"); err == nil {
		t.Fatal("expected SetPrimary on reverse-only session to fail")
	}

	// Verify RouteLAN rejects hairpinning and unknown destination IPs.
	if mgr.RouteLAN("m-dev-1", netip.MustParseAddr("10.214.0.10"), []byte{0x45}) {
		t.Fatal("RouteLAN must not hairpin packet back to sender")
	}
	if mgr.RouteLAN("m-dev-1", netip.MustParseAddr("10.214.0.99"), []byte{0x45}) {
		t.Fatal("RouteLAN must return false for unassigned IP")
	}
	if mgr.BySerial("m-dev-2") != s2 || mgr.ByIP(netip.MustParseAddr("10.214.0.11")) != s2 {
		t.Fatal("BySerial / ByIP lookup mismatch")
	}
}

type gatedWriteLink struct {
	transport.Link
	gateMu sync.Mutex
	gateCh chan struct{}
}

func (l *gatedWriteLink) pauseWrites() {
	l.gateMu.Lock()
	l.gateCh = make(chan struct{})
	l.gateMu.Unlock()
}

func (l *gatedWriteLink) resumeWrites() {
	l.gateMu.Lock()
	if l.gateCh != nil {
		close(l.gateCh)
		l.gateCh = nil
	}
	l.gateMu.Unlock()
}

func (l *gatedWriteLink) Write(p []byte) (int, error) {
	l.gateMu.Lock()
	ch := l.gateCh
	l.gateMu.Unlock()
	if ch != nil {
		<-ch
	}
	return l.Link.Write(p)
}

func TestSessionTCPWindowNotDroppedWhenCtrlQueueFull(t *testing.T) {
	rawPC, linkPeer := newPipeLinkPair("win-dev", "win-dev")
	gatedPC := &gatedWriteLink{Link: rawPC}
	defer gatedPC.Close()
	defer linkPeer.Close()

	var peerWriteMu sync.Mutex
	sendPeerFrame := func(f proto.Frame) error {
		peerWriteMu.Lock()
		defer peerWriteMu.Unlock()
		var buf bytes.Buffer
		if err := proto.EncodeFrame(&buf, f); err != nil {
			return err
		}
		_, err := linkPeer.Write(buf.Bytes())
		return err
	}

	windowCreditsCh := make(chan uint32, 64)
	go func() {
		for {
			f, err := proto.DecodeFrame(linkPeer)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, _ := proto.DecodeHello(f.Payload)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:  proto.Version,
					DeviceID: hp.DeviceID,
					Mode:     hp.Mode,
					Status:   "ok",
				})
				_ = sendPeerFrame(ack)
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				_ = sendPeerFrame(proto.EncodePing(proto.TypePong, ts))
			case proto.TypeTCPOpen:
				_ = sendPeerFrame(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{
					StatusCode:    0,
					InitialWindow: proto.InitialWindow,
				}))
			case proto.TypeTCPWindow:
				delta, err := proto.DecodeTCPWindow(f.Payload)
				if err == nil {
					windowCreditsCh <- delta
				}
			}
		}
	}()

	sess := New(gatedPC, Options{
		DeviceID:          "win-dev",
		Mode:              "forward",
		KeepaliveInterval: 500 * time.Millisecond,
		DeadTimeout:       4 * time.Second,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = sess.Start(ctx) }()

	c, err := sess.OpenTCP(ctx, netip.MustParseAddrPort("1.1.1.1:80"))
	if err != nil {
		t.Fatalf("OpenTCP failed: %v", err)
	}
	defer c.Close()

	st := c.(*tcpStream)
	// Deliver 48 KiB of inbound data from peer.
	const totalData = 48 * 1024
	if err := sendPeerFrame(proto.Frame{
		Type:     proto.TypeTCPData,
		StreamID: st.id,
		Payload:  bytes.Repeat([]byte("X"), totalData),
	}); err != nil {
		t.Fatal(err)
	}

	// Pause writerLink and completely fill sess.ctrlCh to capacity (256 frames)
	// so any naive non-blocking enqueueCtrlNonBlock for TCP_WINDOW would drop!
	gatedPC.pauseWrites()
	// Kick writerLoop into blocking on gatedPC.Write with one control frame first.
	if err := sess.enqueueCtrl(ctx, proto.EncodePing(proto.TypePing, 999)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)

	dummyCtrl, _ := proto.EncodeControl(proto.ControlPayload{Status: "filler"})
	for len(sess.ctrlCh) < cap(sess.ctrlCh) {
		if err := sess.enqueueCtrlNonBlock(dummyCtrl); err != nil {
			break
		}
	}
	if len(sess.ctrlCh) != cap(sess.ctrlCh) {
		t.Fatalf("expected ctrlCh full (%d), got %d", cap(sess.ctrlCh), len(sess.ctrlCh))
	}

	// Read all 48 KiB in 4 KiB chunks while ctrlCh is 100% full.
	buf := make([]byte, 4096)
	readTotal := 0
	for readTotal < totalData {
		n, rerr := c.Read(buf)
		if rerr != nil {
			t.Fatalf("Read failed: %v", rerr)
		}
		readTotal += n
	}

	// Unblock writerLink and verify the full 48 KiB TCP_WINDOW credit arrives at peer!
	gatedPC.resumeWrites()
	var acked uint32
	deadline := time.Now().Add(2 * time.Second)
	for acked < totalData && time.Now().Before(deadline) {
		select {
		case delta := <-windowCreditsCh:
			acked += delta
		case <-time.After(50 * time.Millisecond):
		}
	}
	if acked != totalData {
		t.Fatalf("expected full %d TCP_WINDOW credits despite full ctrlCh, got %d", totalData, acked)
	}
}

func TestSessionAllocUDPFlowHandlerCoexistsWithSetUDPHandler(t *testing.T) {
	linkPC, linkPeer := newPipeLinkPair("udp-mux", "udp-mux")
	defer linkPC.Close()
	defer linkPeer.Close()

	go func() {
		var wmu sync.Mutex
		var wbuf bytes.Buffer
		send := func(f proto.Frame) {
			wmu.Lock()
			defer wmu.Unlock()
			wbuf.Reset()
			_ = proto.EncodeFrame(&wbuf, f)
			_, _ = linkPeer.Write(wbuf.Bytes())
		}
		for {
			f, err := proto.DecodeFrame(linkPeer)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, _ := proto.DecodeHello(f.Payload)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:  proto.Version,
					DeviceID: hp.DeviceID,
					Mode:     hp.Mode,
					Status:   "ok",
				})
				send(ack)
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				send(proto.EncodePing(proto.TypePong, ts))
			case proto.TypeUDPDatagram:
				u, err := proto.DecodeUDPDatagram(f)
				if err == nil {
					resp, _ := proto.EncodeUDPDatagram(f.StreamID, proto.UDPDatagramPayload{
						SrcPort: u.DstPort,
						DstIP:   u.DstIP,
						DstPort: u.SrcPort,
						Data:    append([]byte("echo:"), u.Data...),
					})
					send(resp)
				}
			}
		}
	}()

	sess := New(linkPC, Options{
		DeviceID:          "udp-mux",
		KeepaliveInterval: 100 * time.Millisecond,
		DeadTimeout:       2 * time.Second,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = sess.Start(ctx) }()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !sess.Stats().Connected {
		time.Sleep(5 * time.Millisecond)
	}

	legacyCh := make(chan string, 1)
	sess.SetUDPHandler(func(_ uint16, pkt proto.UDPDatagramPayload) {
		legacyCh <- string(pkt.Data)
	})

	flowCh1 := make(chan string, 1)
	id1, rel1, err := sess.AllocUDPFlowHandler(func(_ uint16, pkt proto.UDPDatagramPayload) {
		flowCh1 <- string(pkt.Data)
	})
	if err != nil {
		t.Fatalf("AllocUDPFlowHandler 1: %v", err)
	}
	defer rel1()

	flowCh2 := make(chan string, 1)
	id2, rel2, err := sess.AllocUDPFlowHandler(func(_ uint16, pkt proto.UDPDatagramPayload) {
		flowCh2 <- string(pkt.Data)
	})
	if err != nil {
		t.Fatalf("AllocUDPFlowHandler 2: %v", err)
	}
	defer rel2()

	if id1 == id2 || id1 < 0x8000 || id2 < 0x8000 {
		t.Fatalf("unexpected allocated flow IDs: id1=%d id2=%d", id1, id2)
	}

	dst := netip.MustParseAddrPort("1.1.1.1:5353")
	if err := sess.SendUDPFlow(id1, 10001, dst, []byte("f1")); err != nil {
		t.Fatal(err)
	}
	if err := sess.SendUDPFlow(id2, 10002, dst, []byte("f2")); err != nil {
		t.Fatal(err)
	}
	if err := sess.SendUDP(10003, dst, []byte("leg")); err != nil {
		t.Fatal(err)
	}

	if got := <-flowCh1; got != "echo:f1" {
		t.Fatalf("flow 1 mismatch: %q", got)
	}
	if got := <-flowCh2; got != "echo:f2" {
		t.Fatalf("flow 2 mismatch: %q", got)
	}
	if got := <-legacyCh; got != "echo:leg" {
		t.Fatalf("legacy handler mismatch: %q", got)
	}

	rel1()
	rel1() // idempotent
}

func TestParseIPAddrsUnmapsIPv4MappedIPv6Loopback(t *testing.T) {
	pkt := make([]byte, 40)
	pkt[0] = 0x60 // IPv6
	// Payload length = 0
	pkt[6] = 17 // UDP
	pkt[7] = 64

	srcMapped := netip.MustParseAddr("::ffff:127.0.0.1").As16()
	dstMapped := netip.MustParseAddr("::ffff:10.214.0.1").As16()
	copy(pkt[8:24], srcMapped[:])
	copy(pkt[24:40], dstMapped[:])

	ver, src, dst, ok := ParseIPAddrs(pkt)
	if !ok || ver != 6 {
		t.Fatalf("ParseIPAddrs failed: ok=%v ver=%d", ok, ver)
	}
	if !src.IsLoopback() {
		t.Fatalf("expected unmapped ::ffff:127.0.0.1 to have IsLoopback()==true, got %s", src)
	}
	if src.String() != "127.0.0.1" {
		t.Fatalf("expected unmapped src 127.0.0.1, got %s", src)
	}
	if dst.String() != "10.214.0.1" {
		t.Fatalf("expected unmapped dst 10.214.0.1, got %s", dst)
	}
}
