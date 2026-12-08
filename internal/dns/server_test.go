package dns

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/tetherx/tetherx/internal/config"
)

func startMockUDPUpstream(t *testing.T, delay time.Duration, ip string, ttl uint32) (string, *atomic.Int64) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	var hits atomic.Int64
	srv := &mdns.Server{
		PacketConn: pc,
		Handler: mdns.HandlerFunc(func(w mdns.ResponseWriter, r *mdns.Msg) {
			hits.Add(1)
			if delay > 0 {
				time.Sleep(delay)
			}
			resp := new(mdns.Msg)
			resp.SetReply(r)
			if len(r.Question) > 0 && r.Question[0].Qtype == mdns.TypeA {
				rr, err := mdns.NewRR(fmt.Sprintf("%s %d IN A %s", r.Question[0].Name, ttl, ip))
				if err == nil {
					resp.Answer = append(resp.Answer, rr)
				}
			}
			_ = w.WriteMsg(resp)
		}),
	}
	ready := make(chan struct{})
	srv.NotifyStartedFunc = func() { close(ready) }
	go func() {
		_ = srv.ActivateAndServe()
	}()
	<-ready
	t.Cleanup(func() {
		_ = srv.Shutdown()
	})
	return pc.LocalAddr().String(), &hits
}

func newAQuery(name string) *mdns.Msg {
	m := new(mdns.Msg)
	m.SetQuestion(mdns.Fqdn(name), mdns.TypeA)
	m.RecursionDesired = true
	return m
}

