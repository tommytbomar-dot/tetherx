package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/dns"
	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/transport"
)

type testLink struct {
	net.Conn
	kind   transport.Kind
	serial string
}

func (l *testLink) Kind() transport.Kind { return l.kind }
func (l *testLink) Serial() string       { return l.serial }

func startMockDeviceSession(t *testing.T, ctx context.Context, mgr *session.Manager, serial, mode string) *session.Session {
	t.Helper()
	c1, c2 := net.Pipe()
	pcLink := &testLink{Conn: c1, kind: transport.KindADB, serial: serial}
	peerLink := &testLink{Conn: c2, kind: transport.KindADB, serial: serial}

	t.Cleanup(func() {
		_ = pcLink.Close()
		_ = peerLink.Close()
	})

	go runMockPeer(peerLink, serial)

	sess := session.New(pcLink, session.Options{
		DeviceID:          serial,
		DeviceName:        "Mock-" + serial,
		Mode:              mode,
		KeepaliveInterval: 200 * time.Millisecond,
		DeadTimeout:       2 * time.Second,
		HandshakeTimeout:  2 * time.Second,
	})
	if err := mgr.Register(sess); err != nil {
		t.Fatalf("Register(%s): %v", serial, err)
	}
	go func() {
		_ = sess.Start(ctx)
	}()

	// Wait for handshake completion by polling Stats().Connected.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sess.Stats().Connected {
			return sess
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("session %s did not become ready", serial)
	return nil
}

func runMockPeer(link io.ReadWriteCloser, tag string) {
	var writeMu sync.Mutex
	var wbuf bytes.Buffer
	writeFrame := func(f proto.Frame) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		wbuf.Reset()
		if err := proto.EncodeFrame(&wbuf, f); err != nil {
			return err
		}
		_, err := link.Write(wbuf.Bytes())
		return err
	}

	type streamState struct {
		dst string
	}
	var stMu sync.Mutex
	streams := make(map[uint16]*streamState)

	for {
		f, err := proto.DecodeFrame(link)
		if err != nil {
			return
		}
		switch f.Type {
		case proto.TypeHello:
			hp, err := proto.DecodeHello(f.Payload)
			if err != nil {
				return
			}
			ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
				Version:      proto.Version,
				DeviceID:     hp.DeviceID,
				DeviceName:   "Mock-" + tag,
				Capabilities: []string{"forward", "reverse", "lan", "ipv6"},
				Mode:         hp.Mode,
				IPv4:         hp.IPv4,
				IPv6:         hp.IPv6,
				MTU:          hp.MTU,
				Status:       "ok",
			})
			_ = writeFrame(ack)
		case proto.TypePing:
			ts, err := proto.DecodePing(f.Payload)
			if err == nil {
				_ = writeFrame(proto.EncodePing(proto.TypePong, ts))
			}
		case proto.TypeTCPOpen:
			req, err := proto.DecodeTCPOpen(f)
			if err != nil {
				_ = writeFrame(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{StatusCode: 1}))
				continue
			}
			dst := netip.AddrPortFrom(req.DstIP, req.DstPort).String()
			stMu.Lock()
			streams[f.StreamID] = &streamState{dst: dst}
			stMu.Unlock()
			_ = writeFrame(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{
				StatusCode:    0,
				InitialWindow: proto.InitialWindow,
			}))
		case proto.TypeTCPData:
			stMu.Lock()
			st := streams[f.StreamID]
			stMu.Unlock()
			if st == nil {
				continue
			}
			_ = writeFrame(proto.EncodeTCPWindow(f.StreamID, uint32(len(f.Payload))))
			var reply []byte
			if strings.HasPrefix(string(f.Payload), "GET ") {
				body := fmt.Sprintf("%s:%s:ok", tag, st.dst)
				reply = []byte(fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body))
			} else {
				reply = []byte(fmt.Sprintf("%s:%s:%s", tag, st.dst, string(f.Payload)))
			}
			_ = writeFrame(proto.Frame{
				Type:     proto.TypeTCPData,
				StreamID: f.StreamID,
				Payload:  reply,
			})
		case proto.TypeTCPClose:
			flags, err := proto.DecodeTCPClose(f.Payload)
			if err == nil {
				stMu.Lock()
				delete(streams, f.StreamID)
				stMu.Unlock()
				_ = writeFrame(proto.EncodeTCPClose(f.StreamID, flags))
			}
		case proto.TypeUDPDatagram:
			u, err := proto.DecodeUDPDatagram(f)
			if err != nil {
				continue
			}
			resp, _ := proto.EncodeUDPDatagram(f.StreamID, proto.UDPDatagramPayload{
				SrcPort: u.DstPort,
				DstIP:   u.DstIP,
				DstPort: u.SrcPort,
				Data:    []byte(fmt.Sprintf("%s:%s:%s", tag, netip.AddrPortFrom(u.DstIP, u.DstPort), string(u.Data))),
			})
			_ = writeFrame(resp)
		}
	}
}

