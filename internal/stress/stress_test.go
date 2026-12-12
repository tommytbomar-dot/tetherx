//go:build linux

package stress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/desktopproxy"
	"github.com/tetherx/tetherx/internal/dns"
	"github.com/tetherx/tetherx/internal/netmgr"
	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/proxy"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/transport"
)

const defaultPipeWindow = 64 * 1024

// pipeHalf is a bounded circular byte buffer with blocking Read/Write backpressure.
type pipeHalf struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    []byte
	head   int
	tail   int
	count  int
	closed bool
}

func newPipeHalf(capacity int) *pipeHalf {
	h := &pipeHalf{buf: make([]byte, capacity)}
	h.cond = sync.NewCond(&h.mu)
	return h
}

func (h *pipeHalf) write(p []byte, localClosed *atomic.Bool) (int, error) {
	total := 0
	for len(p) > 0 {
		h.mu.Lock()
		for !h.closed && !localClosed.Load() && h.count == len(h.buf) {
			h.cond.Wait()
		}
		if h.closed || localClosed.Load() {
			h.mu.Unlock()
			return total, io.ErrClosedPipe
		}
		free := len(h.buf) - h.count
		n := len(p)
		if n > free {
			n = free
		}
		first := len(h.buf) - h.tail
		if first > n {
			first = n
		}
		copy(h.buf[h.tail:h.tail+first], p[:first])
		if n > first {
			copy(h.buf[0:n-first], p[first:n])
		}
		h.tail = (h.tail + n) % len(h.buf)
		h.count += n
		total += n
		p = p[n:]
		h.cond.Broadcast()
		h.mu.Unlock()
	}
	return total, nil
}

func (h *pipeHalf) read(p []byte, localClosed *atomic.Bool) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	h.mu.Lock()
	for !h.closed && !localClosed.Load() && h.count == 0 {
		h.cond.Wait()
	}
	if localClosed.Load() {
		h.mu.Unlock()
		return 0, net.ErrClosed
	}
	if h.count == 0 && h.closed {
		h.mu.Unlock()
		return 0, io.EOF
	}
	n := len(p)
	if n > h.count {
		n = h.count
	}
	first := len(h.buf) - h.head
	if first > n {
		first = n
	}
	copy(p[:first], h.buf[h.head:h.head+first])
	if n > first {
		copy(p[first:n], h.buf[0:n-first])
	}
	h.head = (h.head + n) % len(h.buf)
	h.count -= n
	h.cond.Broadcast()
	h.mu.Unlock()
	return n, nil
}

func (h *pipeHalf) close() {
	h.mu.Lock()
	h.closed = true
	h.cond.Broadcast()
	h.mu.Unlock()
}

type duplexLink struct {
	serial      string
	kind        transport.Kind
	tx          *pipeHalf
	rx          *pipeHalf
	localClosed *atomic.Bool
	peerClosed  *atomic.Bool
}

func newBufferedDuplexLinkPair(serialA, serialB string, bufSize int) (transport.Link, transport.Link) {
	if bufSize <= 0 {
		bufSize = defaultPipeWindow
	}
	aToB := newPipeHalf(bufSize)
	bToA := newPipeHalf(bufSize)
	var closedA, closedB atomic.Bool
	linkA := &duplexLink{
		serial:      serialA,
		kind:        transport.KindMock,
		tx:          aToB,
		rx:          bToA,
		localClosed: &closedA,
		peerClosed:  &closedB,
	}
	linkB := &duplexLink{
		serial:      serialB,
		kind:        transport.KindMock,
		tx:          bToA,
		rx:          aToB,
		localClosed: &closedB,
		peerClosed:  &closedA,
	}
	return linkA, linkB
}

func (l *duplexLink) Kind() transport.Kind { return l.kind }
func (l *duplexLink) Serial() string       { return l.serial }

func (l *duplexLink) Read(p []byte) (int, error) {
	return l.rx.read(p, l.localClosed)
}

func (l *duplexLink) Write(p []byte) (int, error) {
	return l.tx.write(p, l.localClosed)
}

func (l *duplexLink) Close() error {
	l.localClosed.Store(true)
	l.tx.close()
	l.rx.close()
	return nil
}

func startSessionPair(t *testing.T, ctx context.Context, serial, mode string, bufSize int) (*session.Session, *session.Session, transport.Link, transport.Link, <-chan error, <-chan error) {
	t.Helper()
	linkPC, linkPhone := newBufferedDuplexLinkPair(serial, serial, bufSize)

	pcSess := session.New(linkPC, session.Options{
		DeviceID:          serial,
		DeviceName:        "StressPC-" + serial,
		Mode:              mode,
		KeepaliveInterval: 200 * time.Millisecond,
		DeadTimeout:       4 * time.Second,
		HandshakeTimeout:  3 * time.Second,
	})
	phoneSess := session.New(linkPhone, session.Options{
		DeviceID:          serial,
		DeviceName:        "StressPhone-" + serial,
		Mode:              mode,
		KeepaliveInterval: 200 * time.Millisecond,
		DeadTimeout:       4 * time.Second,
		HandshakeTimeout:  3 * time.Second,
	})

	pcErrCh := make(chan error, 1)
	phoneErrCh := make(chan error, 1)
	go func() { pcErrCh <- pcSess.Start(ctx) }()
	go func() { phoneErrCh <- phoneSess.Start(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if pcSess.Stats().Connected && phoneSess.Stats().Connected {
			return pcSess, phoneSess, linkPC, linkPhone, pcErrCh, phoneErrCh
		}
		select {
		case err := <-pcErrCh:
			t.Fatalf("pc session exited during handshake: %v", err)
		case err := <-phoneErrCh:
			t.Fatalf("phone session exited during handshake: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	t.Fatalf("session pair %s did not finish handshake in time", serial)
	return nil, nil, nil, nil, nil, nil
}

// stressUDPConn mirrors cmd/tetherx sessionUDPConn for DNS/UDP dialers over session.Session.
type stressUDPConn struct {
	sess      *session.Session
	dst       netip.AddrPort
	flowID    uint16
	release   func()
	rxCh      chan []byte
	closedCh  chan struct{}
	closeOnce sync.Once

	dlMu          sync.Mutex
	readTimer     *time.Timer
	readCancelCh  chan struct{}
	writeTimer    *time.Timer
	writeCancelCh chan struct{}
}

func dialSessionUDP(sess *session.Session, dst netip.AddrPort) (net.Conn, error) {
	c := &stressUDPConn{
		sess:          sess,
		dst:           netip.AddrPortFrom(dst.Addr().Unmap(), dst.Port()),
		rxCh:          make(chan []byte, 32),
		closedCh:      make(chan struct{}),
		readCancelCh:  make(chan struct{}),
		writeCancelCh: make(chan struct{}),
	}
	flowID, release, err := sess.AllocUDPFlowHandler(func(_ uint16, pkt proto.UDPDatagramPayload) {
		cp := append([]byte(nil), pkt.Data...)
		select {
		case c.rxCh <- cp:
		case <-c.closedCh:
		default:
		}
	})
	if err != nil {
		return nil, err
	}
	c.flowID = flowID
	c.release = release
	return c, nil
}

func (c *stressUDPConn) Read(p []byte) (int, error) {
	rd := c.readDeadline()
	select {
	case <-c.closedCh:
		return 0, net.ErrClosed
	case <-rd:
		return 0, context.DeadlineExceeded
	default:
	}
	select {
	case <-c.closedCh:
		return 0, net.ErrClosed
	case <-rd:
		return 0, context.DeadlineExceeded
	case pkt := <-c.rxCh:
		return copy(p, pkt), nil
	}
}

func (c *stressUDPConn) Write(p []byte) (int, error) {
	wd := c.writeDeadline()
	select {
	case <-c.closedCh:
		return 0, net.ErrClosed
	case <-wd:
		return 0, context.DeadlineExceeded
	default:
	}
	cp := append([]byte(nil), p...)
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := c.sess.SendUDPFlow(c.flowID, c.flowID, c.dst, cp)
		if err == nil {
			return len(p), nil
		}
		if !strings.Contains(err.Error(), "data queue full") || time.Now().After(deadline) {
			return 0, err
		}
		select {
		case <-c.closedCh:
			return 0, net.ErrClosed
		case <-wd:
			return 0, context.DeadlineExceeded
		case <-time.After(time.Millisecond):
		}
	}
}

func (c *stressUDPConn) Close() error {
	c.closeOnce.Do(func() {
		close(c.closedCh)
		if c.release != nil {
			c.release()
		}
		c.dlMu.Lock()
		if c.readTimer != nil {
			c.readTimer.Stop()
			c.readTimer = nil
		}
		if c.writeTimer != nil {
			c.writeTimer.Stop()
			c.writeTimer = nil
		}
		c.dlMu.Unlock()
	})
	return nil
}

func (c *stressUDPConn) LocalAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(10, 214, 0, 1), Port: int(c.flowID)}
}
func (c *stressUDPConn) RemoteAddr() net.Addr { return net.UDPAddrFromAddrPort(c.dst) }
func (c *stressUDPConn) SetDeadline(t time.Time) error {
	_ = c.SetReadDeadline(t)
	return c.SetWriteDeadline(t)
}
func (c *stressUDPConn) SetReadDeadline(t time.Time) error {
	c.dlMu.Lock()
	setStressTimerDeadline(&c.readCancelCh, &c.readTimer, t)
	c.dlMu.Unlock()
	return nil
}
func (c *stressUDPConn) SetWriteDeadline(t time.Time) error {
	c.dlMu.Lock()
	setStressTimerDeadline(&c.writeCancelCh, &c.writeTimer, t)
	c.dlMu.Unlock()
	return nil
}
func (c *stressUDPConn) readDeadline() <-chan struct{} {
	c.dlMu.Lock()
	ch := c.readCancelCh
	c.dlMu.Unlock()
	return ch
}
func (c *stressUDPConn) writeDeadline() <-chan struct{} {
	c.dlMu.Lock()
	ch := c.writeCancelCh
	c.dlMu.Unlock()
	return ch
}

func setStressTimerDeadline(cancelCh *chan struct{}, timer **time.Timer, t time.Time) {
	if *timer != nil && !(*timer).Stop() {
		*cancelCh = make(chan struct{})
	}
	select {
	case <-*cancelCh:
		*cancelCh = make(chan struct{})
	default:
	}
	if t.IsZero() {
		*timer = nil
		return
	}
	d := time.Until(t)
	if d <= 0 {
		close(*cancelCh)
		return
	}
	ch := *cancelCh
	*timer = time.AfterFunc(d, func() { close(ch) })
}

func generateTestTLSCert(t *testing.T, ip netip.Addr) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: ip.String()},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{ip.AsSlice()},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	tlsCert := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
	}
	return tlsCert, pool
}

