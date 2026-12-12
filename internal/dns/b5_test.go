package dns

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/tetherx/tetherx/internal/config"
)

func TestCachePersistenceRoundTripAndCorruption(t *testing.T) {
	up := startFakeUpstream(t, "192.0.2.7")
	dir := t.TempDir()
	cfg := config.DNSConfig{Mode: "auto", Upstreams: []string{"udp://" + up.addr}}
	srv, err := NewServer(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.EnablePersistence(dir); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, n := range []string{"a.example.", "b.example.", "gone.example."} {
		if _, _, err := srv.Exchange(ctx, newAQuery(n)); err != nil {
			t.Fatal(err)
		}
	}
	age(t, srv, "b.example.", -time.Hour)       // stale but servable
	age(t, srv, "gone.example.", -25*time.Hour) // past the 1-day stale window
	srv.Close()                                 // saves
	hits := up.hits.Load()

	srv2, err := NewServer(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.Close()
	n, err := srv2.EnablePersistence(dir)
	if err != nil || n != 2 {
		t.Fatalf("loaded %d, err %v; want 2", n, err)
	}
	up.down.Store(true)
	srv2.SetOnlineFunc(func() bool { return false })
	resp, stat, err := srv2.Exchange(ctx, newAQuery("a.example."))
	if err != nil || !stat.Cached || stat.Stale || aAddr(t, resp) != "192.0.2.7" {
		t.Fatalf("a: %v %+v", err, stat)
	}
	if ttl := resp.Answer[0].Header().Ttl; ttl > 60 || ttl < 50 {
		t.Fatalf("restored TTL not aged from absolute expiry: %d", ttl)
	}
	if _, stat, err = srv2.Exchange(ctx, newAQuery("b.example.")); err != nil || !stat.Stale {
		t.Fatalf("b should be served stale: %v %+v", err, stat)
	}
	if up.hits.Load() != hits {
		t.Fatalf("restored entries hit upstream")
	}

	// Corruption: flip a byte -> CRC mismatch -> cold cache, no crash.
	path := filepath.Join(dir, CacheFileName)
	data, _ := os.ReadFile(path)
	data[len(data)/2] ^= 0xFF
	_ = os.WriteFile(path, data, 0o600)
	srv3, _ := NewServer(cfg, nil)
	defer srv3.Close()
	if n, err := srv3.EnablePersistence(dir); n != 0 || err == nil {
		t.Fatalf("corrupt file: loaded %d err %v", n, err)
	}
	// Truncated / wrong version / garbage.
	for _, bad := range [][]byte{data[:7], []byte("TXDC\x09\x00\x00\x00\x00\x00\x00\x00\x00"), []byte("garbage")} {
		_ = os.WriteFile(path, bad, 0o600)
		c := newDNSCache(10, time.Hour)
		if n, err := c.load(path, wallNow()); n != 0 || err == nil {
			t.Fatalf("bad file accepted: %d %v", n, err)
		}
	}
	// Disabled by config: no file written.
	dir2 := t.TempDir()
	cfg.DisableCachePersist = true
	srv4, _ := NewServer(cfg, nil)
	_, _ = srv4.EnablePersistence(dir2)
	srv4.Close()
	if _, err := os.Stat(filepath.Join(dir2, CacheFileName)); !os.IsNotExist(err) {
		t.Fatalf("persistence not disabled: %v", err)
	}
}

// skewedUpstream answers after base latency, with a 400 ms tail on a seeded 10% of queries.
func skewedUpstream(t *testing.T, base time.Duration, tailPct int, seed int64) *fakeUpstream {
	f := startFakeUpstream(t, "192.0.2.1")
	f.delay.Store(int64(base))
	if tailPct == 0 {
		return f
	}
	var mu sync.Mutex
	rng := rand.New(rand.NewSource(seed))
	pc, _ := net.ListenPacket("udp", "127.0.0.1:0")
	srv := &mdns.Server{PacketConn: pc, Handler: mdns.HandlerFunc(func(w mdns.ResponseWriter, r *mdns.Msg) {
		f.hits.Add(1)
		mu.Lock()
		d := base
		if rng.Intn(100) < tailPct {
			d = 400 * time.Millisecond
		}
		mu.Unlock()
		time.Sleep(d)
		resp := new(mdns.Msg)
		resp.SetReply(r)
		rr, _ := mdns.NewRR(fmt.Sprintf("%s 60 IN A 192.0.2.1", r.Question[0].Name))
		resp.Answer = append(resp.Answer, rr)
		_ = w.WriteMsg(resp)
	})}
	ready := make(chan struct{})
	srv.NotifyStartedFunc = func() { close(ready) }
	go func() { _ = srv.ActivateAndServe() }()
	<-ready
	t.Cleanup(func() { _ = srv.Shutdown() })
	f.addr = pc.LocalAddr().String()
	return f
}

func measure(t *testing.T, hedge bool, n int) (p50, p95 time.Duration) {
	fast := skewedUpstream(t, 30*time.Millisecond, 10, 42)
	slow := skewedUpstream(t, 120*time.Millisecond, 0, 0)
	srv, err := NewServer(config.DNSConfig{Mode: "auto", DisableHedging: !hedge,
		Upstreams: []string{"udp://" + fast.addr, "udp://" + slow.addr}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	// Warm EWMAs as a running daemon would have them.
	srv.pool.upstreams[0].recordSuccess(30*time.Millisecond, time.Now())
	srv.pool.upstreams[1].recordSuccess(120*time.Millisecond, time.Now())
	var lat []time.Duration
	for i := 0; i < n; i++ {
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _, err := srv.Exchange(ctx, newAQuery(fmt.Sprintf("q%d.example.", i)))
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		lat = append(lat, time.Since(start))
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	return lat[n/2], lat[n*95/100]
}

func TestHedgingCutsTailLatency(t *testing.T) {
	if testing.Short() {
		t.Skip("latency measurement")
	}
	const n = 100
	b50, b95 := measure(t, false, n)
	h50, h95 := measure(t, true, n)
	t.Logf("skewed fake (fast 30ms, 10%% 400ms tail; runner-up 120ms), n=%d: no-hedge p50=%v p95=%v | hedge p50=%v p95=%v", n, b50, b95, h50, h95)
	if h95 >= 380*time.Millisecond {
		t.Fatalf("hedged p95 %v not below the 400ms tail", h95)
	}
	if h50 > 100*time.Millisecond {
		t.Fatalf("hedged p50 %v: fast upstream not preferred", h50)
	}
}

func TestHedgeFirstAnswerWinsAndBounded(t *testing.T) {
	stalled := startFakeUpstream(t, "192.0.2.1")
	good := startFakeUpstream(t, "192.0.2.2")
	srv := newTestServer(t, stalled, good)
	// Teach EWMAs: stalled is best (5ms), good 50ms.
	srv.pool.upstreams[0].recordSuccess(5*time.Millisecond, time.Now())
	srv.pool.upstreams[1].recordSuccess(50*time.Millisecond, time.Now())
	stalled.delay.Store(int64(2 * time.Second))
	start := time.Now()
	resp, stat, err := srv.Exchange(context.Background(), newAQuery("h.example."))
	if err != nil || aAddr(t, resp) != "192.0.2.2" || stat.Upstream != "udp://"+good.addr {
		t.Fatalf("%v %+v", err, stat)
	}
	if el := time.Since(start); el > 400*time.Millisecond {
		t.Fatalf("hedge too slow: %v", el)
	}
	if ewma := srv.Stats().Upstreams[0].EWMAMs; ewma <= 5 {
		t.Fatalf("loser not penalized: %v", ewma)
	}
	if srv.pool.hedges.Load() > maxHedgesInFlight {
		t.Fatal("hedge bound exceeded")
	}
	if d := hedgeDelay(srv.pool.upstreams[1]); d < hedgeMinDelay || d > hedgeMaxDelay {
		t.Fatalf("delay %v", d)
	}
}

func TestDoTConnectionReuseAndPipelining(t *testing.T) {
	ts := httptest.NewTLSServer(http.NotFoundHandler())
	defer ts.Close()
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: ts.TLS.Certificates, MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var accepts atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			go func(c net.Conn) { // pipelined server: answers out of order, concurrently
				defer c.Close()
				var wmu sync.Mutex
				for {
					var lb [2]byte
					if _, err := io.ReadFull(c, lb[:]); err != nil {
						return
					}
					p := make([]byte, binary.BigEndian.Uint16(lb[:]))
					if _, err := io.ReadFull(c, p); err != nil {
						return
					}
					go func() {
						req := new(mdns.Msg)
						if req.Unpack(p) != nil {
							return
						}
						time.Sleep(time.Duration(rand.Intn(20)) * time.Millisecond)
						resp := new(mdns.Msg)
						resp.SetReply(req)
						rr, _ := mdns.NewRR(fmt.Sprintf("%s 60 IN A 192.0.2.20", req.Question[0].Name))
						resp.Answer = append(resp.Answer, rr)
						w, _ := resp.Pack()
						out := binary.BigEndian.AppendUint16(nil, uint16(len(w)))
						wmu.Lock()
						_, _ = c.Write(append(out, w...))
						wmu.Unlock()
					}()
				}
			}(c)
		}
	}()
	srv, err := NewServer(config.DNSConfig{Mode: "auto", Upstreams: []string{"tls://" + ln.Addr().String()}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.SetRootCAs(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("p%d.example.", i)
			resp, _, err := srv.Exchange(ctx, newAQuery(name))
			if err != nil || resp.Question[0].Name != name {
				t.Errorf("%s: %v", name, err)
			}
		}(i)
	}
	wg.Wait()
	if a := accepts.Load(); a != 1 {
		t.Fatalf("expected 1 reused DoT connection, got %d", a)
	}
	srv.CloseIdleConnections() // session change drops the warm conn
	if _, _, err := srv.Exchange(ctx, newAQuery("after.example.")); err != nil {
		t.Fatal(err)
	}
	if a := accepts.Load(); a != 2 {
		t.Fatalf("expected redial after session change, got %d accepts", a)
	}
}