func startMockProxyDNS(t *testing.T) *dns.Server {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dns udp: %v", err)
	}
	msrv := &mdns.Server{
		PacketConn: pc,
		Handler: mdns.HandlerFunc(func(w mdns.ResponseWriter, r *mdns.Msg) {
			resp := new(mdns.Msg)
			resp.SetReply(r)
			if len(r.Question) > 0 {
				q := r.Question[0]
				switch q.Qtype {
				case mdns.TypeA:
					if strings.EqualFold(q.Name, "echo.example.com.") {
						rr, _ := mdns.NewRR(fmt.Sprintf("%s 60 IN A 93.184.216.34", q.Name))
						resp.Answer = append(resp.Answer, rr)
					}
				case mdns.TypeAAAA:
					if strings.EqualFold(q.Name, "v6only.example.com.") {
						rr, _ := mdns.NewRR(fmt.Sprintf("%s 60 IN AAAA 2001:db8::42", q.Name))
						resp.Answer = append(resp.Answer, rr)
					}
				}
			}
			_ = w.WriteMsg(resp)
		}),
	}
	ready := make(chan struct{})
	msrv.NotifyStartedFunc = func() { close(ready) }
	go func() { _ = msrv.ActivateAndServe() }()
	<-ready
	t.Cleanup(func() { _ = msrv.Shutdown() })

	blPath := filepath.Join(t.TempDir(), "block.txt")
	if err := writeTestFile(blPath, "0.0.0.0 blocked.example.com\n"); err != nil {
		t.Fatal(err)
	}

	dnsSrv, err := dns.NewServer(config.DNSConfig{
		Mode:           "auto",
		Upstreams:      []string{"udp://" + pc.LocalAddr().String()},
		BlocklistPaths: []string{blPath},
	}, nil)
	if err != nil {
		t.Fatalf("dns.NewServer: %v", err)
	}
	return dnsSrv
}

func writeTestFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}