func buildMockDNSReply(req *mdns.Msg) ([]byte, error) {
	resp := new(mdns.Msg)
	resp.SetReply(req)
	if len(req.Question) > 0 {
		q := req.Question[0]
		switch q.Qtype {
		case mdns.TypeA:
			h := sha256.Sum256([]byte(strings.ToLower(q.Name)))
			ip := fmt.Sprintf("203.0.113.%d", (int(h[0])%200)+10)
			rr, err := mdns.NewRR(fmt.Sprintf("%s 60 IN A %s", q.Name, ip))
			if err == nil {
				resp.Answer = append(resp.Answer, rr)
			}
		case mdns.TypeAAAA:
			rr, err := mdns.NewRR(fmt.Sprintf("%s 60 IN AAAA 2001:db8::53", q.Name))
			if err == nil {
				resp.Answer = append(resp.Answer, rr)
			}
		}
	}
	return resp.Pack()
}

func sendPhoneUDPWithRetry(sess *session.Session, flowID, srcPort uint16, dst netip.AddrPort, data []byte) error {
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := sess.SendUDPFlow(flowID, srcPort, dst, data)
		if err == nil {
			return nil
		}
		if !strings.Contains(err.Error(), "data queue full") || time.Now().After(deadline) {
			return err
		}
		time.Sleep(time.Millisecond)
	}
}

func handlePhoneDNSStream(conn net.Conn, tlsCfg *tls.Config, hits *atomic.Int64) error {
	defer conn.Close()
	if tlsCfg != nil {
		tlsConn := tls.Server(conn, tlsCfg)
		if err := tlsConn.Handshake(); err != nil {
			return err
		}
		conn = tlsConn
	}
	var lenBuf [2]byte
	if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint16(lenBuf[:])
	payload := make([]byte, n)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return err
	}
	req := new(mdns.Msg)
	if err := req.Unpack(payload); err != nil {
		return err
	}
	if hits != nil {
		hits.Add(1)
	}
	wire, err := buildMockDNSReply(req)
	if err != nil {
		return err
	}
	frame := make([]byte, 2+len(wire))
	binary.BigEndian.PutUint16(frame[:2], uint16(len(wire)))
	copy(frame[2:], wire)
	_, err = conn.Write(frame)
	return err
}

