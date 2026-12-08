package netstack

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	mdns "github.com/miekg/dns"

	"golang.org/x/net/icmp"
	xipv4 "golang.org/x/net/ipv4"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/dns"
	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/transport"
)

type pipeLink struct {
	net.Conn
	kind   transport.Kind
	serial string
}

func (l *pipeLink) Kind() transport.Kind { return l.kind }
func (l *pipeLink) Serial() string       { return l.serial }

func newPipeLinkPair(serial string) (transport.Link, transport.Link) {
	c1, c2 := net.Pipe()
	return &pipeLink{Conn: c1, kind: transport.KindMock, serial: serial},
		&pipeLink{Conn: c2, kind: transport.KindMock, serial: serial}
}

func TestNetstackReverseTetherTCPAndDNS(t *testing.T) {
	// 1. Local loopback HTTP server.
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "TETHERX_HTTP_OK:"+r.URL.Path)
	}))
	defer httpSrv.Close()
	httpAddr := netip.MustParseAddrPort(httpSrv.Listener.Addr().String())

	// 2. Local mock UDP DNS upstream + embedded dns.Server.
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var req mdns.Msg
			if err := req.Unpack(buf[:n]); err != nil || len(req.Question) == 0 {
				continue
			}
			resp := new(mdns.Msg)
			resp.SetReply(&req)
			resp.Answer = append(resp.Answer, &mdns.A{
				Hdr: mdns.RR_Header{
					Name:   req.Question[0].Name,
					Rrtype: mdns.TypeA,
					Class:  mdns.ClassINET,
					Ttl:    60,
				},
				A: net.ParseIP("93.184.216.34").To4(),
			})
			raw, _ := resp.Pack()
			_, _ = pc.WriteTo(raw, addr)
		}
	}()

	dnsSrv, err := dns.NewServer(config.DNSConfig{
		Mode:      "udp",
		Upstreams: []string{"udp://" + pc.LocalAddr().String()},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 3. Session pair over net.Pipe() + Manager.
	mgr := session.NewManager(nil)
	linkPC, linkPhone := newPipeLinkPair("rev-dev-1")
	defer linkPC.Close()
	defer linkPhone.Close()

	phoneIP := netip.MustParseAddr("10.214.0.10")
	sessPC := session.New(linkPC, session.Options{
		DeviceID:          "rev-dev-1",
		Mode:              "both",
		IPv4:              phoneIP,
		IPv6:              netip.MustParseAddr("fd7e:7e40::10"),
		KeepaliveInterval: 500 * time.Millisecond,
		DeadTimeout:       3 * time.Second,
	})
	sessPhone := session.New(linkPhone, session.Options{
		DeviceID:          "rev-dev-1",
		Mode:              "both",
		IPv4:              phoneIP,
		IPv6:              netip.MustParseAddr("fd7e:7e40::10"),
		KeepaliveInterval: 500 * time.Millisecond,
		DeadTimeout:       3 * time.Second,
	})

	rxCh := make(chan []byte, 64)
	sessPhone.SetInboundIPHandler(func(pkt []byte) {
		cp := append([]byte(nil), pkt...)
		rxCh <- cp
	})

	if err := mgr.Register(sessPC); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { _ = sessPC.Start(ctx) }()
	go func() { _ = sessPhone.Start(ctx) }()

	// Wait for session handshake before injecting packets.
	waitSessionConnected(t, sessPC)

	// Verify default Config{AllowLoopback: false} does NOT forward loopback destinations.
	strictStack, err := New(Config{}, mgr, dnsSrv)
	if err != nil {
		t.Fatal(err)
	}
	srcPort := uint16(41234)
	clientSeq := uint32(1000)
	synPkt := buildIPv4TCPPacket(phoneIP, httpAddr.Addr(), srcPort, httpAddr.Port(), clientSeq, 0, tcpFlagSYN, nil)
	strictStack.InjectReversePacket("rev-dev-1", synPkt)
	select {
	case pkt := <-rxCh:
		t.Fatalf("expected loopback packet to be dropped when AllowLoopback=false, got %x", pkt)
	case <-time.After(60 * time.Millisecond):
	}
	strictStack.Close()

	// Now start reverse-tether stack with AllowLoopback: true for local test HTTP server.
	stk, err := New(Config{AllowLoopback: true}, mgr, dnsSrv)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()

	// 4. Reverse Tether TCP 3-way handshake + HTTP GET.
	stk.InjectReversePacket("rev-dev-1", synPkt)

	var synAck []byte
	select {
	case synAck = <-rxCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TCP SYN-ACK via SetInboundIPHandler")
	}
	sPort, dPort, sSeq, sAck, flags, _ := parseIPv4TCPPacket(t, synAck)
	if sPort != httpAddr.Port() || dPort != srcPort || flags&(tcpFlagSYN|tcpFlagACK) != (tcpFlagSYN|tcpFlagACK) || sAck != clientSeq+1 {
		t.Fatalf("unexpected SYN-ACK fields: sport=%d dport=%d seq=%d ack=%d flags=0x%02x", sPort, dPort, sSeq, sAck, flags)
	}

	clientSeq++
	serverSeq := sSeq + 1
	ackPkt := buildIPv4TCPPacket(phoneIP, httpAddr.Addr(), srcPort, httpAddr.Port(), clientSeq, serverSeq, tcpFlagACK, nil)
	stk.InjectReversePacket("rev-dev-1", ackPkt)

	httpReq := []byte("GET /hello HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
	getPkt := buildIPv4TCPPacket(phoneIP, httpAddr.Addr(), srcPort, httpAddr.Port(), clientSeq, serverSeq, tcpFlagPSH|tcpFlagACK, httpReq)
	stk.InjectReversePacket("rev-dev-1", getPkt)
	clientSeq += uint32(len(httpReq))

	var httpResp strings.Builder
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case pkt := <-rxCh:
			if len(pkt) < 20 || pkt[9] != 6 {
				continue
			}
			_, _, seq, _, pFlags, payload := parseIPv4TCPPacket(t, pkt)
			if len(payload) > 0 && seq == serverSeq {
				httpResp.Write(payload)
				serverSeq += uint32(len(payload))
				ack := buildIPv4TCPPacket(phoneIP, httpAddr.Addr(), srcPort, httpAddr.Port(), clientSeq, serverSeq, tcpFlagACK, nil)
				stk.InjectReversePacket("rev-dev-1", ack)
			}
			if pFlags&tcpFlagFIN != 0 {
				if len(payload) == 0 && seq == serverSeq {
					serverSeq++
				} else if seq+uint32(len(payload)) == serverSeq {
					serverSeq++
				}
				finAck := buildIPv4TCPPacket(phoneIP, httpAddr.Addr(), srcPort, httpAddr.Port(), clientSeq, serverSeq, tcpFlagFIN|tcpFlagACK, nil)
				stk.InjectReversePacket("rev-dev-1", finAck)
			}
		case <-time.After(50 * time.Millisecond):
		}
		if strings.Contains(httpResp.String(), "TETHERX_HTTP_OK:/hello") {
			break
		}
	}
	if !strings.Contains(httpResp.String(), "200 OK") || !strings.Contains(httpResp.String(), "TETHERX_HTTP_OK:/hello") {
		t.Fatalf("expected HTTP 200 response via SetInboundIPHandler, got %q", httpResp.String())
	}

	// 5. Reverse Tether UDP :53 DNS interception -> dns.Server.
	q := new(mdns.Msg)
	q.SetQuestion("example.com.", mdns.TypeA)
	qBytes, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}
	dnsPkt := buildIPv4UDPPacket(phoneIP, netip.MustParseAddr("10.214.0.1"), 55321, 53, qBytes)
	stk.InjectReversePacket("rev-dev-1", dnsPkt)

	var dnsReplyPkt []byte
	select {
	case pkt := <-rxCh:
		if len(pkt) >= 28 && pkt[9] == 17 {
			dnsReplyPkt = pkt
		} else {
			// Drain any trailing TCP close ACK if present.
			select {
			case pkt2 := <-rxCh:
				dnsReplyPkt = pkt2
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for DNS UDP reply packet")
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for DNS UDP reply")
	}

	rSrcPort, rDstPort, udpPayload := parseIPv4UDPPacket(t, dnsReplyPkt)
	if rSrcPort != 53 || rDstPort != 55321 {
		t.Fatalf("unexpected DNS reply ports: %d -> %d", rSrcPort, rDstPort)
	}
	var dnsResp mdns.Msg
	if err := dnsResp.Unpack(udpPayload); err != nil {
		t.Fatalf("unpack DNS reply: %v", err)
	}
	if len(dnsResp.Answer) != 1 || dnsResp.Answer[0].(*mdns.A).A.String() != "93.184.216.34" {
		t.Fatalf("unexpected DNS answer: %+v", dnsResp.Answer)
	}
	recent := dnsSrv.RecentQueries(1)
	if len(recent) != 1 || recent[0].Name != "example.com" {
		t.Fatalf("expected dns.Server query log for example.com, got %+v", recent)
	}
}

func TestNetstackLANPeerRouting(t *testing.T) {
	leasePath := filepath.Join(t.TempDir(), "leases.json")
	leases, err := config.NewLeaseStore(leasePath)
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(leases)

	link1PC, link1Phone := newPipeLinkPair("lan-dev-1")
	defer link1PC.Close()
	defer link1Phone.Close()
	link2PC, link2Phone := newPipeLinkPair("lan-dev-2")
	defer link2PC.Close()
	defer link2Phone.Close()

	s1PC := session.New(link1PC, session.Options{DeviceID: "lan-dev-1", Mode: "both"})
	s1Phone := session.New(link1Phone, session.Options{DeviceID: "lan-dev-1", Mode: "both"})
	s2PC := session.New(link2PC, session.Options{DeviceID: "lan-dev-2", Mode: "both"})
	s2Phone := session.New(link2Phone, session.Options{DeviceID: "lan-dev-2", Mode: "both"})

	if err := mgr.Register(s1PC); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Register(s2PC); err != nil {
		t.Fatal(err)
	}

	if s1PC.Stats().IPv4.String() != "10.214.0.10" || s2PC.Stats().IPv4.String() != "10.214.0.11" {
		t.Fatalf("unexpected LAN lease assignment: s1=%v s2=%v", s1PC.Stats().IPv4, s2PC.Stats().IPv4)
	}

	peer2Rx := make(chan []byte, 8)
	s2Phone.SetInboundIPHandler(func(pkt []byte) {
		peer2Rx <- append([]byte(nil), pkt...)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = s1PC.Start(ctx) }()
	go func() { _ = s1Phone.Start(ctx) }()
	go func() { _ = s2PC.Start(ctx) }()
	go func() { _ = s2Phone.Start(ctx) }()

	waitSessionConnected(t, s1PC)
	waitSessionConnected(t, s2PC)

	stk, err := New(Config{}, mgr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()

	// IPv4 peer-to-peer packet: 10.214.0.10 -> 10.214.0.11
	v4Pkt := buildIPv4UDPPacket(s1PC.Stats().IPv4, s2PC.Stats().IPv4, 9001, 9002, []byte("lan-v4-hello"))
	stk.InjectReversePacket("lan-dev-1", v4Pkt)

	select {
	case got := <-peer2Rx:
		if !bytes.Equal(got, v4Pkt) {
			t.Fatalf("LAN IPv4 packet mismatch: got %x want %x", got, v4Pkt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for .11 to receive IPv4 LAN packet")
	}

	// IPv6 peer-to-peer packet: fd7e:7e40::10 -> fd7e:7e40::11
	v6Pkt := buildIPv6UDPPacket(s1PC.Stats().IPv6, s2PC.Stats().IPv6, 9003, 9004, []byte("lan-v6-hello"))
	stk.InjectReversePacket("lan-dev-1", v6Pkt)

	select {
	case got := <-peer2Rx:
		if !bytes.Equal(got, v6Pkt) {
			t.Fatalf("LAN IPv6 packet mismatch: got %x want %x", got, v6Pkt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for .11 to receive IPv6 LAN packet")
	}
}

func TestNetstackForwardTetherTUNAndICMP(t *testing.T) {
	mgr := session.NewManager(nil)
	linkPC, linkPhone := newPipeLinkPair("fwd-dev-1")
	defer linkPC.Close()
	defer linkPhone.Close()

	// Peer on linkPhone acts as Android ForwardProxyEngine answering TCP_OPEN and ICMP_ECHO.
	var peerWriteMu sync.Mutex
	sendPeerFrame := func(f proto.Frame) {
		peerWriteMu.Lock()
		defer peerWriteMu.Unlock()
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
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:  proto.Version,
					DeviceID: hp.DeviceID,
					Mode:     hp.Mode,
					Status:   "ok",
				})
				sendPeerFrame(ack)
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				sendPeerFrame(proto.EncodePing(proto.TypePong, ts))
			case proto.TypeTCPOpen:
				sendPeerFrame(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{
					StatusCode:    0,
					InitialWindow: proto.InitialWindow,
				}))
			case proto.TypeTCPData:
				sendPeerFrame(proto.Frame{
					Type:     proto.TypeTCPData,
					StreamID: f.StreamID,
					Payload:  append([]byte("FWD_ECHO:"), f.Payload...),
				})
				sendPeerFrame(proto.EncodeTCPWindow(f.StreamID, uint32(len(f.Payload))))
			case proto.TypeTCPClose:
				sendPeerFrame(proto.EncodeTCPClose(f.StreamID, proto.TCPCloseFIN))
			case proto.TypeICMPEcho:
				req, err := proto.DecodeICMP(f)
				if err == nil {
					reply, _ := proto.EncodeICMP(proto.TypeICMPReply, f.StreamID, req)
					sendPeerFrame(reply)
				}
			}
		}
	}()

	sessPC := session.New(linkPC, session.Options{
		DeviceID:          "fwd-dev-1",
		Mode:              "forward",
		IPv4:              netip.MustParseAddr("10.214.0.10"),
		IPv6:              netip.MustParseAddr("fd7e:7e40::10"),
		KeepaliveInterval: 500 * time.Millisecond,
		DeadTimeout:       3 * time.Second,
	})
	if err := mgr.Register(sessPC); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { _ = sessPC.Start(ctx) }()
	waitSessionConnected(t, sessPC)

	stk, err := New(Config{}, mgr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()

	tunOut := make(chan []byte, 32)
	stk.AttachTUN(chanWriter(tunOut))

	// 1. Forward TCP via TUN injection.
	pcIP := netip.MustParseAddr("10.214.0.1")
	dstIP := netip.MustParseAddr("93.184.216.34")
	srcPort := uint16(52001)
	dstPort := uint16(80)
	clientSeq := uint32(5000)

	stk.InjectForwardPacket(buildIPv4TCPPacket(pcIP, dstIP, srcPort, dstPort, clientSeq, 0, tcpFlagSYN, nil))
	var synAck []byte
	select {
	case synAck = <-tunOut:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forward TCP SYN-ACK on TUN")
	}
	_, _, sSeq, _, flags, _ := parseIPv4TCPPacket(t, synAck)
	if flags&(tcpFlagSYN|tcpFlagACK) != (tcpFlagSYN | tcpFlagACK) {
		t.Fatalf("expected SYN-ACK, got flags 0x%02x", flags)
	}

	clientSeq++
	serverSeq := sSeq + 1
	stk.InjectForwardPacket(buildIPv4TCPPacket(pcIP, dstIP, srcPort, dstPort, clientSeq, serverSeq, tcpFlagACK, nil))
	stk.InjectForwardPacket(buildIPv4TCPPacket(pcIP, dstIP, srcPort, dstPort, clientSeq, serverSeq, tcpFlagPSH|tcpFlagACK, []byte("ping")))

	deadline := time.Now().Add(2 * time.Second)
	var gotEcho string
	for time.Now().Before(deadline) {
		select {
		case pkt := <-tunOut:
			if len(pkt) >= 20 && pkt[9] == 6 {
				_, _, _, _, _, payload := parseIPv4TCPPacket(t, pkt)
				gotEcho += string(payload)
			}
		case <-time.After(30 * time.Millisecond):
		}
		if strings.Contains(gotEcho, "FWD_ECHO:ping") {
			break
		}
	}
	if !strings.Contains(gotEcho, "FWD_ECHO:ping") {
		t.Fatalf("expected FWD_ECHO:ping from forward TUN, got %q", gotEcho)
	}
	if flows := stk.ActiveFlows(); len(flows) == 0 {
		t.Fatal("expected at least one active flow while forward TCP stream is open")
	}

	// 2. Forward ICMP Echo via TUN injection.
	echoReq := buildIPv4ICMPPacket(pcIP, dstIP, 8, 0, 0x1234, 9, []byte("icmp-fwd"))
	stk.InjectForwardPacket(echoReq)

	var icmpReply []byte
	select {
	case pkt := <-tunOut:
		if len(pkt) >= 28 && pkt[9] == 1 {
			icmpReply = pkt
		} else {
			select {
			case pkt2 := <-tunOut:
				icmpReply = pkt2
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for forward ICMP reply")
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forward ICMP reply on TUN")
	}
	if icmpReply[9] != 1 || icmpReply[20] != 0 {
		t.Fatalf("expected ICMPv4 Echo Reply (type=0), got proto=%d type=%d", icmpReply[9], icmpReply[20])
	}
	if inetChecksum(icmpReply[:20]) != 0 || inetChecksum(icmpReply[20:]) != 0 {
		t.Fatalf("invalid IPv4/ICMPv4 checksum on forward ICMP reply: ip=0x%04x icmp=0x%04x", inetChecksum(icmpReply[:20]), inetChecksum(icmpReply[20:]))
	}
	if string(icmpReply[28:]) != "icmp-fwd" {
		t.Fatalf("ICMP echo payload mismatch: %q", string(icmpReply[28:]))
	}
}

func TestNetstackForwardHTTPUserAgentMaskingAndDNSTCP(t *testing.T) {
	mgr := session.NewManager(nil)
	linkPC, linkPhone := newPipeLinkPair("fwd-stealth-1")
	defer linkPC.Close()
	defer linkPhone.Close()

	const peerUA = "Mozilla/5.0 (Linux; Android 16; Pixel 10 Pro XL) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Mobile Safari/537.36"

	var (
		peerWriteMu sync.Mutex
		captureMu   sync.Mutex
		captured    []byte
		tcpOpens    int
	)
	sendPeerFrame := func(f proto.Frame) {
		peerWriteMu.Lock()
		defer peerWriteMu.Unlock()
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
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:   proto.Version,
					DeviceID:  hp.DeviceID,
					Mode:      hp.Mode,
					Status:    "ok",
					UserAgent: peerUA,
				})
				sendPeerFrame(ack)
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				sendPeerFrame(proto.EncodePing(proto.TypePong, ts))
			case proto.TypeTCPOpen:
				captureMu.Lock()
				tcpOpens++
				captureMu.Unlock()
				sendPeerFrame(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{
					StatusCode:    0,
					InitialWindow: proto.InitialWindow,
				}))
			case proto.TypeTCPData:
				captureMu.Lock()
				captured = append(captured, f.Payload...)
				captureMu.Unlock()
				sendPeerFrame(proto.Frame{
					Type:     proto.TypeTCPData,
					StreamID: f.StreamID,
					Payload:  append([]byte("HTTP_ECHO:"), f.Payload...),
				})
				sendPeerFrame(proto.EncodeTCPWindow(f.StreamID, uint32(len(f.Payload))))
			case proto.TypeTCPClose:
				sendPeerFrame(proto.EncodeTCPClose(f.StreamID, proto.TCPCloseFIN))
			}
		}
	}()

	// Mock UDP upstream + dns.Server for TCP :53 interception test.
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, rerr := pc.ReadFrom(buf)
			if rerr != nil {
				return
			}
			var req mdns.Msg
			if uerr := req.Unpack(buf[:n]); uerr != nil || len(req.Question) == 0 {
				continue
			}
			resp := new(mdns.Msg)
			resp.SetReply(&req)
			resp.Answer = append(resp.Answer, &mdns.A{
				Hdr: mdns.RR_Header{Name: req.Question[0].Name, Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: 60},
				A:   net.ParseIP("93.184.216.34").To4(),
			})
			wire, _ := resp.Pack()
			_, _ = pc.WriteTo(wire, addr)
		}
	}()
	dnsSrv, err := dns.NewServer(config.DNSConfig{
		Mode:      "udp",
		Upstreams: []string{"udp://" + pc.LocalAddr().String()},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	sessPC := session.New(linkPC, session.Options{
		DeviceID:          "fwd-stealth-1",
		Mode:              "forward",
		IPv4:              netip.MustParseAddr("10.214.0.10"),
		IPv6:              netip.MustParseAddr("fd7e:7e40::10"),
		KeepaliveInterval: 500 * time.Millisecond,
		DeadTimeout:       3 * time.Second,
	})
	if err := mgr.Register(sessPC); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { _ = sessPC.Start(ctx) }()
	waitSessionConnected(t, sessPC)

	stk, err := New(Config{MaskUserAgent: true}, mgr, dnsSrv)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()

	tunOut := make(chan []byte, 64)
	stk.AttachTUN(chanWriter(tunOut))

	pcIP := netip.MustParseAddr("10.214.0.1")

	// 0. UDP port 53 to virtual peer DNS IP 10.214.0.2:53 must be intercepted locally by dnsSrv.
	tunDNSIP := netip.MustParseAddr("10.214.0.2")
	uq := new(mdns.Msg)
	uq.SetQuestion("tunpeer.example.com.", mdns.TypeA)
	uqWire, _ := uq.Pack()
	stk.InjectForwardPacket(buildIPv4UDPPacket(pcIP, tunDNSIP, 54123, 53, uqWire))
	var udpDNSRespPkt []byte
	udpDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(udpDeadline) {
		select {
		case pkt := <-tunOut:
			if len(pkt) >= 28 && pkt[9] == 17 {
				sp, dp, payload := parseIPv4UDPPacket(t, pkt)
				if sp == 53 && dp == 54123 {
					var dr mdns.Msg
					if err := dr.Unpack(payload); err != nil {
						t.Fatalf("unpack UDP :53 DNS response: %v", err)
					}
					if len(dr.Answer) != 1 || dr.Answer[0].(*mdns.A).A.String() != "93.184.216.34" {
						t.Fatalf("unexpected UDP :53 DNS answer: %+v", dr.Answer)
					}
					udpDNSRespPkt = pkt
				}
			}
		case <-time.After(15 * time.Millisecond):
		}
		if udpDNSRespPkt != nil {
			break
		}
	}
	if udpDNSRespPkt == nil {
		t.Fatal("timed out waiting for UDP :53 reply from virtual peer DNS 10.214.0.2")
	}

	// 1. TCP port 53 to public resolver 8.8.8.8:53 must be intercepted locally by dnsSrv (never dialing peer OpenTCP).
	dnsExtIP := netip.MustParseAddr("8.8.8.8")
	stk.InjectForwardPacket(buildIPv4TCPPacket(pcIP, dnsExtIP, 53001, 53, 1000, 0, tcpFlagSYN, nil))
	var synAck []byte
	select {
	case synAck = <-tunOut:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TCP :53 SYN-ACK")
	}
	_, _, sSeq, _, flags, _ := parseIPv4TCPPacket(t, synAck)
	if flags&(tcpFlagSYN|tcpFlagACK) != (tcpFlagSYN | tcpFlagACK) {
		t.Fatalf("expected SYN-ACK for :53, got 0x%02x", flags)
	}
	q := new(mdns.Msg)
	q.SetQuestion("stealth.example.com.", mdns.TypeA)
	qWire, _ := q.Pack()
	tcpDNSReq := make([]byte, 2+len(qWire))
	binary.BigEndian.PutUint16(tcpDNSReq[:2], uint16(len(qWire)))
	copy(tcpDNSReq[2:], qWire)

	stk.InjectForwardPacket(buildIPv4TCPPacket(pcIP, dnsExtIP, 53001, 53, 1001, sSeq+1, tcpFlagACK, nil))
	stk.InjectForwardPacket(buildIPv4TCPPacket(pcIP, dnsExtIP, 53001, 53, 1001, sSeq+1, tcpFlagPSH|tcpFlagACK, tcpDNSReq))

	var tcpDNSResp []byte
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case pkt := <-tunOut:
			if len(pkt) >= 20 && pkt[9] == 6 {
				_, _, _, _, _, payload := parseIPv4TCPPacket(t, pkt)
				tcpDNSResp = append(tcpDNSResp, payload...)
			}
		case <-time.After(20 * time.Millisecond):
		}
		if len(tcpDNSResp) >= 2 {
			msgLen := int(binary.BigEndian.Uint16(tcpDNSResp[:2]))
			if len(tcpDNSResp) >= 2+msgLen {
				var dnsResp mdns.Msg
				if err := dnsResp.Unpack(tcpDNSResp[2 : 2+msgLen]); err != nil {
					t.Fatalf("unpack intercepted TCP :53 DNS response: %v", err)
				}
				if len(dnsResp.Answer) != 1 || dnsResp.Answer[0].(*mdns.A).A.String() != "93.184.216.34" {
					t.Fatalf("unexpected TCP :53 DNS answer: %+v", dnsResp.Answer)
				}
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for intercepted TCP :53 DNS response (got %d bytes)", len(tcpDNSResp))
		}
	}
	captureMu.Lock()
	opensAfterDNS := tcpOpens
	captureMu.Unlock()
	if opensAfterDNS != 0 {
		t.Fatalf("TCP :53 query leaked to peer OpenTCP (%d opens)", opensAfterDNS)
	}

	// 2. Forward plain HTTP over TUN must mask User-Agent to peer HelloPayload.UserAgent and strip proxy headers.
	dstHTTP := netip.MustParseAddr("93.184.216.34")
	stk.InjectForwardPacket(buildIPv4TCPPacket(pcIP, dstHTTP, 53002, 80, 2000, 0, tcpFlagSYN, nil))
	select {
	case synAck = <-tunOut:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for HTTP SYN-ACK")
	}
	_, _, sSeq, _, _, _ = parseIPv4TCPPacket(t, synAck)
	rawHTTP := "GET /video.mp4 HTTP/1.1\r\nHost: media.example.com\r\nUser-Agent: Roku/DVP-12.5 (Linux x86_64)\r\nX-Forwarded-For: 10.42.0.99\r\nVia: 1.1 tetherx\r\n\r\n"
	stk.InjectForwardPacket(buildIPv4TCPPacket(pcIP, dstHTTP, 53002, 80, 2001, sSeq+1, tcpFlagACK, nil))
	stk.InjectForwardPacket(buildIPv4TCPPacket(pcIP, dstHTTP, 53002, 80, 2001, sSeq+1, tcpFlagPSH|tcpFlagACK, []byte(rawHTTP)))

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		captureMu.Lock()
		got := string(captured)
		captureMu.Unlock()
		if strings.Contains(got, peerUA) {
			if strings.Contains(got, "Roku/DVP") || strings.Contains(got, "X-Forwarded-For") || strings.Contains(got, "Via:") {
				t.Fatalf("plain HTTP headers leaked unmasked: %q", got)
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for masked HTTP request on peer, got %q", got)
		}
	}

	// 3. Binary TLS ClientHello must pass through byte-for-byte without modification.
	captureMu.Lock()
	captured = nil
	captureMu.Unlock()
	stk.InjectForwardPacket(buildIPv4TCPPacket(pcIP, dstHTTP, 53003, 443, 3000, 0, tcpFlagSYN, nil))
	var tlsSynAck []byte
	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		select {
		case pkt := <-tunOut:
			if len(pkt) >= 20 && pkt[9] == 6 {
				sp, dp, _, _, fl, _ := parseIPv4TCPPacket(t, pkt)
				if sp == 443 && dp == 53003 && (fl&(tcpFlagSYN|tcpFlagACK)) == (tcpFlagSYN|tcpFlagACK) {
					tlsSynAck = pkt
				}
			}
		case <-time.After(15 * time.Millisecond):
		}
		if tlsSynAck != nil {
			break
		}
	}
	if tlsSynAck == nil {
		t.Fatal("timed out waiting for TLS SYN-ACK")
	}
	_, _, sSeq, _, _, _ = parseIPv4TCPPacket(t, tlsSynAck)
	tlsBytes := []byte("\x16\x03\x01\x00\x20User-Agent: keep-binary-verbatim\x00\x00")
	stk.InjectForwardPacket(buildIPv4TCPPacket(pcIP, dstHTTP, 53003, 443, 3001, sSeq+1, tcpFlagACK, nil))
	stk.InjectForwardPacket(buildIPv4TCPPacket(pcIP, dstHTTP, 53003, 443, 3001, sSeq+1, tcpFlagPSH|tcpFlagACK, tlsBytes))

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		captureMu.Lock()
		got := bytes.Clone(captured)
		captureMu.Unlock()
		if bytes.Contains(got, tlsBytes) {
			break
		}
		time.Sleep(15 * time.Millisecond)
		if time.Now().After(deadline) {
			t.Fatalf("binary TLS bytes were altered or dropped: %q", string(got))
		}
	}
}