func TestDNSBlocklistCacheAndLatencyRanking(t *testing.T) {
	dir := t.TempDir()
	blocklistPath := filepath.Join(dir, "hosts.txt")
	blocklistContent := "# test blocklist\n0.0.0.0 ads.example.com\n127.0.0.1 tracker.example.net # inline\n"
	if err := os.WriteFile(blocklistPath, []byte(blocklistContent), 0o600); err != nil {
		t.Fatalf("write blocklist: %v", err)
	}

	slowAddr, slowHits := startMockUDPUpstream(t, 80*time.Millisecond, "198.51.100.1", 60)
	fastAddr, fastHits := startMockUDPUpstream(t, 0, "198.51.100.2", 60)

	srv, err := NewServer(config.DNSConfig{
		Mode: "auto",
		Upstreams: []string{
			"udp://" + slowAddr,
			"udp://" + fastAddr,
		},
		BlocklistPaths: []string{blocklistPath},
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Blocked domain returns NXDOMAIN without hitting upstream.
	blockedResp, blockedStat, err := srv.Exchange(ctx, newAQuery("ads.example.com"))
	if err != nil {
		t.Fatalf("blocked Exchange: %v", err)
	}
	if !blockedStat.Blocked {
		t.Fatalf("expected QueryStat.Blocked == true, got %+v", blockedStat)
	}
	if blockedResp.Rcode != mdns.RcodeNameError {
		t.Fatalf("expected NXDOMAIN (%d), got %d", mdns.RcodeNameError, blockedResp.Rcode)
	}
	if slowHits.Load() != 0 || fastHits.Load() != 0 {
		t.Fatalf("blocked query hit upstream: slow=%d fast=%d", slowHits.Load(), fastHits.Load())
	}

	// 2. Allowed domain hits upstream once, returns cached answer on second query.
	okResp1, okStat1, err := srv.Exchange(ctx, newAQuery("ok.example.com"))
	if err != nil {
		t.Fatalf("ok Exchange 1: %v", err)
	}
	if okStat1.Blocked || okStat1.Cached {
		t.Fatalf("unexpected stat for first ok query: %+v", okStat1)
	}
	if okResp1.Rcode != mdns.RcodeSuccess || len(okResp1.Answer) != 1 {
		t.Fatalf("unexpected first ok response: %+v", okResp1)
	}
	hitsAfterFirst := slowHits.Load() + fastHits.Load()
	if hitsAfterFirst != 1 {
		t.Fatalf("expected total upstream hits == 1, got %d", hitsAfterFirst)
	}

	okResp2, okStat2, err := srv.Exchange(ctx, newAQuery("ok.example.com"))
	if err != nil {
		t.Fatalf("ok Exchange 2: %v", err)
	}
	if !okStat2.Cached || okStat2.Blocked {
		t.Fatalf("expected cached stat on second ok query, got %+v", okStat2)
	}
	if okResp2.Rcode != mdns.RcodeSuccess || len(okResp2.Answer) != 1 {
		t.Fatalf("unexpected second ok response: %+v", okResp2)
	}
	if slowHits.Load()+fastHits.Load() != 1 {
		t.Fatalf("expected cached query not to hit upstream, got slow=%d fast=%d", slowHits.Load(), fastHits.Load())
	}

	// 3. Rank pass: uncached queries measure both upstreams and then strongly prefer fast upstream.
	for i := 0; i < 6; i++ {
		qname := fmt.Sprintf("rank-%d.example.com", i)
		resp, stat, err := srv.Exchange(ctx, newAQuery(qname))
		if err != nil {
			t.Fatalf("rank Exchange %d: %v", i, err)
		}
		if stat.Cached || stat.Blocked || resp.Rcode != mdns.RcodeSuccess {
			t.Fatalf("unexpected rank response/stat %d: resp=%v stat=%+v", i, resp, stat)
		}
	}

	if slowHits.Load() != 1 {
		t.Fatalf("expected slow upstream to be probed once then avoided, got slowHits=%d fastHits=%d", slowHits.Load(), fastHits.Load())
	}
	if fastHits.Load() < 5 {
		t.Fatalf("expected fast upstream to serve ranked queries, got fastHits=%d", fastHits.Load())
	}

	recent := srv.RecentQueries(10)
	if len(recent) != 9 {
		t.Fatalf("expected 9 recent queries, got %d", len(recent))
	}
}

func TestDoHAndDoTUpstreams(t *testing.T) {
	// Local DoH server (RFC 8484 POST application/dns-message).
	dohSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/dns-message" {
			http.Error(w, "bad content-type", http.StatusUnsupportedMediaType)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req := new(mdns.Msg)
		if err := req.Unpack(body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp := new(mdns.Msg)
		resp.SetReply(req)
		if len(req.Question) > 0 {
			rr, err := mdns.NewRR(fmt.Sprintf("%s 60 IN A 192.0.2.10", req.Question[0].Name))
			if err == nil {
				resp.Answer = append(resp.Answer, rr)
			}
		}
		wire, err := resp.Pack()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(wire)
	}))
	defer dohSrv.Close()

	// Local DoT server reusing httptest's valid SAN certificate (127.0.0.1).
	certPool := x509.NewCertPool()
	certPool.AddCert(dohSrv.Certificate())

	dotTLSConfig := &tls.Config{
		Certificates: dohSrv.TLS.Certificates,
		MinVersion:   tls.VersionTLS13,
	}
	dotLn, err := tls.Listen("tcp", "127.0.0.1:0", dotTLSConfig)
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	defer dotLn.Close()

	go func() {
		for {
			conn, err := dotLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var lenBuf [2]byte
				if _, err := io.ReadFull(c, lenBuf[:]); err != nil {
					return
				}
				n := binary.BigEndian.Uint16(lenBuf[:])
				payload := make([]byte, n)
				if _, err := io.ReadFull(c, payload); err != nil {
					return
				}
				req := new(mdns.Msg)
				if err := req.Unpack(payload); err != nil {
					return
				}
				resp := new(mdns.Msg)
				resp.SetReply(req)
				if len(req.Question) > 0 {
					rr, err := mdns.NewRR(fmt.Sprintf("%s 60 IN A 192.0.2.20", req.Question[0].Name))
					if err == nil {
						resp.Answer = append(resp.Answer, rr)
					}
				}
				wire, err := resp.Pack()
				if err != nil {
					return
				}
				var outLen [2]byte
				binary.BigEndian.PutUint16(outLen[:], uint16(len(wire)))
				_, _ = c.Write(outLen[:])
				_, _ = c.Write(wire)
			}(conn)
		}
	}()

	var mu sync.Mutex
	var dialed []string
	customDialer := func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, network+":"+addr)
		mu.Unlock()
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Test DoH upstream.
	dohClient, err := NewServer(config.DNSConfig{
		Mode:      "auto",
		Upstreams: []string{dohSrv.URL + "/dns-query"},
	}, customDialer)
	if err != nil {
		t.Fatalf("NewServer DoH: %v", err)
	}
	dohClient.SetRootCAs(certPool)

	dohResp, dohStat, err := dohClient.Exchange(ctx, newAQuery("doh.example.com"))
	if err != nil {
		t.Fatalf("DoH Exchange: %v", err)
	}
	if dohResp.Rcode != mdns.RcodeSuccess || len(dohResp.Answer) != 1 {
		t.Fatalf("unexpected DoH response: %+v", dohResp)
	}
	if a, ok := dohResp.Answer[0].(*mdns.A); !ok || a.A.String() != "192.0.2.10" {
		t.Fatalf("unexpected DoH A record: %v", dohResp.Answer[0])
	}
	if dohStat.Blocked || dohStat.Cached {
		t.Fatalf("unexpected DoH stat: %+v", dohStat)
	}

	// Test DoT upstream.
	dotClient, err := NewServer(config.DNSConfig{
		Mode:      "auto",
		Upstreams: []string{"tls://" + dotLn.Addr().String()},
	}, customDialer)
	if err != nil {
		t.Fatalf("NewServer DoT: %v", err)
	}
	dotClient.SetRootCAs(certPool)

	dotResp, dotStat, err := dotClient.Exchange(ctx, newAQuery("dot.example.com"))
	if err != nil {
		t.Fatalf("DoT Exchange: %v", err)
	}
	if dotResp.Rcode != mdns.RcodeSuccess || len(dotResp.Answer) != 1 {
		t.Fatalf("unexpected DoT response: %+v", dotResp)
	}
	if a, ok := dotResp.Answer[0].(*mdns.A); !ok || a.A.String() != "192.0.2.20" {
		t.Fatalf("unexpected DoT A record: %v", dotResp.Answer[0])
	}
	if dotStat.Blocked || dotStat.Cached {
		t.Fatalf("unexpected DoT stat: %+v", dotStat)
	}

	mu.Lock()
	dialCount := len(dialed)
	mu.Unlock()
	if dialCount < 2 {
		t.Fatalf("expected customDialer to be called for DoH and DoT, got %v", dialed)
	}
}