func TestStressOfflineHostDNSIsolation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	upstreamIP := netip.MustParseAddr("198.51.100.53")
	tlsCert, certPool := generateTestTLSCert(t, upstreamIP)
	srvTLSConfig := &tls.Config{
		Certificates: []tls.Certificate{tlsCert},
		MinVersion:   tls.VersionTLS13,
	}

	pcSess, phoneSess, _, _, pcErrCh, phoneErrCh := startSessionPair(t, ctx, "STRESS-DNS-01", "both", defaultPipeWindow)
	defer func() {
		_ = pcSess.Close()
		_ = phoneSess.Close()
		<-pcErrCh
		<-phoneErrCh
	}()

	var udpDNSHits atomic.Int64
	var streamDNSHits atomic.Int64

	phoneSess.SetUDPHandler(func(flowID uint16, pkt proto.UDPDatagramPayload) {
		req := new(mdns.Msg)
		if err := req.Unpack(pkt.Data); err != nil {
			return
		}
		udpDNSHits.Add(1)
		wire, err := buildMockDNSReply(req)
		if err != nil {
			return
		}
		_ = sendPhoneUDPWithRetry(phoneSess, flowID, pkt.DstPort, netip.AddrPortFrom(pkt.DstIP, pkt.SrcPort), wire)
	})

	phoneSess.SetTCPOpenHandler(func(conn net.Conn, dst netip.AddrPort) error {
		if dst.Port() == 853 {
			return handlePhoneDNSStream(conn, srvTLSConfig, &streamDNSHits)
		}
		return handlePhoneDNSStream(conn, nil, &streamDNSHits)
	})

	mgr := session.NewManager(nil)
	if err := mgr.Register(pcSess); err != nil {
		t.Fatalf("Register: %v", err)
	}

	var hostAttempts atomic.Int64
	dialer := func(dialCtx context.Context, network, addr string) (net.Conn, error) {
		primary := mgr.PrimaryForward()
		if primary == nil {
			hostAttempts.Add(1)
			return nil, syscall.ENETUNREACH
		}
		host, portStr, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		p, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || p == 0 {
			return nil, fmt.Errorf("invalid port %q", portStr)
		}
		ip, err := netip.ParseAddr(host)
		if err != nil {
			hostAttempts.Add(1)
			return nil, syscall.ENETUNREACH
		}
		dstAP := netip.AddrPortFrom(ip.Unmap(), uint16(p))
		switch strings.ToLower(network) {
		case "tcp", "tcp4", "tcp6":
			return primary.OpenTCP(dialCtx, dstAP)
		case "udp", "udp4", "udp6":
			return dialSessionUDP(primary, dstAP)
		default:
			return nil, fmt.Errorf("unsupported network %q", network)
		}
	}

	dnsSrv, err := dns.NewServer(config.DNSConfig{
		Mode: "auto",
		Upstreams: []string{
			"udp://198.51.100.53:53",
			"tls://198.51.100.53:853",
			"tcp://198.51.100.53:53",
		},
	}, dialer)
	if err != nil {
		t.Fatalf("dns.NewServer: %v", err)
	}
	dnsSrv.SetRootCAs(certPool)

	// Pre-warm 10 shared domains so the 120-query burst mixes true cache hits,
	// concurrent duplicate misses, and unique cache misses.
	for i := 0; i < 10; i++ {
		q := new(mdns.Msg)
		q.SetQuestion(fmt.Sprintf("warm-%02d.offline.test.", i), mdns.TypeA)
		q.RecursionDesired = true
		resp, _, err := dnsSrv.Exchange(ctx, q)
		if err != nil || resp == nil || resp.Rcode != mdns.RcodeSuccess || len(resp.Answer) == 0 {
			t.Fatalf("warmup query %d failed: resp=%v err=%v", i, resp, err)
		}
	}

	const totalQueries = 120
	startCh := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, totalQueries)
	stats := make([]dns.QueryStat, totalQueries)

	for i := 0; i < totalQueries; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startCh

			var domain string
			switch {
			case idx < 40:
				domain = fmt.Sprintf("warm-%02d.offline.test.", idx%10)
			case idx < 60:
				domain = fmt.Sprintf("shared-%02d.offline.test.", idx%5)
			default:
				domain = fmt.Sprintf("miss-%03d.offline.test.", idx)
			}

			req := new(mdns.Msg)
			req.SetQuestion(domain, mdns.TypeA)
			req.RecursionDesired = true

			resp, st, qerr := dnsSrv.Exchange(ctx, req)
			stats[idx] = st
			if qerr != nil {
				errs[idx] = fmt.Errorf("query %d (%s): %w", idx, domain, qerr)
				return
			}
			if resp == nil || resp.Rcode != mdns.RcodeSuccess || len(resp.Answer) == 0 {
				errs[idx] = fmt.Errorf("query %d (%s): unexpected response %v", idx, domain, resp)
				return
			}
			a, ok := resp.Answer[0].(*mdns.A)
			if !ok {
				errs[idx] = fmt.Errorf("query %d (%s): expected A record, got %T", idx, domain, resp.Answer[0])
				return
			}
			h := sha256.Sum256([]byte(domain))
			wantIP := fmt.Sprintf("203.0.113.%d", (int(h[0])%200)+10)
			if a.A.String() != wantIP {
				errs[idx] = fmt.Errorf("query %d (%s): got IP %s, want %s", idx, domain, a.A.String(), wantIP)
				return
			}
		}(i)
	}

	close(startCh)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("DNS query failure at index %d: %v", i, err)
		}
	}

	if got := hostAttempts.Load(); got != 0 {
		t.Fatalf("expected 0 host DNS fallback attempts, got %d", got)
	}
	// Encrypted DoT outranks UDP; UDP only sees fallbacks after DoT failures, which
	// request coalescing (identical in-flight queries share one lookup) now avoids.
	if streamDNSHits.Load() == 0 {
		t.Fatalf("expected TCP/DoT phone DNS responder exercised: udp=%d stream=%d", udpDNSHits.Load(), streamDNSHits.Load())
	}

	var cacheHits int
	for _, st := range stats {
		if st.Cached {
			cacheHits++
		}
	}
	if cacheHits < 40 {
		t.Fatalf("expected at least 40 cached responses out of %d queries, got %d", totalQueries, cacheHits)
	}

	// Confirm that removing the phone session triggers ENETUNREACH rather than leaking to host DNS.
	mgr.Unregister(pcSess.Serial())
	offlineReq := new(mdns.Msg)
	offlineReq.SetQuestion("never-cached-offline.test.", mdns.TypeA)
	offlineReq.RecursionDesired = true
	if _, _, err := dnsSrv.Exchange(ctx, offlineReq); !errors.Is(err, syscall.ENETUNREACH) {
		t.Fatalf("expected ENETUNREACH when offline with no primary session, got %v", err)
	}
	if hostAttempts.Load() == 0 {
		t.Fatal("expected dialer offline trap to record attempt when PrimaryForward()==nil")
	}
}

func fillDeterministicPattern(seed uint64, size int) ([]byte, [32]byte) {
	buf := make([]byte, size)
	x := seed ^ 0x9e3779b97f4a7c15
	for i := 0; i < len(buf); i += 8 {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		var block [8]byte
		binary.LittleEndian.PutUint64(block[:], x)
		copy(buf[i:], block[:])
	}
	return buf, sha256.Sum256(buf)
}