func TestSOCKS5AndHTTPConnectRouteOverSessionAndLAN(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	leases, err := config.NewLeaseStore(filepath.Join(t.TempDir(), "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(leases)

	// dev-lan gets 10.214.0.10 / fd7e:7e40::10 and has mode "lan" (not forward-capable).
	startMockDeviceSession(t, ctx, mgr, "dev-lan", "lan")
	// dev-primary gets 10.214.0.11 / fd7e:7e40::11 and is PrimaryForward().
	startMockDeviceSession(t, ctx, mgr, "dev-primary", "both")

	if got := mgr.PrimaryForward(); got == nil || got.Serial() != "dev-primary" {
		t.Fatalf("expected PrimaryForward dev-primary, got %v", got)
	}

	dnsSrv := startMockProxyDNS(t)

	socksLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socksLn.Close()
	socks := NewSOCKS5(socksLn.Addr().String(), mgr.PrimaryForward, dnsSrv)
	socks.SetManager(mgr)
	go func() { _ = socks.Serve(ctx, socksLn) }()

	httpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer httpLn.Close()
	httpProxy := NewHTTPConnect(httpLn.Addr().String(), mgr.PrimaryForward, dnsSrv)
	httpProxy.SetManager(mgr)
	go func() { _ = httpProxy.Serve(ctx, httpLn) }()

	// 1. SOCKS5 domain target routes via dnsSrv -> 93.184.216.34 on PrimaryForward (dev-primary).
	if got := socks5RoundTrip(t, socksLn.Addr().String(), 0x03, "echo.example.com", 9000, "hello-domain"); got != "dev-primary:93.184.216.34:9000:hello-domain" {
		t.Fatalf("SOCKS5 domain mismatch: got %q", got)
	}

	// 2. SOCKS5 IPv4 target routes to PrimaryForward (dev-primary).
	if got := socks5RoundTrip(t, socksLn.Addr().String(), 0x01, "198.51.100.5", 80, "hello-v4"); got != "dev-primary:198.51.100.5:80:hello-v4" {
		t.Fatalf("SOCKS5 IPv4 mismatch: got %q", got)
	}

	// 3. SOCKS5 IPv6-only domain resolves AAAA -> 2001:db8::42.
	if got := socks5RoundTrip(t, socksLn.Addr().String(), 0x03, "v6only.example.com", 443, "hello-v6"); got != "dev-primary:[2001:db8::42]:443:hello-v6" {
		t.Fatalf("SOCKS5 AAAA mismatch: got %q", got)
	}

	// 4. SOCKS5 blocked domain must be rejected cleanly.
	if err := socks5ExpectFailure(socksLn.Addr().String(), 0x03, "blocked.example.com", 80); err == nil {
		t.Fatal("expected SOCKS5 failure for blocked.example.com")
	}

	// 5. SOCKS5 10.214.0.10 routes directly to Virtual LAN session dev-lan (NOT dev-primary).
	if got := socks5RoundTrip(t, socksLn.Addr().String(), 0x01, "10.214.0.10", 8022, "hello-lan-v4"); got != "dev-lan:10.214.0.10:8022:hello-lan-v4" {
		t.Fatalf("SOCKS5 LAN v4 routing mismatch: got %q", got)
	}

	// 6. SOCKS5 fd7e:7e40::10 routes directly to Virtual LAN session dev-lan.
	if got := socks5RoundTrip(t, socksLn.Addr().String(), 0x04, "fd7e:7e40::10", 8022, "hello-lan-v6"); got != "dev-lan:[fd7e:7e40::10]:8022:hello-lan-v6" {
		t.Fatalf("SOCKS5 LAN v6 routing mismatch: got %q", got)
	}

	// 7. Unleased LAN IP 10.214.0.99 must fail rather than leaking to PrimaryForward.
	if err := socks5ExpectFailure(socksLn.Addr().String(), 0x01, "10.214.0.99", 80); err == nil {
		t.Fatal("expected SOCKS5 failure for unleased LAN IP 10.214.0.99")
	}

	// 8. HTTP CONNECT domain target routes via dnsSrv -> dev-primary (including pipelined bytes).
	if got := httpConnectRoundTrip(t, httpLn.Addr().String(), "echo.example.com:443", "connect-domain"); got != "dev-primary:93.184.216.34:443:connect-domain" {
		t.Fatalf("HTTP CONNECT domain mismatch: got %q", got)
	}

	// 9. HTTP CONNECT IPv4 Virtual LAN target 10.214.0.10 routes to dev-lan.
	if got := httpConnectRoundTrip(t, httpLn.Addr().String(), "10.214.0.10:8080", "connect-lan"); got != "dev-lan:10.214.0.10:8080:connect-lan" {
		t.Fatalf("HTTP CONNECT LAN mismatch: got %q", got)
	}

	// 10. Plain HTTP proxy fallback over HTTPConnect.
	req, err := http.NewRequest(http.MethodGet, "http://echo.example.com/test", nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.DialTimeout("tcp", httpLn.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := req.WriteProxy(c); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		t.Fatalf("plain HTTP proxy read response: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "dev-primary:93.184.216.34:80:ok" {
		t.Fatalf("plain HTTP proxy body mismatch: got %q", string(body))
	}
}

func TestSOCKS5UDPAssociateAndPortForward(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	leases, err := config.NewLeaseStore(filepath.Join(t.TempDir(), "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(leases)
	startMockDeviceSession(t, ctx, mgr, "dev-lan", "lan")
	startMockDeviceSession(t, ctx, mgr, "dev-primary", "both")

	dnsSrv := startMockProxyDNS(t)

	socksLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socksLn.Close()
	socks := NewSOCKS5(socksLn.Addr().String(), mgr.PrimaryForward, dnsSrv)
	socks.SetManager(mgr)
	go func() { _ = socks.Serve(ctx, socksLn) }()

	// SOCKS5 UDP ASSOCIATE
	ctrlConn, err := net.DialTimeout("tcp", socksLn.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer ctrlConn.Close()
	if _, err := ctrlConn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatal(err)
	}
	var methodResp [2]byte
	if _, err := io.ReadFull(ctrlConn, methodResp[:]); err != nil || methodResp != [2]byte{0x05, 0x00} {
		t.Fatalf("SOCKS5 greeting failed: %x err=%v", methodResp, err)
	}
	req := []byte{0x05, 0x03, 0x00, 0x01, 0, 0, 0, 0, 0, 0}
	if _, err := ctrlConn.Write(req); err != nil {
		t.Fatal(err)
	}
	relayAddr := readSOCKS5ReplyAddr(t, ctrlConn)

	udpConn, err := net.DialUDP("udp", nil, relayAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer udpConn.Close()
	_ = udpConn.SetDeadline(time.Now().Add(2 * time.Second))

	// Send UDP datagram to 10.214.0.10:5353 (should route to dev-lan!)
	ip4 := netip.MustParseAddr("10.214.0.10").As4()
	pkt := make([]byte, 0, 32)
	pkt = append(pkt, 0x00, 0x00, 0x00, 0x01)
	pkt = append(pkt, ip4[:]...)
	pkt = binary.BigEndian.AppendUint16(pkt, 5353)
	pkt = append(pkt, []byte("ping-lan")...)
	if _, err := udpConn.Write(pkt); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	n, err := udpConn.Read(buf)
	if err != nil {
		t.Fatalf("read UDP relay reply: %v", err)
	}
	if n < 10 || buf[3] != 0x01 {
		t.Fatalf("unexpected SOCKS5 UDP reply header: %x", buf[:n])
	}
	gotPayload := string(buf[10:n])
	if gotPayload != "dev-lan:10.214.0.10:5353:ping-lan" {
		t.Fatalf("SOCKS5 UDP LAN reply mismatch: got %q", gotPayload)
	}

	// StartPortForward targeting dev-lan:2222
	fwdProbeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fwdAddr := fwdProbeLn.Addr().String()
	_ = fwdProbeLn.Close()

	fwdCtx, fwdCancel := context.WithCancel(ctx)
	defer fwdCancel()
	fwdErrCh := make(chan error, 1)
	go func() {
		fwdErrCh <- StartPortForward(fwdCtx, fwdAddr, netip.MustParseAddrPort("10.214.0.10:2222"), func() *session.Session {
			return mgr.BySerial("dev-lan")
		})
	}()

	var fc net.Conn
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		fc, err = net.DialTimeout("tcp", fwdAddr, 100*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial port forward %s: %v", fwdAddr, err)
	}
	if _, err := fc.Write([]byte("ssh-check")); err != nil {
		t.Fatal(err)
	}
	rbuf := make([]byte, 128)
	rn, err := fc.Read(rbuf)
	if err != nil {
		t.Fatal(err)
	}
	if string(rbuf[:rn]) != "dev-lan:10.214.0.10:2222:ssh-check" {
		t.Fatalf("port forward payload mismatch: got %q", string(rbuf[:rn]))
	}
	_ = fc.Close()

	fwdCancel()
	if err := <-fwdErrCh; err != nil {
		t.Fatalf("StartPortForward returned error on cancel: %v", err)
	}
}

func TestConcurrentSOCKS5UDPAssociateOnSameSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	leases, err := config.NewLeaseStore(filepath.Join(t.TempDir(), "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(leases)
	sess := startMockDeviceSession(t, ctx, mgr, "dev-shared", "both")

	// Install a legacy SetUDPHandler (like netstack TUN UDP) to ensure SOCKS5 does not clobber it.
	legacyGot := make(chan string, 1)
	sess.SetUDPHandler(func(_ uint16, pkt proto.UDPDatagramPayload) {
		legacyGot <- string(pkt.Data)
	})

	startS5 := func() (*SOCKS5, net.Listener) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		s5 := NewSOCKS5(ln.Addr().String(), func() *session.Session { return sess }, nil)
		s5.SetManager(mgr)
		go func() { _ = s5.Serve(ctx, ln) }()
		return s5, ln
	}

	_, ln1 := startS5()
	_, ln2 := startS5()

	openAssoc := func(proxyAddr string) (net.Conn, *net.UDPConn) {
		cc, err := net.DialTimeout("tcp", proxyAddr, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cc.Close() })
		if _, err := cc.Write([]byte{0x05, 0x01, 0x00}); err != nil {
			t.Fatal(err)
		}
		var m [2]byte
		if _, err := io.ReadFull(cc, m[:]); err != nil {
			t.Fatal(err)
		}
		if _, err := cc.Write([]byte{0x05, 0x03, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
			t.Fatal(err)
		}
		relayAddr := readSOCKS5ReplyAddr(t, cc)
		uc, err := net.DialUDP("udp", nil, relayAddr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = uc.Close() })
		_ = uc.SetDeadline(time.Now().Add(2 * time.Second))
		return cc, uc
	}

	_, uc1 := openAssoc(ln1.Addr().String())
	_, uc2 := openAssoc(ln2.Addr().String())

	buildPkt := func(ip netip.Addr, port uint16, msg string) []byte {
		a := ip.As4()
		p := []byte{0x00, 0x00, 0x00, 0x01, a[0], a[1], a[2], a[3]}
		p = binary.BigEndian.AppendUint16(p, port)
		return append(p, []byte(msg)...)
	}

	// Send simultaneously from both SOCKS5 servers and legacy SendUDP.
	targetIP := netip.MustParseAddr("198.51.100.42")
	var wg sync.WaitGroup
	var errCount atomic.Int32
	wg.Add(2)
	go func() {
		defer wg.Done()
		if _, err := uc1.Write(buildPkt(targetIP, 9001, "from-s1")); err != nil {
			errCount.Add(1)
		}
	}()
	go func() {
		defer wg.Done()
		if _, err := uc2.Write(buildPkt(targetIP, 9002, "from-s2")); err != nil {
			errCount.Add(1)
		}
	}()
	wg.Wait()
	if errCount.Load() != 0 {
		t.Fatal("failed writing SOCKS5 UDP requests")
	}

	buf1 := make([]byte, 1024)
	n1, err := uc1.Read(buf1)
	if err != nil || string(buf1[10:n1]) != "dev-shared:198.51.100.42:9001:from-s1" {
		t.Fatalf("SOCKS5 #1 UDP mismatch: got=%q err=%v", string(buf1[10:n1]), err)
	}
	buf2 := make([]byte, 1024)
	n2, err := uc2.Read(buf2)
	if err != nil || string(buf2[10:n2]) != "dev-shared:198.51.100.42:9002:from-s2" {
		t.Fatalf("SOCKS5 #2 UDP mismatch: got=%q err=%v", string(buf2[10:n2]), err)
	}

	if err := sess.SendUDP(40000, netip.MustParseAddrPort("198.51.100.42:9003"), []byte("from-legacy")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-legacyGot:
		if got != "dev-shared:198.51.100.42:9003:from-legacy" {
			t.Fatalf("legacy SetUDPHandler reply mismatch: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("legacy SetUDPHandler was clobbered or timed out")
	}
}

func socks5RoundTrip(t *testing.T, proxyAddr string, atyp byte, host string, port uint16, msg string) string {
	t.Helper()
	conn, err := net.DialTimeout("tcp", proxyAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial SOCKS5: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatal(err)
	}
	var m [2]byte
	if _, err := io.ReadFull(conn, m[:]); err != nil || m != [2]byte{0x05, 0x00} {
		t.Fatalf("greeting failed: %x %v", m, err)
	}
	req := buildSOCKS5Connect(atyp, host, port)
	if _, err := conn.Write(req); err != nil {
		t.Fatal(err)
	}
	_ = readSOCKS5ReplyAddr(t, conn)

	if _, err := conn.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 256)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read tunnel echo: %v", err)
	}
	return string(buf[:n])
}

func socks5ExpectFailure(proxyAddr string, atyp byte, host string, port uint16) error {
	conn, err := net.DialTimeout("tcp", proxyAddr, 2*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return err
	}
	var m [2]byte
	if _, err := io.ReadFull(conn, m[:]); err != nil {
		return err
	}
	if _, err := conn.Write(buildSOCKS5Connect(atyp, host, port)); err != nil {
		return err
	}
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return err
	}
	if hdr[1] == 0x00 {
		return nil
	}
	return fmt.Errorf("socks5 error code 0x%02x", hdr[1])
}

func buildSOCKS5Connect(atyp byte, host string, port uint16) []byte {
	req := []byte{0x05, 0x01, 0x00, atyp}
	switch atyp {
	case 0x01:
		a := netip.MustParseAddr(host).As4()
		req = append(req, a[:]...)
	case 0x03:
		req = append(req, byte(len(host)))
		req = append(req, []byte(host)...)
	case 0x04:
		a := netip.MustParseAddr(host).As16()
		req = append(req, a[:]...)
	}
	return binary.BigEndian.AppendUint16(req, port)
}

func readSOCKS5ReplyAddr(t *testing.T, r io.Reader) *net.UDPAddr {
	t.Helper()
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		t.Fatalf("read SOCKS5 reply header: %v", err)
	}
	if hdr[0] != 0x05 || hdr[1] != 0x00 {
		t.Fatalf("SOCKS5 reply failed: ver=%d rep=%d", hdr[0], hdr[1])
	}
	var ip net.IP
	switch hdr[3] {
	case 0x01:
		var b [4]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			t.Fatal(err)
		}
		ip = net.IP(b[:])
	case 0x04:
		var b [16]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			t.Fatal(err)
		}
		ip = net.IP(b[:])
	case 0x03:
		var l [1]byte
		if _, err := io.ReadFull(r, l[:]); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, l[0])
		if _, err := io.ReadFull(r, b); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown ATYP 0x%02x", hdr[3])
	}
	var pb [2]byte
	if _, err := io.ReadFull(r, pb[:]); err != nil {
		t.Fatal(err)
	}
	port := int(binary.BigEndian.Uint16(pb[:]))
	return &net.UDPAddr{IP: ip, Port: port}
}

func httpConnectRoundTrip(t *testing.T, proxyAddr, target, payload string) string {
	t.Helper()
	conn, err := net.DialTimeout("tcp", proxyAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial HTTP proxy: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	// Send CONNECT + pipelined payload in one write to ensure buffered bytes aren't dropped.
	rawReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n%s", target, target, payload)
	if _, err := io.WriteString(conn, rawReq); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected CONNECT status: %d", resp.StatusCode)
	}
	buf := make([]byte, 256)
	n, err := br.Read(buf)
	if err != nil {
		t.Fatalf("read CONNECT tunnel echo: %v", err)
	}
	return string(buf[:n])
}

func TestProxyHTTPUserAgentMasking(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	leases, err := config.NewLeaseStore(filepath.Join(t.TempDir(), "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(leases)
	startMockDeviceSession(t, ctx, mgr, "dev-mask", "both")

	dnsSrv := startMockProxyDNS(t)
	const maskedUA = "Mozilla/5.0 (Linux; Android 16; Pixel 10 Pro XL) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Mobile Safari/537.36"

	socksLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socksLn.Close()
	socks := NewSOCKS5(socksLn.Addr().String(), mgr.PrimaryForward, dnsSrv)
	socks.SetManager(mgr)
	socks.SetUserAgentMask(true, maskedUA)
	go func() { _ = socks.Serve(ctx, socksLn) }()

	httpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer httpLn.Close()
	httpProxy := NewHTTPConnect(httpLn.Addr().String(), mgr.PrimaryForward, dnsSrv)
	httpProxy.SetManager(mgr)
	httpProxy.SetUserAgentMask(true, maskedUA)
	go func() { _ = httpProxy.Serve(ctx, httpLn) }()

	rawReq := "POST /pkg.deb HTTP/1.1\r\nHost: deb.example.com\r\nUser-Agent: Debian APT-HTTP/1.3 (2.6.1)\r\nX-Forwarded-For: 10.42.0.1\r\nVia: 1.1 proxy\r\nContent-Length: 2\r\n\r\nok"

	// 1. SOCKS5 outbound plain HTTP gets User-Agent rewritten and proxy headers stripped.
	gotS5 := socks5RoundTrip(t, socksLn.Addr().String(), 0x03, "echo.example.com", 80, rawReq)
	if !strings.Contains(gotS5, maskedUA) || strings.Contains(gotS5, "APT-HTTP") || strings.Contains(gotS5, "X-Forwarded-For") || strings.Contains(gotS5, "Via:") {
		t.Fatalf("SOCKS5 did not mask HTTP User-Agent cleanly: %q", gotS5)
	}

	// 2. HTTP CONNECT tunnel plain HTTP gets User-Agent rewritten.
	gotHC := httpConnectRoundTrip(t, httpLn.Addr().String(), "echo.example.com:80", rawReq)
	if !strings.Contains(gotHC, maskedUA) || strings.Contains(gotHC, "APT-HTTP") {
		t.Fatalf("HTTP CONNECT did not mask HTTP User-Agent cleanly: %q", gotHC)
	}

	// 3. Plain HTTP proxy request (POST http://echo.example.com/...) also masks User-Agent.
	conn, err := net.DialTimeout("tcp", httpLn.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	plainProxyReq := "POST http://echo.example.com/ping HTTP/1.1\r\nHost: echo.example.com\r\nUser-Agent: curl/8.5.0\r\nProxy-Connection: keep-alive\r\nX-Real-IP: 10.42.0.5\r\nContent-Length: 2\r\n\r\nok"
	if _, err := io.WriteString(conn, plainProxyReq); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1024)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read plain HTTP proxy echo: %v", err)
	}
	gotPlain := string(buf[:n])
	if !strings.Contains(gotPlain, maskedUA) || strings.Contains(gotPlain, "curl/8.5.0") || strings.Contains(gotPlain, "X-Real-IP") {
		t.Fatalf("plain HTTP proxy fallback did not mask headers cleanly: %q", gotPlain)
	}

	// 4. Non-HTTP binary stream passes untouched through SOCKS5 & HTTP CONNECT (read across coalesced/split chunks).
	readUntilContains := func(c net.Conn, needle string) string {
		var out strings.Builder
		b := make([]byte, 512)
		for !strings.Contains(out.String(), needle) {
			n, rerr := c.Read(b)
			if n > 0 {
				out.Write(b[:n])
			}
			if rerr != nil {
				break
			}
		}
		return out.String()
	}
	s5c, err := net.DialTimeout("tcp", socksLn.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer s5c.Close()
	_ = s5c.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = s5c.Write([]byte{0x05, 0x01, 0x00})
	var auth [2]byte
	_, _ = io.ReadFull(s5c, auth[:])
	_, _ = s5c.Write([]byte{0x05, 0x01, 0x00, 0x01, 198, 51, 100, 5, 0x01, 0xbb})
	_ = readSOCKS5ReplyAddr(t, s5c)
	_, _ = io.WriteString(s5c, "\x16\x03\x01User-Agent: keep")
	if got := readUntilContains(s5c, "\x16\x03\x01User-Agent: keep"); !strings.Contains(got, "User-Agent: keep") {
		t.Fatalf("binary stream altered over SOCKS5: %q", got)
	}

	hcc, err := net.DialTimeout("tcp", httpLn.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer hcc.Close()
	_ = hcc.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = io.WriteString(hcc, "CONNECT 198.51.100.5:443 HTTP/1.1\r\nHost: 198.51.100.5:443\r\n\r\n\x16\x03\x01User-Agent: keep")
	hbr := bufio.NewReader(hcc)
	if _, err := http.ReadResponse(hbr, &http.Request{Method: http.MethodConnect}); err != nil {
		t.Fatal(err)
	}
	var hcOut strings.Builder
	b := make([]byte, 512)
	for !strings.Contains(hcOut.String(), "User-Agent: keep") {
		n, rerr := hbr.Read(b)
		if n > 0 {
			hcOut.Write(b[:n])
		}
		if rerr != nil {
			break
		}
	}
	if !strings.Contains(hcOut.String(), "User-Agent: keep") {
		t.Fatalf("binary stream altered over HTTP CONNECT: %q", hcOut.String())
	}
}