func TestNetstackForwardUDPUsesAllocUDPFlowHandlerWithoutCollidingWithSetUDPHandler(t *testing.T) {
	mgr := session.NewManager(nil)
	linkPC, linkPhone := newPipeLinkPair("fwd-udp-dev")
	defer linkPC.Close()
	defer linkPhone.Close()

	var peerWriteMu sync.Mutex
	sendPeerFrame := func(f proto.Frame) {
		peerWriteMu.Lock()
		defer peerWriteMu.Unlock()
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
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:  proto.Version,
					DeviceID: hp.DeviceID,
					Mode:     hp.Mode,
					Status:   "ok",
				})
				sendPeerFrame(ack)
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				sendPeerFrame(proto.EncodePing(proto.TypePong, ts))
			case proto.TypeUDPDatagram:
				u, err := proto.DecodeUDPDatagram(f)
				if err == nil {
					resp, _ := proto.EncodeUDPDatagram(f.StreamID, proto.UDPDatagramPayload{
						SrcPort: u.DstPort,
						DstIP:   u.DstIP,
						DstPort: u.SrcPort,
						Data:    append([]byte("FWD_UDP:"), u.Data...),
					})
					sendPeerFrame(resp)
				}
			}
		}
	}()

	sessPC := session.New(linkPC, session.Options{
		DeviceID:          "fwd-udp-dev",
		Mode:              "forward",
		IPv4:              netip.MustParseAddr("10.214.0.10"),
		IPv6:              netip.MustParseAddr("fd7e:7e40::10"),
		KeepaliveInterval: 500 * time.Millisecond,
		DeadTimeout:       3 * time.Second,
	})
	if err := mgr.Register(sessPC); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { _ = sessPC.Start(ctx) }()
	waitSessionConnected(t, sessPC)

	// Simulate SOCKS5 UDP relay registering legacy SetUDPHandler on the same session.
	socksCh := make(chan string, 1)
	sessPC.SetUDPHandler(func(_ uint16, pkt proto.UDPDatagramPayload) {
		socksCh <- string(pkt.Data)
	})

	stk, err := New(Config{}, mgr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()

	tunOut := make(chan []byte, 32)
	stk.AttachTUN(chanWriter(tunOut))

	pcIP := netip.MustParseAddr("10.214.0.1")
	dstIP := netip.MustParseAddr("93.184.216.34")
	stk.InjectForwardPacket(buildIPv4UDPPacket(pcIP, dstIP, 55100, 9000, []byte("tun-dgram")))

	select {
	case pkt := <-tunOut:
		sport, dport, payload := parseIPv4UDPPacket(t, pkt)
		if sport != 9000 || dport != 55100 || string(payload) != "FWD_UDP:tun-dgram" {
			t.Fatalf("unexpected forward UDP reply: %d->%d %q", sport, dport, string(payload))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forward UDP reply on TUN")
	}

	// Verify SOCKS5 legacy UDP handler was NOT overwritten and still works independently.
	if err := sessPC.SendUDP(12000, netip.MustParseAddrPort("1.1.1.1:5353"), []byte("socks-dgram")); err != nil {
		t.Fatalf("SendUDP failed: %v", err)
	}
	select {
	case got := <-socksCh:
		if got != "FWD_UDP:socks-dgram" {
			t.Fatalf("expected SOCKS5 legacy UDP reply FWD_UDP:socks-dgram, got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SOCKS5 legacy UDP handler reply")
	}
}

type mockICMPPacketConn struct {
	net.PacketConn
	mu    sync.Mutex
	reply []byte
	ready chan struct{}
	once  sync.Once
}

func (m *mockICMPPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	msg, err := icmp.ParseMessage(1, p)
	if err != nil {
		return 0, err
	}
	echo := msg.Body.(*icmp.Echo)
	resp := icmp.Message{
		Type: xipv4.ICMPTypeEchoReply,
		Code: 0,
		Body: &icmp.Echo{
			ID:   echo.ID,
			Seq:  echo.Seq,
			Data: echo.Data,
		},
	}
	wire, err := resp.Marshal(nil)
	if err != nil {
		return 0, err
	}
	m.mu.Lock()
	m.reply = wire
	m.mu.Unlock()
	m.once.Do(func() { close(m.ready) })
	return len(p), nil
}

func (m *mockICMPPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	<-m.ready
	m.mu.Lock()
	defer m.mu.Unlock()
	n := copy(p, m.reply)
	return n, &net.UDPAddr{IP: net.ParseIP("8.8.8.8")}, nil
}

func (m *mockICMPPacketConn) Close() error                       { return nil }
func (m *mockICMPPacketConn) LocalAddr() net.Addr                { return &net.UDPAddr{} }
func (m *mockICMPPacketConn) SetDeadline(t time.Time) error      { return nil }
func (m *mockICMPPacketConn) SetReadDeadline(t time.Time) error  { return nil }
func (m *mockICMPPacketConn) SetWriteDeadline(t time.Time) error { return nil }

func TestNetstackReverseUDPAndICMP(t *testing.T) {
	// Local loopback UDP echo server.
	udpSrv, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udpSrv.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, rerr := udpSrv.ReadFrom(buf)
			if rerr != nil {
				return
			}
			_, _ = udpSrv.WriteTo(append([]byte("ECHO:"), buf[:n]...), addr)
		}
	}()
	udpAddr := netip.MustParseAddrPort(udpSrv.LocalAddr().String())

	mgr := session.NewManager(nil)
	linkPC, linkPhone := newPipeLinkPair("icmp-dev-1")
	defer linkPC.Close()
	defer linkPhone.Close()

	phoneIP := netip.MustParseAddr("10.214.0.10")
	sessPC := session.New(linkPC, session.Options{
		DeviceID:          "icmp-dev-1",
		Mode:              "both",
		IPv4:              phoneIP,
		KeepaliveInterval: 500 * time.Millisecond,
		DeadTimeout:       3 * time.Second,
	})
	sessPhone := session.New(linkPhone, session.Options{
		DeviceID:          "icmp-dev-1",
		Mode:              "both",
		IPv4:              phoneIP,
		KeepaliveInterval: 500 * time.Millisecond,
		DeadTimeout:       3 * time.Second,
	})
	rxCh := make(chan []byte, 16)
	sessPhone.SetInboundIPHandler(func(pkt []byte) {
		rxCh <- append([]byte(nil), pkt...)
	})
	if err := mgr.Register(sessPC); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = sessPC.Start(ctx) }()
	go func() { _ = sessPhone.Start(ctx) }()
	waitSessionConnected(t, sessPC)

	stk, err := New(Config{
		AllowLoopback: true,
		ICMPDialer: func(network string) (net.PacketConn, error) {
			return &mockICMPPacketConn{ready: make(chan struct{})}, nil
		},
	}, mgr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()

	// 1. Reverse non-53 UDP echo.
	stk.InjectReversePacket("icmp-dev-1", buildIPv4UDPPacket(phoneIP, udpAddr.Addr(), 54000, udpAddr.Port(), []byte("datagram")))
	select {
	case pkt := <-rxCh:
		sport, dport, payload := parseIPv4UDPPacket(t, pkt)
		if sport != udpAddr.Port() || dport != 54000 || string(payload) != "ECHO:datagram" {
			t.Fatalf("unexpected reverse UDP echo: %d->%d %q", sport, dport, string(payload))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for reverse UDP echo")
	}

	// 2. Gateway ICMP ping (10.214.0.1) answered directly by gVisor.
	stk.InjectReversePacket("icmp-dev-1", buildIPv4ICMPPacket(phoneIP, netip.MustParseAddr("10.214.0.1"), 8, 0, 7, 1, []byte("gw-ping")))
	select {
	case pkt := <-rxCh:
		if pkt[9] != 1 || pkt[20] != 0 || string(pkt[28:]) != "gw-ping" {
			t.Fatalf("unexpected gateway ICMP reply: proto=%d type=%d payload=%q", pkt[9], pkt[20], string(pkt[28:]))
		}
		if inetChecksum(pkt[:20]) != 0 || inetChecksum(pkt[20:]) != 0 {
			t.Fatalf("invalid IPv4/ICMPv4 checksum on gateway reply: ip=0x%04x icmp=0x%04x", inetChecksum(pkt[:20]), inetChecksum(pkt[20:]))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for gateway ICMP reply")
	}

	// 3. External ICMP ping (8.8.8.8) relayed via ICMPDialer.
	stk.InjectReversePacket("icmp-dev-1", buildIPv4ICMPPacket(phoneIP, netip.MustParseAddr("8.8.8.8"), 8, 0, 99, 2, []byte("ext-ping")))
	select {
	case pkt := <-rxCh:
		if pkt[9] != 1 || pkt[20] != 0 || string(pkt[28:]) != "ext-ping" {
			t.Fatalf("unexpected external ICMP reply: proto=%d type=%d payload=%q", pkt[9], pkt[20], string(pkt[28:]))
		}
		if inetChecksum(pkt[:20]) != 0 || inetChecksum(pkt[20:]) != 0 {
			t.Fatalf("invalid IPv4/ICMPv4 checksum on external ICMP reply: ip=0x%04x icmp=0x%04x", inetChecksum(pkt[:20]), inetChecksum(pkt[20:]))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for external ICMP reply")
	}
}

func TestNetstackTUNToLANRoundTrip(t *testing.T) {
	// Mock DNS upstream to verify :53 DNS from device still routes to revStack -> dns.Server.
	dnsPC, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer dnsPC.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, rerr := dnsPC.ReadFrom(buf)
			if rerr != nil {
				return
			}
			var req mdns.Msg
			if uerr := req.Unpack(buf[:n]); uerr != nil || len(req.Question) == 0 {
				continue
			}
			resp := new(mdns.Msg)
			resp.SetReply(&req)
			resp.Answer = append(resp.Answer, &mdns.A{
				Hdr: mdns.RR_Header{Name: req.Question[0].Name, Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: 60},
				A:   net.ParseIP("10.214.0.10").To4(),
			})
			wire, _ := resp.Pack()
			_, _ = dnsPC.WriteTo(wire, addr)
		}
	}()
	dnsSrv, err := dns.NewServer(config.DNSConfig{
		Mode:      "udp",
		Upstreams: []string{"udp://" + dnsPC.LocalAddr().String()},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	mgr := session.NewManager(nil)
	linkPC, linkPhone := newPipeLinkPair("tun-lan-dev")
	defer linkPC.Close()
	defer linkPhone.Close()

	gwV4 := netip.MustParseAddr("10.214.0.1")
	gwV6 := netip.MustParseAddr("fd7e:7e40::1")
	devV4 := netip.MustParseAddr("10.214.0.10")
	devV6 := netip.MustParseAddr("fd7e:7e40::10")

	sessPC := session.New(linkPC, session.Options{
		DeviceID:          "tun-lan-dev",
		Mode:              "both",
		IPv4:              devV4,
		IPv6:              devV6,
		KeepaliveInterval: 500 * time.Millisecond,
		DeadTimeout:       3 * time.Second,
	})
	sessPhone := session.New(linkPhone, session.Options{
		DeviceID:          "tun-lan-dev",
		Mode:              "both",
		IPv4:              devV4,
		IPv6:              devV6,
		KeepaliveInterval: 500 * time.Millisecond,
		DeadTimeout:       3 * time.Second,
	})

	phoneRx := make(chan []byte, 16)
	sessPhone.SetInboundIPHandler(func(pkt []byte) {
		phoneRx <- append([]byte(nil), pkt...)
	})
	if err := mgr.Register(sessPC); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = sessPC.Start(ctx) }()
	go func() { _ = sessPhone.Start(ctx) }()
	waitSessionConnected(t, sessPC)

	stk, err := New(Config{}, mgr, dnsSrv)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()

	tunOut := make(chan []byte, 16)
	stk.AttachTUN(chanWriter(tunOut))

	// 1. TUN -> LAN IPv4 TCP SYN -> device replies SYN-ACK -> arrives on TUN writer.
	syn := buildIPv4TCPPacket(gwV4, devV4, 51234, 2222, 100, 0, tcpFlagSYN, nil)
	stk.InjectForwardPacket(syn)
	select {
	case got := <-phoneRx:
		if !bytes.Equal(got, syn) {
			t.Fatalf("expected phone to receive TUN SYN, got %x", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TUN -> LAN SYN on phone")
	}

	synAck := buildIPv4TCPPacket(devV4, gwV4, 2222, 51234, 200, 101, tcpFlagSYN|tcpFlagACK, nil)
	stk.InjectReversePacket("tun-lan-dev", synAck)
	select {
	case got := <-tunOut:
		if !bytes.Equal(got, synAck) {
			t.Fatalf("expected TUN writer to receive LAN TCP SYN-ACK, got %x", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for LAN TCP SYN-ACK on TUN")
	}

	// 2. TUN -> LAN IPv6 UDP -> device replies -> arrives on TUN writer.
	udpReqV6 := buildIPv6UDPPacket(gwV6, devV6, 52345, 7000, []byte("lan-v6-req"))
	stk.InjectForwardPacket(udpReqV6)
	select {
	case got := <-phoneRx:
		if !bytes.Equal(got, udpReqV6) {
			t.Fatalf("expected phone to receive TUN IPv6 UDP, got %x", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TUN -> LAN IPv6 UDP on phone")
	}

	udpRespV6 := buildIPv6UDPPacket(devV6, gwV6, 7000, 52345, []byte("lan-v6-resp"))
	stk.InjectReversePacket("tun-lan-dev", udpRespV6)
	select {
	case got := <-tunOut:
		if !bytes.Equal(got, udpRespV6) {
			t.Fatalf("expected TUN writer to receive LAN IPv6 UDP reply, got %x", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for LAN IPv6 UDP reply on TUN")
	}

	// 3. Unsolicited :53 DNS from device to gateway still routes to revStack -> dns.Server (not TUN).
	q := new(mdns.Msg)
	q.SetQuestion("phone.tetherx.lan.", mdns.TypeA)
	qWire, _ := q.Pack()
	stk.InjectReversePacket("tun-lan-dev", buildIPv4UDPPacket(devV4, gwV4, 59999, 53, qWire))
	select {
	case got := <-phoneRx:
		sport, dport, payload := parseIPv4UDPPacket(t, got)
		if sport != 53 || dport != 59999 {
			t.Fatalf("unexpected DNS reply ports: %d->%d", sport, dport)
		}
		var resp mdns.Msg
		if err := resp.Unpack(payload); err != nil || len(resp.Answer) != 1 {
			t.Fatalf("unexpected DNS reply from revStack: err=%v ans=%v", err, resp.Answer)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for gateway :53 DNS reply via revStack")
	}
}

type chanWriter chan []byte

func (c chanWriter) Write(p []byte) (int, error) {
	cp := append([]byte(nil), p...)
	c <- cp
	return len(p), nil
}

func waitSessionConnected(t *testing.T, s *session.Session) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s.Stats().Connected {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("session %s did not finish handshake in time", s.Serial())
}

const (
	tcpFlagFIN = 0x01
	tcpFlagSYN = 0x02
	tcpFlagRST = 0x04
	tcpFlagPSH = 0x08
	tcpFlagACK = 0x10
)

func buildIPv4TCPPacket(src, dst netip.Addr, sport, dport uint16, seq, ack uint32, flags uint8, payload []byte) []byte {
	totalLen := 20 + 20 + len(payload)
	pkt := make([]byte, totalLen)
	pkt[0] = 0x45
	binary.BigEndian.PutUint16(pkt[2:4], uint16(totalLen))
	pkt[8] = 64
	pkt[9] = 6
	s4 := src.As4()
	d4 := dst.As4()
	copy(pkt[12:16], s4[:])
	copy(pkt[16:20], d4[:])
	binary.BigEndian.PutUint16(pkt[10:12], inetChecksum(pkt[:20]))

	tcp := pkt[20:]
	binary.BigEndian.PutUint16(tcp[0:2], sport)
	binary.BigEndian.PutUint16(tcp[2:4], dport)
	binary.BigEndian.PutUint32(tcp[4:8], seq)
	binary.BigEndian.PutUint32(tcp[8:12], ack)
	tcp[12] = 5 << 4
	tcp[13] = flags
	binary.BigEndian.PutUint16(tcp[14:16], 65535)
	copy(tcp[20:], payload)
	binary.BigEndian.PutUint16(tcp[16:18], pseudoV4Checksum(s4, d4, 6, tcp))
	return pkt
}

func parseIPv4TCPPacket(t *testing.T, pkt []byte) (sport, dport uint16, seq, ack uint32, flags uint8, payload []byte) {
	t.Helper()
	if len(pkt) < 40 {
		t.Fatalf("short IPv4 TCP packet: %d bytes", len(pkt))
	}
	ihl := int(pkt[0]&0x0f) * 4
	tcp := pkt[ihl:]
	dataOff := int(tcp[12]>>4) * 4
	sport = binary.BigEndian.Uint16(tcp[0:2])
	dport = binary.BigEndian.Uint16(tcp[2:4])
	seq = binary.BigEndian.Uint32(tcp[4:8])
	ack = binary.BigEndian.Uint32(tcp[8:12])
	flags = tcp[13]
	payload = tcp[dataOff:]
	return
}

func buildIPv4UDPPacket(src, dst netip.Addr, sport, dport uint16, payload []byte) []byte {
	udpLen := 8 + len(payload)
	totalLen := 20 + udpLen
	pkt := make([]byte, totalLen)
	pkt[0] = 0x45
	binary.BigEndian.PutUint16(pkt[2:4], uint16(totalLen))
	pkt[8] = 64
	pkt[9] = 17
	s4 := src.As4()
	d4 := dst.As4()
	copy(pkt[12:16], s4[:])
	copy(pkt[16:20], d4[:])
	binary.BigEndian.PutUint16(pkt[10:12], inetChecksum(pkt[:20]))

	udp := pkt[20:]
	binary.BigEndian.PutUint16(udp[0:2], sport)
	binary.BigEndian.PutUint16(udp[2:4], dport)
	binary.BigEndian.PutUint16(udp[4:6], uint16(udpLen))
	copy(udp[8:], payload)
	csum := pseudoV4Checksum(s4, d4, 17, udp)
	if csum == 0 {
		csum = 0xffff
	}
	binary.BigEndian.PutUint16(udp[6:8], csum)
	return pkt
}

func parseIPv4UDPPacket(t *testing.T, pkt []byte) (sport, dport uint16, payload []byte) {
	t.Helper()
	if len(pkt) < 28 {
		t.Fatalf("short IPv4 UDP packet: %d bytes", len(pkt))
	}
	ihl := int(pkt[0]&0x0f) * 4
	udp := pkt[ihl:]
	sport = binary.BigEndian.Uint16(udp[0:2])
	dport = binary.BigEndian.Uint16(udp[2:4])
	uLen := int(binary.BigEndian.Uint16(udp[4:6]))
	payload = udp[8:uLen]
	return
}

func buildIPv6UDPPacket(src, dst netip.Addr, sport, dport uint16, payload []byte) []byte {
	udpLen := 8 + len(payload)
	pkt := make([]byte, 40+udpLen)
	pkt[0] = 0x60
	binary.BigEndian.PutUint16(pkt[4:6], uint16(udpLen))
	pkt[6] = 17
	pkt[7] = 64
	s16 := src.As16()
	d16 := dst.As16()
	copy(pkt[8:24], s16[:])
	copy(pkt[24:40], d16[:])

	udp := pkt[40:]
	binary.BigEndian.PutUint16(udp[0:2], sport)
	binary.BigEndian.PutUint16(udp[2:4], dport)
	binary.BigEndian.PutUint16(udp[4:6], uint16(udpLen))
	copy(udp[8:], payload)
	csum := pseudoV6Checksum(s16, d16, 17, udp)
	if csum == 0 {
		csum = 0xffff
	}
	binary.BigEndian.PutUint16(udp[6:8], csum)
	return pkt
}

func buildIPv4ICMPPacket(src, dst netip.Addr, typ, code uint8, id, seq uint16, payload []byte) []byte {
	icmpLen := 8 + len(payload)
	totalLen := 20 + icmpLen
	pkt := make([]byte, totalLen)
	pkt[0] = 0x45
	binary.BigEndian.PutUint16(pkt[2:4], uint16(totalLen))
	pkt[8] = 64
	pkt[9] = 1
	s4 := src.As4()
	d4 := dst.As4()
	copy(pkt[12:16], s4[:])
	copy(pkt[16:20], d4[:])
	binary.BigEndian.PutUint16(pkt[10:12], inetChecksum(pkt[:20]))

	icmp := pkt[20:]
	icmp[0] = typ
	icmp[1] = code
	binary.BigEndian.PutUint16(icmp[4:6], id)
	binary.BigEndian.PutUint16(icmp[6:8], seq)
	copy(icmp[8:], payload)
	binary.BigEndian.PutUint16(icmp[2:4], inetChecksum(icmp))
	return pkt
}

func inetChecksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(b[i : i+2]))
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^uint16(sum)
}

func pseudoV4Checksum(src, dst [4]byte, protoNum uint8, seg []byte) uint16 {
	var pseudo [12]byte
	copy(pseudo[0:4], src[:])
	copy(pseudo[4:8], dst[:])
	pseudo[9] = protoNum
	binary.BigEndian.PutUint16(pseudo[10:12], uint16(len(seg)))
	buf := make([]byte, len(pseudo)+len(seg))
	copy(buf, pseudo[:])
	copy(buf[len(pseudo):], seg)
	return inetChecksum(buf)
}

func pseudoV6Checksum(src, dst [16]byte, protoNum uint8, seg []byte) uint16 {
	var pseudo [40]byte
	copy(pseudo[0:16], src[:])
	copy(pseudo[16:32], dst[:])
	binary.BigEndian.PutUint32(pseudo[32:36], uint32(len(seg)))
	pseudo[39] = protoNum
	buf := make([]byte, len(pseudo)+len(seg))
	copy(buf, pseudo[:])
	copy(buf[len(pseudo):], seg)
	return inetChecksum(buf)
}