func TestStressHighConcurrencyTCPUDPAndProxies(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Let any background runtime goroutines settle before starting sessions & proxies.
	runtime.Gosched()

	pcSess, phoneSess, linkPC, linkPhone, pcErrCh, phoneErrCh := startSessionPair(t, ctx, "STRESS-MUX-01", "both", defaultPipeWindow)

	var windowUpdates atomic.Int64
	// Handle phone-side TCP & UDP services.
	phoneSess.SetTCPOpenHandler(func(conn net.Conn, dst netip.AddrPort) error {
		defer conn.Close()
		switch dst.Port() {
		case 53:
			return handlePhoneDNSStream(conn, nil, nil)
		case 9002:
			// Concurrent full-duplex asymmetric SHA-256 stream:
			// Client sends [uint32 srvSendSize][uint64 srvSeed][clientPayload...], then CloseWrite().
			var hdr [12]byte
			if _, err := io.ReadFull(conn, hdr[:]); err != nil {
				return err
			}
			srvSize := int(binary.BigEndian.Uint32(hdr[0:4]))
			srvSeed := binary.BigEndian.Uint64(hdr[4:12])
			srvPayload, _ := fillDeterministicPattern(srvSeed, srvSize)

			writeErrCh := make(chan error, 1)
			go func() {
				_, werr := conn.Write(srvPayload)
				if cw, ok := conn.(interface{ CloseWrite() error }); ok {
					_ = cw.CloseWrite()
				}
				writeErrCh <- werr
			}()

			// Drain remaining client payload and verify nothing is truncated.
			_, rerr := io.Copy(io.Discard, conn)
			werr := <-writeErrCh
			if rerr != nil {
				return rerr
			}
			return werr

		case 9003:
			// Sequential half-close (CloseWrite) SHA-256 echo-and-reply test:
			// Client sends [uint32 srvSendSize][uint64 srvSeed][clientPayload...], calls CloseWrite().
			// Server reads to EOF, verifies client hash, then writes srvPayload and closes.
			var hdr [44]byte // 4B size + 8B seed + 32B expected client SHA-256
			if _, err := io.ReadFull(conn, hdr[:]); err != nil {
				return err
			}
			srvSize := int(binary.BigEndian.Uint32(hdr[0:4]))
			srvSeed := binary.BigEndian.Uint64(hdr[4:12])
			var wantHash [32]byte
			copy(wantHash[:], hdr[12:44])

			h := sha256.New()
			if _, err := io.Copy(h, conn); err != nil {
				return err
			}
			if !bytes.Equal(h.Sum(nil), wantHash[:]) {
				return fmt.Errorf("port 9003 client payload SHA-256 mismatch")
			}

			srvPayload, _ := fillDeterministicPattern(srvSeed, srvSize)
			if _, err := conn.Write(srvPayload); err != nil {
				return err
			}
			if cw, ok := conn.(interface{ CloseWrite() error }); ok {
				return cw.CloseWrite()
			}
			return nil

		case 9004:
			// Abrupt server reset: write 64 KiB and immediately Close() without reading EOF.
			chunk := bytes.Repeat([]byte("R"), 64*1024)
			_, _ = conn.Write(chunk)
			return conn.Close()

		case 9005:
			// Abrupt client reset: try writing 512 KiB (> InitialWindow) until peer resets.
			chunk := bytes.Repeat([]byte("S"), 32*1024)
			for i := 0; i < 16; i++ {
				if _, err := conn.Write(chunk); err != nil {
					return nil
				}
			}
			return nil

		default:
			return fmt.Errorf("unexpected phone TCP port %d", dst.Port())
		}
	})

	phoneSess.SetUDPHandler(func(flowID uint16, pkt proto.UDPDatagramPayload) {
		if pkt.DstPort == 53 {
			req := new(mdns.Msg)
			if err := req.Unpack(pkt.Data); err != nil {
				return
			}
			wire, err := buildMockDNSReply(req)
			if err != nil {
				return
			}
			_ = sendPhoneUDPWithRetry(phoneSess, flowID, pkt.DstPort, netip.AddrPortFrom(pkt.DstIP, pkt.SrcPort), wire)
			return
		}
		reply := append([]byte("ECHO:"), pkt.Data...)
		_ = sendPhoneUDPWithRetry(phoneSess, flowID, pkt.DstPort, netip.AddrPortFrom(pkt.DstIP, pkt.SrcPort), reply)
	})

	mgr := session.NewManager(nil)
	if err := mgr.Register(pcSess); err != nil {
		t.Fatalf("Register: %v", err)
	}

	dnsDialer := func(dialCtx context.Context, network, addr string) (net.Conn, error) {
		primary := mgr.PrimaryForward()
		if primary == nil {
			return nil, syscall.ENETUNREACH
		}
		host, portStr, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		p, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || p == 0 {
			return nil, fmt.Errorf("invalid port %q", portStr)
		}
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return nil, err
		}
		dstAP := netip.AddrPortFrom(ip.Unmap(), uint16(p))
		switch strings.ToLower(network) {
		case "tcp", "tcp4", "tcp6":
			return primary.OpenTCP(dialCtx, dstAP)
		case "udp", "udp4", "udp6":
			return dialSessionUDP(primary, dstAP)
		default:
			return nil, fmt.Errorf("unsupported network %q", network)
		}
	}

	dnsSrv, err := dns.NewServer(config.DNSConfig{
		Mode: "auto",
		Upstreams: []string{
			"udp://198.51.100.53:53",
			"tcp://198.51.100.53:53",
		},
	}, dnsDialer)
	if err != nil {
		t.Fatalf("dns.NewServer: %v", err)
	}

	proxyCtx, proxyCancel := context.WithCancel(ctx)
	socksLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen socks5: %v", err)
	}
	httpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = socksLn.Close()
		t.Fatalf("listen http: %v", err)
	}

	socks := proxy.NewSOCKS5(socksLn.Addr().String(), mgr.PrimaryForward, dnsSrv)
	socks.SetManager(mgr)
	httpProxy := proxy.NewHTTPConnect(httpLn.Addr().String(), mgr.PrimaryForward, dnsSrv)
	httpProxy.SetManager(mgr)

	var proxyWG sync.WaitGroup
	proxyWG.Add(2)
	go func() {
		defer proxyWG.Done()
		_ = socks.Serve(proxyCtx, socksLn)
	}()
	go func() {
		defer proxyWG.Done()
		_ = httpProxy.Serve(proxyCtx, httpLn)
	}()

	// Warm up one stream through each proxy + one DNS query before capturing baseline goroutines.
	warmCtx, warmCancel := context.WithTimeout(ctx, 5*time.Second)
	warmDNS := new(mdns.Msg)
	warmDNS.SetQuestion("warmup.stress.test.", mdns.TypeA)
	warmDNS.RecursionDesired = true
	if _, _, err := dnsSrv.Exchange(warmCtx, warmDNS); err != nil {
		warmCancel()
		t.Fatalf("warm DNS exchange: %v", err)
	}
	if err := runDuplexStreamCheck(warmCtx, socksLn.Addr().String(), true, 1, 64*1024, 64*1024); err != nil {
		warmCancel()
		t.Fatalf("warm SOCKS5 stream: %v", err)
	}
	if err := runDuplexStreamCheck(warmCtx, httpLn.Addr().String(), false, 2, 64*1024, 64*1024); err != nil {
		warmCancel()
		t.Fatalf("warm HTTP CONNECT stream: %v", err)
	}
	warmCancel()

	baselineGoroutines := runtime.NumGoroutine()

	const (
		totalTCPStreams = 64
		totalUDPFlows   = 32
		totalDNSQueries = 32
	)

	startCh := make(chan struct{})
	var stressWG sync.WaitGroup
	tcpErrs := make([]error, totalTCPStreams)
	udpErrs := make([]error, totalUDPFlows)
	dnsErrs := make([]error, totalDNSQueries)

	// 64 concurrent TCP streams: 32 via SOCKS5, 32 via HTTP CONNECT.
	for i := 0; i < totalTCPStreams; i++ {
		stressWG.Add(1)
		go func(idx int) {
			defer stressWG.Done()
			<-startCh

			useSOCKS := idx < 32
			proxyAddr := httpLn.Addr().String()
			if useSOCKS {
				proxyAddr = socksLn.Addr().String()
			}
			localIdx := idx % 32

			switch {
			case localIdx < 20:
				// Bidirectional multi-100KB / multi-MB transfer (> InitialWindow 256 KiB).
				clientSize := 320*1024 + (localIdx%5)*192*1024 // 320 KiB .. 1088 KiB
				serverSize := 320*1024 + ((localIdx+2)%5)*192*1024
				tcpErrs[idx] = runDuplexStreamCheck(ctx, proxyAddr, useSOCKS, uint64(idx+100), clientSize, serverSize)
				windowUpdates.Add(1)
			case localIdx < 26:
				// Explicit CloseWrite() half-close SHA-256 verification.
				tcpErrs[idx] = runHalfCloseStreamCheck(ctx, proxyAddr, useSOCKS, uint64(idx+200), 384*1024, 384*1024)
				windowUpdates.Add(1)
			case localIdx < 29:
				// Intentional abrupt server reset mid-stream.
				tcpErrs[idx] = runAbruptServerResetCheck(ctx, proxyAddr, useSOCKS)
			default:
				// Intentional abrupt client reset mid-stream.
				tcpErrs[idx] = runAbruptClientResetCheck(ctx, proxyAddr, useSOCKS)
			}
		}(i)
	}

	// 32 concurrent UDP flows: 16 direct session UDP flows + 16 SOCKS5 UDP ASSOCIATE flows.
	for i := 0; i < totalUDPFlows; i++ {
		stressWG.Add(1)
		go func(idx int) {
			defer stressWG.Done()
			<-startCh

			if idx < 16 {
				udpErrs[idx] = runDirectSessionUDPStress(ctx, pcSess, idx, 8)
			} else {
				udpErrs[idx] = runSOCKS5UDPStress(ctx, socksLn.Addr().String(), idx, 5)
			}
		}(i)
	}

	// 32 concurrent DNS queries interleaved during heavy TCP credit backpressure.
	for i := 0; i < totalDNSQueries; i++ {
		stressWG.Add(1)
		go func(idx int) {
			defer stressWG.Done()
			<-startCh

			domain := fmt.Sprintf("interleaved-%03d.stress.test.", idx)
			req := new(mdns.Msg)
			req.SetQuestion(domain, mdns.TypeA)
			req.RecursionDesired = true
			resp, _, err := dnsSrv.Exchange(ctx, req)
			if err != nil {
				dnsErrs[idx] = fmt.Errorf("dns %d: %w", idx, err)
				return
			}
			if resp == nil || resp.Rcode != mdns.RcodeSuccess || len(resp.Answer) == 0 {
				dnsErrs[idx] = fmt.Errorf("dns %d: bad response %v", idx, resp)
			}
		}(i)
	}

	close(startCh)
	stressWG.Wait()

	for i, err := range tcpErrs {
		if err != nil {
			t.Fatalf("TCP stream %d failed: %v", i, err)
		}
	}
	for i, err := range udpErrs {
		if err != nil {
			t.Fatalf("UDP flow %d failed: %v", i, err)
		}
	}
	for i, err := range dnsErrs {
		if err != nil {
			t.Fatalf("interleaved DNS query %d failed: %v", i, err)
		}
	}
	if windowUpdates.Load() != 52 {
		t.Fatalf("expected 52 multi-window streams completed, got %d", windowUpdates.Load())
	}

	// Verify byte/frame traffic flowed through sessions without credit stalls.
	pcStats := pcSess.Stats()
	if pcStats.TxBytes < 20*1024*1024 || pcStats.RxBytes < 20*1024*1024 {
		t.Fatalf("expected >= 20 MiB transferred in both directions, got tx=%d rx=%d", pcStats.TxBytes, pcStats.RxBytes)
	}

	// Cleanly shut down proxies, listeners, and sessions, then verify goroutine count settles.
	proxyCancel()
	_ = socksLn.Close()
	_ = httpLn.Close()
	proxyWG.Wait()

	_ = pcSess.Close()
	_ = phoneSess.Close()
	_ = linkPC.Close()
	_ = linkPhone.Close()
	<-pcErrCh
	<-phoneErrCh

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baselineGoroutines+5 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("goroutine leak detected: baseline=%d final=%d", baselineGoroutines, runtime.NumGoroutine())
}