func TestAdGuardBlocklistAndExceptions(t *testing.T) {
	dir := t.TempDir()
	blPath := filepath.Join(dir, "adguard.txt")
	content := strings.Join([]string{
		"! Title: Test filter",
		"[Adblock Plus 2.0]",
		"||ads.tracker.org^",
		"||banner.example.net^$important",
		"@@||safe.ads.tracker.org^",
		"0.0.0.0 multi1.example.com multi2.example.com",
		"||example.com/path/ad.js",
	}, "\n")
	if err := os.WriteFile(blPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write blocklist: %v", err)
	}

	upAddr, upHits := startMockUDPUpstream(t, 0, "203.0.113.10", 30)
	srv, err := NewServer(config.DNSConfig{
		Mode:           "auto",
		Upstreams:      []string{"udp://" + upAddr},
		BlocklistPaths: []string{blPath},
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx := context.Background()
	shouldBlock := []string{
		"ads.tracker.org",
		"sub.ads.tracker.org",
		"banner.example.net",
		"multi1.example.com",
		"multi2.example.com",
	}
	for _, dom := range shouldBlock {
		resp, stat, err := srv.Exchange(ctx, newAQuery(dom))
		if err != nil {
			t.Fatalf("Exchange(%s): %v", dom, err)
		}
		if !stat.Blocked || resp.Rcode != mdns.RcodeNameError {
			t.Fatalf("expected %s to be blocked with NXDOMAIN, got stat=%+v rcode=%d", dom, stat, resp.Rcode)
		}
	}
	if upHits.Load() != 0 {
		t.Fatalf("expected 0 upstream hits for blocked domains, got %d", upHits.Load())
	}

	shouldAllow := []string{
		"safe.ads.tracker.org",
		"deep.safe.ads.tracker.org",
		"notads.tracker.org",
		"example.com",
	}
	for _, dom := range shouldAllow {
		resp, stat, err := srv.Exchange(ctx, newAQuery(dom))
		if err != nil {
			t.Fatalf("Exchange(%s): %v", dom, err)
		}
		if stat.Blocked || resp.Rcode != mdns.RcodeSuccess {
			t.Fatalf("expected %s to be allowed, got stat=%+v rcode=%d", dom, stat, resp.Rcode)
		}
	}
	if upHits.Load() != int64(len(shouldAllow)) {
		t.Fatalf("expected %d upstream hits, got %d", len(shouldAllow), upHits.Load())
	}
}

func TestServePacketConnListenerTCPFallbackAndRingBuffer(t *testing.T) {
	// Start a TCP mock upstream.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp upstream: %v", err)
	}
	var tcpHits atomic.Int64
	tcpUp := &mdns.Server{
		Listener: ln,
		Handler: mdns.HandlerFunc(func(w mdns.ResponseWriter, r *mdns.Msg) {
			tcpHits.Add(1)
			resp := new(mdns.Msg)
			resp.SetReply(r)
			if len(r.Question) > 0 {
				rr, _ := mdns.NewRR(fmt.Sprintf("%s 30 IN A 198.51.100.77", r.Question[0].Name))
				if rr != nil {
					resp.Answer = append(resp.Answer, rr)
				}
			}
			_ = w.WriteMsg(resp)
		}),
	}
	ready := make(chan struct{})
	tcpUp.NotifyStartedFunc = func() { close(ready) }
	go func() { _ = tcpUp.ActivateAndServe() }()
	<-ready
	t.Cleanup(func() { _ = tcpUp.Shutdown() })

	// Include a dead upstream first to exercise fallback to tcp://.
	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dead port: %v", err)
	}
	deadAddr := deadLn.Addr().String()
	_ = deadLn.Close()

	srv, err := NewServer(config.DNSConfig{
		Mode: "tcp",
		Upstreams: []string{
			"tcp://" + deadAddr,
			"tcp://" + ln.Addr().String(),
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// ServePacketConn (UDP) and ServeListener (TCP).
	udpPC, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp server: %v", err)
	}
	defer udpPC.Close()
	go func() { _ = srv.ServePacketConn(udpPC) }()

	tcpLN, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp server: %v", err)
	}
	defer tcpLN.Close()
	go func() { _ = srv.ServeListener(tcpLN) }()

	udpClient := &mdns.Client{Net: "udp", Timeout: 2 * time.Second}
	rUDP, _, err := udpClient.Exchange(newAQuery("via-udp.example.com"), udpPC.LocalAddr().String())
	if err != nil {
		t.Fatalf("udp client Exchange: %v", err)
	}
	if rUDP.Rcode != mdns.RcodeSuccess || len(rUDP.Answer) != 1 {
		t.Fatalf("unexpected udp server response: %+v", rUDP)
	}

	tcpClient := &mdns.Client{Net: "tcp", Timeout: 2 * time.Second}
	rTCP, _, err := tcpClient.Exchange(newAQuery("via-tcp.example.com"), tcpLN.Addr().String())
	if err != nil {
		t.Fatalf("tcp client Exchange: %v", err)
	}
	if rTCP.Rcode != mdns.RcodeSuccess || len(rTCP.Answer) != 1 {
		t.Fatalf("unexpected tcp server response: %+v", rTCP)
	}
	if tcpHits.Load() != 2 {
		t.Fatalf("expected 2 tcp upstream hits, got %d", tcpHits.Load())
	}

	// Fill ring buffer beyond 200 entries and verify cap + newest-first order.
	ctx := context.Background()
	for i := 0; i < 210; i++ {
		_, _, err := srv.Exchange(ctx, newAQuery(fmt.Sprintf("ring-%d.example.com", i)))
		if err != nil {
			t.Fatalf("ring Exchange %d: %v", i, err)
		}
	}
	allRecent := srv.RecentQueries(0)
	if len(allRecent) != 200 {
		t.Fatalf("expected ring buffer cap 200, got %d", len(allRecent))
	}
	if allRecent[0].Name != "ring-209.example.com" {
		t.Fatalf("expected newest query first (ring-209.example.com), got %s", allRecent[0].Name)
	}
	top5 := srv.RecentQueries(5)
	if len(top5) != 5 || top5[4].Name != "ring-205.example.com" {
		t.Fatalf("unexpected top 5 recent queries: %+v", top5)
	}
}

func TestCacheZeroTTLAndValidationErrors(t *testing.T) {
	upAddr, hits := startMockUDPUpstream(t, 0, "198.51.100.5", 0)
	srv, err := NewServer(config.DNSConfig{
		Mode:      "auto",
		Upstreams: []string{"udp://" + upAddr},
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		_, stat, err := srv.Exchange(ctx, newAQuery("nocache.example.com"))
		if err != nil {
			t.Fatalf("Exchange %d: %v", i, err)
		}
		if stat.Cached {
			t.Fatalf("expected TTL=0 not to be cached")
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 upstream hits for TTL=0, got %d", hits.Load())
	}

	if _, err := NewServer(config.DNSConfig{Mode: "invalid-mode"}, nil); err == nil {
		t.Fatal("expected error for invalid DNS mode")
	}
	if _, err := NewServer(config.DNSConfig{Upstreams: []string{"ftp://1.1.1.1"}}, nil); err == nil {
		t.Fatal("expected error for unsupported upstream scheme")
	}
}

func TestBlackholeUpstreamFallbackWithinSharedDeadline(t *testing.T) {
	// Blackhole UDP upstream: accepts packets and never replies.
	blackholePC, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen blackhole udp: %v", err)
	}
	defer blackholePC.Close()
	var blackholeHits atomic.Int64
	go func() {
		buf := make([]byte, 4096)
		for {
			_, _, err := blackholePC.ReadFrom(buf)
			if err != nil {
				return
			}
			blackholeHits.Add(1)
		}
	}()

	healthyAddr, healthyHits := startMockUDPUpstream(t, 0, "198.51.100.88", 60)

	srv, err := NewServer(config.DNSConfig{
		Mode: "auto",
		Upstreams: []string{
			"udp://" + blackholePC.LocalAddr().String(),
			"udp://" + healthyAddr,
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	resp, stat, err := srv.Exchange(ctx, newAQuery("fallback.example.com"))
	if err != nil {
		t.Fatalf("Exchange failed when primary blackholed: %v", err)
	}
	if resp.Rcode != mdns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Fatalf("unexpected fallback response: %+v", resp)
	}
	if stat.Upstream != "udp://"+healthyAddr {
		t.Fatalf("expected healthy upstream %q, got %q", "udp://"+healthyAddr, stat.Upstream)
	}
	if blackholeHits.Load() < 1 || healthyHits.Load() != 1 {
		t.Fatalf("expected blackhole >=1 and healthy ==1, got blackhole=%d healthy=%d", blackholeHits.Load(), healthyHits.Load())
	}
}

func TestCosmeticRulesDoNotBlockDomain(t *testing.T) {
	dir := t.TempDir()
	blPath := filepath.Join(dir, "cosmetic.txt")
	content := strings.Join([]string{
		"example.com##.ad-banner",
		"example.com#@#.ad",
		"example.com#?#.ad",
		"example.com#$#.ad",
		"0.0.0.0 ads.example.com # inline comment",
	}, "\n")
	if err := os.WriteFile(blPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write blocklist: %v", err)
	}

	upAddr, upHits := startMockUDPUpstream(t, 0, "203.0.113.42", 60)
	srv, err := NewServer(config.DNSConfig{
		Mode:           "auto",
		Upstreams:      []string{"udp://" + upAddr},
		BlocklistPaths: []string{blPath},
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx := context.Background()
	resp, stat, err := srv.Exchange(ctx, newAQuery("example.com"))
	if err != nil {
		t.Fatalf("Exchange(example.com): %v", err)
	}
	if stat.Blocked || resp.Rcode != mdns.RcodeSuccess {
		t.Fatalf("cosmetic rules must not block example.com, got stat=%+v rcode=%d", stat, resp.Rcode)
	}
	if upHits.Load() != 1 {
		t.Fatalf("expected example.com to reach upstream once, got %d", upHits.Load())
	}

	blockedResp, blockedStat, err := srv.Exchange(ctx, newAQuery("ads.example.com"))
	if err != nil {
		t.Fatalf("Exchange(ads.example.com): %v", err)
	}
	if !blockedStat.Blocked || blockedResp.Rcode != mdns.RcodeNameError {
		t.Fatalf("expected ads.example.com to be blocked, got stat=%+v rcode=%d", blockedStat, blockedResp.Rcode)
	}
}

func TestEncryptedDNSOutranksFasterPlaintextUDP(t *testing.T) {
	// Fast plaintext UDP server (~0ms) vs slower DoH HTTPS server (~40ms).
	udpAddr, udpHits := startMockUDPUpstream(t, 0, "198.51.100.1", 60)

	var dohHits atomic.Int64
	dohSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dohHits.Add(1)
		time.Sleep(40 * time.Millisecond)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var req mdns.Msg
		if err := req.Unpack(body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp := new(mdns.Msg)
		resp.SetReply(&req)
		if len(req.Question) > 0 {
			rr, err := mdns.NewRR(fmt.Sprintf("%s 60 IN A 192.0.2.55", req.Question[0].Name))
			if err == nil {
				resp.Answer = append(resp.Answer, rr)
			}
		}
		wire, err := resp.Pack()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(wire)
	}))
	defer dohSrv.Close()

	certPool := x509.NewCertPool()
	certPool.AddCert(dohSrv.Certificate())

	srv, err := NewServer(config.DNSConfig{
		Mode: "auto",
		Upstreams: []string{
			"udp://" + udpAddr,
			dohSrv.URL + "/dns-query",
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.SetRootCAs(certPool)

	// Measure UDP once so its EWMA RTT (~0.1ms) is vastly faster than DoH (~40ms).
	now := time.Now()
	srv.pool.upstreams[0].recordSuccess(100*time.Microsecond, now)
	srv.pool.upstreams[1].recordSuccess(40*time.Millisecond, now)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for i := 0; i < 4; i++ {
		dom := fmt.Sprintf("tier-%d.example.com", i)
		resp, stat, err := srv.Exchange(ctx, newAQuery(dom))
		if err != nil {
			t.Fatalf("Exchange(%s): %v", dom, err)
		}
		if resp.Rcode != mdns.RcodeSuccess || !strings.HasPrefix(stat.Upstream, "https://") {
			t.Fatalf("expected encrypted DoH upstream to outrank faster plaintext UDP, got stat=%+v", stat)
		}
	}
	if udpHits.Load() != 0 || dohHits.Load() != 4 {
		t.Fatalf("expected udpHits=0 dohHits=4, got udp=%d doh=%d", udpHits.Load(), dohHits.Load())
	}
}