func dialViaProxy(ctx context.Context, proxyAddr string, useSOCKS bool, dstIP netip.Addr, dstPort uint16) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	if useSOCKS {
		if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
			_ = conn.Close()
			return nil, err
		}
		var method [2]byte
		if _, err := io.ReadFull(conn, method[:]); err != nil || method != [2]byte{0x05, 0x00} {
			_ = conn.Close()
			return nil, fmt.Errorf("socks5 greeting failed: %x err=%v", method, err)
		}
		ip4 := dstIP.As4()
		req := []byte{0x05, 0x01, 0x00, 0x01, ip4[0], ip4[1], ip4[2], ip4[3]}
		req = binary.BigEndian.AppendUint16(req, dstPort)
		if _, err := conn.Write(req); err != nil {
			_ = conn.Close()
			return nil, err
		}
		var rep [10]byte
		if _, err := io.ReadFull(conn, rep[:]); err != nil {
			_ = conn.Close()
			return nil, err
		}
		if rep[0] != 0x05 || rep[1] != 0x00 {
			_ = conn.Close()
			return nil, fmt.Errorf("socks5 connect failed: rep=0x%02x", rep[1])
		}
		return conn, nil
	}

	target := net.JoinHostPort(dstIP.String(), strconv.Itoa(int(dstPort)))
	rawReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	if _, err := io.WriteString(conn, rawReq); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("http connect status %d", resp.StatusCode)
	}
	return &bufferedClientConn{Conn: conn, br: br}, nil
}

type bufferedClientConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *bufferedClientConn) Read(p []byte) (int, error) {
	if c.br.Buffered() > 0 {
		return c.br.Read(p)
	}
	return c.Conn.Read(p)
}

func (c *bufferedClientConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func runDuplexStreamCheck(ctx context.Context, proxyAddr string, useSOCKS bool, seed uint64, clientSize, serverSize int) error {
	conn, err := dialViaProxy(ctx, proxyAddr, useSOCKS, netip.MustParseAddr("198.51.100.10"), 9002)
	if err != nil {
		return err
	}
	defer conn.Close()

	clientPayload, _ := fillDeterministicPattern(seed, clientSize)
	_, wantServerHash := fillDeterministicPattern(seed^0x55aa55aa, serverSize)

	var hdr [12]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(serverSize))
	binary.BigEndian.PutUint64(hdr[4:12], seed^0x55aa55aa)

	writeErrCh := make(chan error, 1)
	go func() {
		if _, err := conn.Write(hdr[:]); err != nil {
			writeErrCh <- err
			return
		}
		if _, err := conn.Write(clientPayload); err != nil {
			writeErrCh <- err
			return
		}
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		writeErrCh <- nil
	}()

	h := sha256.New()
	n, rerr := io.Copy(h, conn)
	werr := <-writeErrCh
	if werr != nil {
		return fmt.Errorf("write error: %w", werr)
	}
	if rerr != nil {
		return fmt.Errorf("read error: %w", rerr)
	}
	if int(n) != serverSize {
		return fmt.Errorf("received %d bytes, want %d", n, serverSize)
	}
	if !bytes.Equal(h.Sum(nil), wantServerHash[:]) {
		return errors.New("server payload SHA-256 mismatch")
	}
	return nil
}

func runHalfCloseStreamCheck(ctx context.Context, proxyAddr string, useSOCKS bool, seed uint64, clientSize, serverSize int) error {
	conn, err := dialViaProxy(ctx, proxyAddr, useSOCKS, netip.MustParseAddr("198.51.100.10"), 9003)
	if err != nil {
		return err
	}
	defer conn.Close()

	clientPayload, clientHash := fillDeterministicPattern(seed, clientSize)
	_, wantServerHash := fillDeterministicPattern(seed^0xa5a5a5a5, serverSize)

	var hdr [44]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(serverSize))
	binary.BigEndian.PutUint64(hdr[4:12], seed^0xa5a5a5a5)
	copy(hdr[12:44], clientHash[:])

	if _, err := conn.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := conn.Write(clientPayload); err != nil {
		return err
	}
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		if err := cw.CloseWrite(); err != nil {
			return err
		}
	}

	h := sha256.New()
	n, err := io.Copy(h, conn)
	if err != nil {
		return err
	}
	if int(n) != serverSize {
		return fmt.Errorf("half-close received %d bytes, want %d", n, serverSize)
	}
	if !bytes.Equal(h.Sum(nil), wantServerHash[:]) {
		return errors.New("half-close server payload SHA-256 mismatch")
	}
	return nil
}

func runAbruptServerResetCheck(ctx context.Context, proxyAddr string, useSOCKS bool) error {
	conn, err := dialViaProxy(ctx, proxyAddr, useSOCKS, netip.MustParseAddr("198.51.100.10"), 9004)
	if err != nil {
		return err
	}
	defer conn.Close()

	// Write > InitialWindow (512 KiB) while server abruptly resets after 64 KiB.
	// Must unblock cleanly without deadlocking!
	chunk := bytes.Repeat([]byte("C"), 32*1024)
	for i := 0; i < 16; i++ {
		if _, werr := conn.Write(chunk); werr != nil {
			break
		}
	}
	_, _ = io.Copy(io.Discard, conn)
	return nil
}

func runAbruptClientResetCheck(ctx context.Context, proxyAddr string, useSOCKS bool) error {
	conn, err := dialViaProxy(ctx, proxyAddr, useSOCKS, netip.MustParseAddr("198.51.100.10"), 9005)
	if err != nil {
		return err
	}
	buf := make([]byte, 8192)
	_, _ = io.ReadFull(conn, buf)
	// Abruptly close client side mid-transfer.
	return conn.Close()
}

func runDirectSessionUDPStress(ctx context.Context, sess *session.Session, flowIdx, packets int) error {
	rxCh := make(chan []byte, packets+4)
	flowID, release, err := sess.AllocUDPFlowHandler(func(_ uint16, pkt proto.UDPDatagramPayload) {
		cp := append([]byte(nil), pkt.Data...)
		select {
		case rxCh <- cp:
		default:
		}
	})
	if err != nil {
		return fmt.Errorf("AllocUDPFlowHandler %d: %w", flowIdx, err)
	}
	defer release()

	dst := netip.AddrPortFrom(netip.MustParseAddr("198.51.100.20"), uint16(7000+flowIdx))
	for seq := 0; seq < packets; seq++ {
		msg := fmt.Sprintf("direct-flow-%02d-seq-%02d-%s", flowIdx, seq, strings.Repeat("u", 400))
		if err := sendPhoneUDPWithRetry(sess, flowID, uint16(30000+flowIdx), dst, []byte(msg)); err != nil {
			return fmt.Errorf("SendUDPFlow %d seq %d: %w", flowIdx, seq, err)
		}
		want := "ECHO:" + msg
		select {
		case got := <-rxCh:
			if string(got) != want {
				return fmt.Errorf("direct UDP %d seq %d mismatch: len=%d want=%d", flowIdx, seq, len(got), len(want))
			}
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
			return fmt.Errorf("direct UDP %d seq %d timed out", flowIdx, seq)
		}
	}
	return nil
}

func runSOCKS5UDPStress(ctx context.Context, socksAddr string, flowIdx, packets int) error {
	var d net.Dialer
	cc, err := d.DialContext(ctx, "tcp", socksAddr)
	if err != nil {
		return err
	}
	defer cc.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = cc.SetDeadline(dl)
	}

	if _, err := cc.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return err
	}
	var m [2]byte
	if _, err := io.ReadFull(cc, m[:]); err != nil || m != [2]byte{0x05, 0x00} {
		return fmt.Errorf("udp assoc greeting: %x err=%v", m, err)
	}
	if _, err := cc.Write([]byte{0x05, 0x03, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return err
	}
	var rep [10]byte
	if _, err := io.ReadFull(cc, rep[:]); err != nil {
		return err
	}
	if rep[0] != 0x05 || rep[1] != 0x00 || rep[3] != 0x01 {
		return fmt.Errorf("udp assoc reply failed: %x", rep)
	}
	relayIP := net.IP(rep[4:8])
	relayPort := int(binary.BigEndian.Uint16(rep[8:10]))

	uc, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: relayIP, Port: relayPort})
	if err != nil {
		return err
	}
	defer uc.Close()

	dstIP := netip.MustParseAddr("198.51.100.30").As4()
	dstPort := uint16(8000 + flowIdx)
	buf := make([]byte, 2048)

	for seq := 0; seq < packets; seq++ {
		msg := fmt.Sprintf("socks5-flow-%02d-seq-%02d-%s", flowIdx, seq, strings.Repeat("s", 350))
		pkt := make([]byte, 0, 10+len(msg))
		pkt = append(pkt, 0x00, 0x00, 0x00, 0x01, dstIP[0], dstIP[1], dstIP[2], dstIP[3])
		pkt = binary.BigEndian.AppendUint16(pkt, dstPort)
		pkt = append(pkt, []byte(msg)...)

		_ = uc.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := uc.Write(pkt); err != nil {
			return err
		}
		n, err := uc.Read(buf)
		if err != nil {
			return fmt.Errorf("socks5 UDP %d seq %d read: %w", flowIdx, seq, err)
		}
		if n < 10 || buf[3] != 0x01 {
			return fmt.Errorf("socks5 UDP %d seq %d bad header", flowIdx, seq)
		}
		if string(buf[10:n]) != "ECHO:"+msg {
			return fmt.Errorf("socks5 UDP %d seq %d payload mismatch", flowIdx, seq)
		}
	}
	return nil
}

type mockFakeGSettings struct {
	mu     sync.Mutex
	values map[string]string
}

func newMockFakeGSettings() *mockFakeGSettings {
	return &mockFakeGSettings{
		values: map[string]string{
			"org.gnome.system.proxy mode":         "'none'",
			"org.gnome.system.proxy ignore-hosts": "['localhost', '127.0.0.0/8', '::1']",
			"org.gnome.system.proxy.http host":    "''",
			"org.gnome.system.proxy.http port":    "0",
			"org.gnome.system.proxy.https host":   "''",
			"org.gnome.system.proxy.https port":   "0",
			"org.gnome.system.proxy.socks host":   "''",
			"org.gnome.system.proxy.socks port":   "0",
		},
	}
}

func (f *mockFakeGSettings) run(_ context.Context, name string, args ...string) (string, error) {
	if name != "gsettings" || len(args) < 3 {
		return "", fmt.Errorf("unexpected cmd: %s %v", name, args)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	op := args[0]
	key := args[1] + " " + args[2]
	switch op {
	case "writable":
		return "true\n", nil
	case "get":
		v, ok := f.values[key]
		if !ok {
			return "", fmt.Errorf("missing key %s", key)
		}
		return v + "\n", nil
	case "set":
		if len(args) != 4 {
			return "", fmt.Errorf("unexpected set args: %v", args)
		}
		f.values[key] = args[3]
		return "", nil
	default:
		return "", fmt.Errorf("unsupported op %q", op)
	}
}

func (f *mockFakeGSettings) snapshot() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make(map[string]string, len(f.values))
	for k, v := range f.values {
		cp[k] = v
	}
	return cp
}

type mockNetMgrBackend struct {
	mu         sync.Mutex
	defaultV4  *netmgr.RouteSpec
	defaultV6  *netmgr.RouteSpec
	dnsBackend string
	dnsSnap    netmgr.DNSSnapshot
	dnsActive  bool
}

func (b *mockNetMgrBackend) GetDefaultRoute(family int) (*netmgr.RouteSpec, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch family {
	case 4:
		if b.defaultV4 == nil {
			return nil, nil
		}
		cp := *b.defaultV4
		return &cp, nil
	case 6:
		if b.defaultV6 == nil {
			return nil, nil
		}
		cp := *b.defaultV6
		return &cp, nil
	default:
		return nil, nil
	}
}

func (b *mockNetMgrBackend) SetDefaultRoute(route netmgr.RouteSpec) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	cp := route
	if route.Family == 4 {
		b.defaultV4 = &cp
	} else if route.Family == 6 {
		b.defaultV6 = &cp
	}
	return nil
}

func (b *mockNetMgrBackend) DeleteRoute(route netmgr.RouteSpec) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if route.Family == 4 && b.defaultV4 != nil && b.defaultV4.LinkName == route.LinkName {
		b.defaultV4 = nil
	}
	if route.Family == 6 && b.defaultV6 != nil && b.defaultV6.LinkName == route.LinkName {
		b.defaultV6 = nil
	}
	return nil
}

func (b *mockNetMgrBackend) DetectDNSBackend() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dnsBackend
}

func (b *mockNetMgrBackend) SnapshotDNS(ifName string) (netmgr.DNSSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	snap := b.dnsSnap
	if snap.Backend == "" {
		snap.Backend = b.dnsBackend
	}
	if snap.Interface == "" {
		snap.Interface = ifName
	}
	return snap, nil
}

func (b *mockNetMgrBackend) ApplyDNS(_ string, _ []netip.Addr) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dnsActive = true
	return nil
}

func (b *mockNetMgrBackend) RestoreDNS(_ netmgr.DNSSnapshot) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dnsActive = false
	return nil
}

func TestStressSessionChurnFailoverAndCrashRecovery(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.toml")
	leasesPath := filepath.Join(tmpDir, "leases.json")
	proxyStatePath := filepath.Join(tmpDir, "proxystate.json")
	netStatePath := filepath.Join(tmpDir, "netstate.json")

	cfg := config.Default()
	cfg.Proxy.HTTPAddr = "127.0.0.1:18080"
	cfg.Proxy.Socks5Addr = "127.0.0.1:11080"
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatalf("config.Save: %v", err)
	}
	if _, err := config.Load(cfgPath); err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	origV4 := netmgr.RouteSpec{
		Family:   4,
		Dst:      "0.0.0.0/0",
		Gateway:  "192.168.10.1",
		LinkName: "wlan0",
		Metric:   600,
	}
	origV6 := netmgr.RouteSpec{
		Family:   6,
		Dst:      "::/0",
		Gateway:  "fe80::1",
		LinkName: "wlan0",
		Metric:   600,
	}

	var expectedAV4, expectedBV4 netip.Addr
	var expectedAV6, expectedBV6 netip.Addr

	const iterations = 20
	for iter := 0; iter < iterations; iter++ {
		iterCtx, iterCancel := context.WithTimeout(context.Background(), 10*time.Second)

		leases, err := config.NewLeaseStore(leasesPath)
		if err != nil {
			iterCancel()
			t.Fatalf("iter %d NewLeaseStore: %v", iter, err)
		}
		mgr := session.NewManager(leases)

		sessA, _, linkA, phoneLinkA, errA, pErrA := startSessionPair(t, iterCtx, "STRESS-PHONE-A", "both", 16*1024)
		sessB, phoneB, linkB, phoneLinkB, errB, pErrB := startSessionPair(t, iterCtx, "STRESS-PHONE-B", "forward", 16*1024)

		if err := mgr.Register(sessA); err != nil {
			iterCancel()
			t.Fatalf("iter %d Register A: %v", iter, err)
		}
		if err := mgr.Register(sessB); err != nil {
			iterCancel()
			t.Fatalf("iter %d Register B: %v", iter, err)
		}

		// Verify deterministic Virtual LAN IP persistence across all 20 reconnect iterations.
		if iter == 0 {
			expectedAV4, expectedAV6 = sessA.IPv4(), sessA.IPv6()
			expectedBV4, expectedBV6 = sessB.IPv4(), sessB.IPv6()
			if !expectedAV4.IsValid() || !expectedBV4.IsValid() || expectedAV4 == expectedBV4 {
				iterCancel()
				t.Fatalf("invalid initial leases: A=%v B=%v", expectedAV4, expectedBV4)
			}
		} else {
			if sessA.IPv4() != expectedAV4 || sessA.IPv6() != expectedAV6 {
				iterCancel()
				t.Fatalf("iter %d phone A IP changed: got %v/%v want %v/%v", iter, sessA.IPv4(), sessA.IPv6(), expectedAV4, expectedAV6)
			}
			if sessB.IPv4() != expectedBV4 || sessB.IPv6() != expectedBV6 {
				iterCancel()
				t.Fatalf("iter %d phone B IP changed: got %v/%v want %v/%v", iter, sessB.IPv4(), sessB.IPv6(), expectedBV4, expectedBV6)
			}
		}

		if got := mgr.PrimaryForward(); got != sessA {
			iterCancel()
			t.Fatalf("iter %d expected PrimaryForward == phone A, got %v", iter, got)
		}

		fg := newMockFakeGSettings()
		priorGSettings := fg.snapshot()
		dp := desktopproxy.New(proxyStatePath, fg.run)
		if !dp.Available() {
			iterCancel()
			t.Fatalf("iter %d mock desktopproxy unavailable", iter)
		}
		if err := dp.Enable("127.0.0.1", 18080, "127.0.0.1", 11080, nil); err != nil {
			iterCancel()
			t.Fatalf("iter %d desktopproxy Enable: %v", iter, err)
		}
		if !dp.Active() {
			iterCancel()
			t.Fatalf("iter %d expected desktopproxy Active", iter)
		}

		nb := &mockNetMgrBackend{
			defaultV4:  &origV4,
			defaultV6:  &origV6,
			dnsBackend: "systemd-resolved",
			dnsSnap: netmgr.DNSSnapshot{
				Backend:     "systemd-resolved",
				Interface:   "tetherx-stress0",
				PrevServers: []string{"1.1.1.1"},
			},
		}
		nm := netmgr.New(netStatePath, nb)
		if err := nm.EnableGateway("tetherx-stress0", []netip.Addr{
			netip.MustParseAddr("10.214.0.1"),
			netip.MustParseAddr("fd7e:7e40::1"),
		}); err != nil {
			iterCancel()
			t.Fatalf("iter %d netmgr EnableGateway: %v", iter, err)
		}

		// Abruptly close phone A and verify automatic failover to phone B.
		_ = linkA.Close()
		_ = phoneLinkA.Close()
		<-errA
		<-pErrA

		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) && mgr.PrimaryForward() != sessB {
			time.Sleep(time.Millisecond)
		}
		if got := mgr.PrimaryForward(); got != sessB {
			iterCancel()
			t.Fatalf("iter %d expected failover to phone B, got %v", iter, got)
		}
		if mgr.BySerial("STRESS-PHONE-A") != nil {
			iterCancel()
			t.Fatalf("iter %d expected phone A unregistered after abrupt close", iter)
		}

		// Simulate ungraceful crash recovery via fresh Managers calling RecoverIfStale().
		dpRec := desktopproxy.New(proxyStatePath, fg.run)
		recoveredProxy, err := dpRec.RecoverIfStale()
		if err != nil || !recoveredProxy {
			iterCancel()
			t.Fatalf("iter %d desktopproxy RecoverIfStale failed: rec=%v err=%v", iter, recoveredProxy, err)
		}
		if again, err := dpRec.RecoverIfStale(); err != nil || again {
			iterCancel()
			t.Fatalf("iter %d second desktopproxy RecoverIfStale should no-op: rec=%v err=%v", iter, again, err)
		}

		nmRec := netmgr.New(netStatePath, nb)
		recoveredNet, err := nmRec.RecoverIfStale()
		if err != nil || !recoveredNet {
			iterCancel()
			t.Fatalf("iter %d netmgr RecoverIfStale failed: rec=%v err=%v", iter, recoveredNet, err)
		}
		if again, err := nmRec.RecoverIfStale(); err != nil || again {
			iterCancel()
			t.Fatalf("iter %d second netmgr RecoverIfStale should no-op: rec=%v err=%v", iter, again, err)
		}

		// Verify exact restoration back to prior desktop proxy state ('none') & prior routes/DNS.
		restoredGSettings := fg.snapshot()
		if !reflect.DeepEqual(restoredGSettings, priorGSettings) {
			iterCancel()
			t.Fatalf("iter %d desktop proxy mismatch after recovery:\n got: %v\nwant: %v", iter, restoredGSettings, priorGSettings)
		}
		if nb.defaultV4 == nil || !reflect.DeepEqual(*nb.defaultV4, origV4) {
			iterCancel()
			t.Fatalf("iter %d defaultV4 mismatch: %+v", iter, nb.defaultV4)
		}
		if nb.defaultV6 == nil || !reflect.DeepEqual(*nb.defaultV6, origV6) {
			iterCancel()
			t.Fatalf("iter %d defaultV6 mismatch: %+v", iter, nb.defaultV6)
		}
		if nb.dnsActive {
			iterCancel()
			t.Fatalf("iter %d expected DNS inactive after recovery", iter)
		}

		// Verify zero residual state files or temp files remain.
		for _, p := range []string{proxyStatePath, netStatePath} {
			if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
				iterCancel()
				t.Fatalf("iter %d residual state file %s still exists: err=%v", iter, p, err)
			}
		}
		entries, err := os.ReadDir(tmpDir)
		if err != nil {
			iterCancel()
			t.Fatalf("iter %d ReadDir: %v", iter, err)
		}
		var leftover []string
		for _, e := range entries {
			name := e.Name()
			if name != "config.toml" && name != "leases.json" {
				leftover = append(leftover, name)
			}
		}
		if len(leftover) > 0 && !slices.Equal(leftover, nil) {
			iterCancel()
			t.Fatalf("iter %d unexpected residual files in %s: %v", iter, tmpDir, leftover)
		}

		// Tear down phone B cleanly before next iteration.
		_ = sessB.Close()
		_ = phoneB.Close()
		_ = linkB.Close()
		_ = phoneLinkB.Close()
		<-errB
		<-pErrB
		iterCancel()
	}
}

func TestStressHTTPUserAgentMaskingAndEncryptedDNS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 1. Concurrent DNS lookups: encrypted DoH must strictly outrank a faster plaintext UDP upstream.
	var udpHits, dohHits atomic.Int64
	udpPC, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udpPC.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, rerr := udpPC.ReadFrom(buf)
			if rerr != nil {
				return
			}
			udpHits.Add(1)
			var req mdns.Msg
			if uerr := req.Unpack(buf[:n]); uerr != nil || len(req.Question) == 0 {
				continue
			}
			wire, err := buildMockDNSReply(&req)
			if err == nil {
				_, _ = udpPC.WriteTo(wire, addr)
			}
		}
	}()

	dohSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dohHits.Add(1)
		time.Sleep(20 * time.Millisecond)
		body, rerr := io.ReadAll(r.Body)
		if rerr != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		var req mdns.Msg
		if uerr := req.Unpack(body); uerr != nil || len(req.Question) == 0 {
			http.Error(w, "bad dns", http.StatusBadRequest)
			return
		}
		wire, err := buildMockDNSReply(&req)
		if err != nil {
			http.Error(w, "pack err", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(wire)
	}))
	defer dohSrv.Close()

	certPool := x509.NewCertPool()
	certPool.AddCert(dohSrv.Certificate())

	dnsSrv, err := dns.NewServer(config.DNSConfig{
		Mode: "auto",
		Upstreams: []string{
			"udp://" + udpPC.LocalAddr().String(),
			dohSrv.URL + "/dns-query",
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dnsSrv.SetRootCAs(certPool)

	const dnsWorkers = 32
	var dnsWG sync.WaitGroup
	dnsErrs := make(chan error, dnsWorkers)
	for i := 0; i < dnsWorkers; i++ {
		dnsWG.Add(1)
		go func(idx int) {
			defer dnsWG.Done()
			q := new(mdns.Msg)
			q.SetQuestion(fmt.Sprintf("stream-%d.example.com.", idx), mdns.TypeA)
			_, stat, exErr := dnsSrv.Exchange(ctx, q)
			if exErr != nil {
				dnsErrs <- fmt.Errorf("worker %d dns exchange: %w", idx, exErr)
				return
			}
			if !strings.HasPrefix(stat.Upstream, "https://") {
				dnsErrs <- fmt.Errorf("worker %d used non-DoH upstream %q", idx, stat.Upstream)
			}
		}(i)
	}
	dnsWG.Wait()
	close(dnsErrs)
	for e := range dnsErrs {
		t.Fatal(e)
	}
	if dohHits.Load() < dnsWorkers || udpHits.Load() != 0 {
		t.Fatalf("expected encrypted DoH to exclusively serve %d queries (udpHits=%d, dohHits=%d)", dnsWorkers, udpHits.Load(), dohHits.Load())
	}

	// 2. 64 concurrent streams (32 plain-HTTP masked + 32 binary TLS untouched) through SOCKS5 & HTTPConnect.
	pcSess, phoneSess, linkPC, linkPhone, pcErrCh, phoneErrCh := startSessionPair(t, ctx, "stress-stealth", "both", 256*1024)
	defer func() {
		_ = pcSess.Close()
		_ = phoneSess.Close()
		_ = linkPC.Close()
		_ = linkPhone.Close()
		<-pcErrCh
		<-phoneErrCh
	}()

	// Simple echo server on the mock phone side so each TCP stream returns exact bytes received on the wire.
	phoneSess.SetTCPOpenHandler(func(conn net.Conn, _ netip.AddrPort) error {
		defer conn.Close()
		_, err := io.Copy(conn, conn)
		return err
	})

	mgr := session.NewManager(nil)
	if err := mgr.Register(pcSess); err != nil {
		t.Fatal(err)
	}

	const maskedUA = "Mozilla/5.0 (Linux; Android 16; Pixel 10 Pro XL) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Mobile Safari/537.36"

	socksLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socksLn.Close()
	socks := proxy.NewSOCKS5(socksLn.Addr().String(), mgr.PrimaryForward, dnsSrv)
	socks.SetManager(mgr)
	socks.SetUserAgentMask(true, maskedUA)
	go func() { _ = socks.Serve(ctx, socksLn) }()

	httpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer httpLn.Close()
	httpProxy := proxy.NewHTTPConnect(httpLn.Addr().String(), mgr.PrimaryForward, dnsSrv)
	httpProxy.SetManager(mgr)
	httpProxy.SetUserAgentMask(true, maskedUA)
	go func() { _ = httpProxy.Serve(ctx, httpLn) }()

	dialSOCKS5 := func() (net.Conn, error) {
		c, derr := net.DialTimeout("tcp", socksLn.Addr().String(), 3*time.Second)
		if derr != nil {
			return nil, derr
		}
		_ = c.SetDeadline(time.Now().Add(8 * time.Second))
		if _, werr := c.Write([]byte{0x05, 0x01, 0x00}); werr != nil {
			_ = c.Close()
			return nil, werr
		}
		var m [2]byte
		if _, rerr := io.ReadFull(c, m[:]); rerr != nil {
			_ = c.Close()
			return nil, rerr
		}
		if _, werr := c.Write([]byte{0x05, 0x01, 0x00, 0x01, 93, 184, 216, 34, 0x00, 0x50}); werr != nil {
			_ = c.Close()
			return nil, werr
		}
		var rep [10]byte
		if _, rerr := io.ReadFull(c, rep[:]); rerr != nil || rep[1] != 0x00 {
			_ = c.Close()
			return nil, fmt.Errorf("socks5 connect failed: %x err=%v", rep, rerr)
		}
		return c, nil
	}

	dialHTTPConnect := func() (net.Conn, *bufio.Reader, error) {
		c, derr := net.DialTimeout("tcp", httpLn.Addr().String(), 3*time.Second)
		if derr != nil {
			return nil, nil, derr
		}
		_ = c.SetDeadline(time.Now().Add(8 * time.Second))
		if _, werr := io.WriteString(c, "CONNECT 93.184.216.34:443 HTTP/1.1\r\nHost: 93.184.216.34:443\r\n\r\n"); werr != nil {
			_ = c.Close()
			return nil, nil, werr
		}
		br := bufio.NewReader(c)
		resp, rerr := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
		if rerr != nil || resp.StatusCode != http.StatusOK {
			_ = c.Close()
			return nil, nil, fmt.Errorf("CONNECT failed: resp=%v err=%v", resp, rerr)
		}
		return c, br, nil
	}

	leakAgents := []string{
		"Roku/DVP-12.5 (12.5.5.4174-95)",
		"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36",
		"Debian APT-HTTP/1.3 (2.6.1)",
	}

	const httpStreams = 32
	const tlsStreams = 32
	var wg sync.WaitGroup
	streamErrs := make(chan error, httpStreams+tlsStreams)

	for i := 0; i < httpStreams; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			origUA := leakAgents[idx%len(leakAgents)]
			body := fmt.Sprintf("chunk-%d", idx)
			reqRaw := fmt.Sprintf(
				"POST /stream-%d HTTP/1.1\r\nHost: cdn.example.com\r\nUser-Agent: %s\r\nX-Forwarded-For: 10.42.0.%d\r\nVia: 1.1 gateway\r\nX-Real-IP: 192.168.1.%d\r\nContent-Length: %d\r\n\r\n%s",
				idx, origUA, 10+(idx%200), 10+(idx%200), len(body), body,
			)
			var (
				c   net.Conn
				r   io.Reader
				err error
			)
			if idx%2 == 0 {
				c, err = dialSOCKS5()
				r = c
			} else {
				var br *bufio.Reader
				c, br, err = dialHTTPConnect()
				r = br
			}
			if err != nil {
				streamErrs <- fmt.Errorf("http stream %d dial: %w", idx, err)
				return
			}
			defer c.Close()

			if _, werr := io.WriteString(c, reqRaw); werr != nil {
				streamErrs <- fmt.Errorf("http stream %d write: %w", idx, werr)
				return
			}
			var echo strings.Builder
			buf := make([]byte, 1024)
			for !strings.Contains(echo.String(), body) {
				n, rerr := r.Read(buf)
				if n > 0 {
					echo.Write(buf[:n])
				}
				if rerr != nil {
					break
				}
			}
			got := echo.String()
			if !strings.Contains(got, maskedUA) || !strings.Contains(got, body) {
				streamErrs <- fmt.Errorf("http stream %d missing masked UA or body: %q", idx, got)
				return
			}
			for _, bad := range []string{"Roku/", "Linux x86_64", "APT-HTTP", "X-Forwarded-For", "Via:", "X-Real-IP"} {
				if strings.Contains(got, bad) {
					streamErrs <- fmt.Errorf("http stream %d leaked %q in: %q", idx, bad, got)
					return
				}
			}
		}(i)
	}

	for i := 0; i < tlsStreams; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			payload := append([]byte("\x16\x03\x01\x01\x00"), bytes.Repeat([]byte{byte('A' + idx%26)}, 1024)...)
			payload = append(payload, []byte("User-Agent: binary-keep\r\n\r\n")...)
			var (
				c   net.Conn
				r   io.Reader
				err error
			)
			if idx%2 == 0 {
				c, err = dialSOCKS5()
				r = c
			} else {
				var br *bufio.Reader
				c, br, err = dialHTTPConnect()
				r = br
			}
			if err != nil {
				streamErrs <- fmt.Errorf("tls stream %d dial: %w", idx, err)
				return
			}
			defer c.Close()

			if _, werr := c.Write(payload); werr != nil {
				streamErrs <- fmt.Errorf("tls stream %d write: %w", idx, werr)
				return
			}
			got := make([]byte, len(payload))
			if _, rerr := io.ReadFull(r, got); rerr != nil {
				streamErrs <- fmt.Errorf("tls stream %d read echo: %w", idx, rerr)
				return
			}
			if !bytes.Equal(got, payload) {
				streamErrs <- fmt.Errorf("tls stream %d binary mismatch (len got=%d want=%d)", idx, len(got), len(payload))
			}
		}(i)
	}

	wg.Wait()
	close(streamErrs)
	for e := range streamErrs {
		t.Fatal(e)
	}
}
