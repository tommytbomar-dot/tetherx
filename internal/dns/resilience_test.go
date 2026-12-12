package dns

import (
	"context"
	"fmt"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/tetherx/tetherx/internal/config"
)

// fakeUpstream is a UDP DNS server whose latency, failure and answer can change at runtime.
type fakeUpstream struct {
	addr  string
	hits  atomic.Int64
	delay atomic.Int64 // nanoseconds
	down  atomic.Bool  // drop queries (blackhole)
	ip    atomic.Value // string
}

func startFakeUpstream(t *testing.T, ip string) *fakeUpstream {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &fakeUpstream{addr: pc.LocalAddr().String()}
	f.ip.Store(ip)
	srv := &mdns.Server{PacketConn: pc, Handler: mdns.HandlerFunc(func(w mdns.ResponseWriter, r *mdns.Msg) {
		f.hits.Add(1)
		if f.down.Load() {
			return
		}
		if d := time.Duration(f.delay.Load()); d > 0 {
			time.Sleep(d)
		}
		resp := new(mdns.Msg)
		resp.SetReply(r)
		if r.Question[0].Qtype == mdns.TypeA {
			rr, _ := mdns.NewRR(fmt.Sprintf("%s 60 IN A %s", r.Question[0].Name, f.ip.Load().(string)))
			resp.Answer = append(resp.Answer, rr)
		}
		_ = w.WriteMsg(resp)
	})}
	ready := make(chan struct{})
	srv.NotifyStartedFunc = func() { close(ready) }
	go func() { _ = srv.ActivateAndServe() }()
	<-ready
	t.Cleanup(func() { _ = srv.Shutdown() })
	return f
}

func newTestServer(t *testing.T, upstreams ...*fakeUpstream) *Server {
	t.Helper()
	var ups []string
	for _, u := range upstreams {
		ups = append(ups, "udp://"+u.addr)
	}
	srv, err := NewServer(config.DNSConfig{Mode: "auto", Upstreams: ups}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(srv.Close)
	return srv
}

// age moves a cached entry's expiry so tests need not sleep through TTLs.
func age(t *testing.T, srv *Server, name string, expiresIn time.Duration) {
	t.Helper()
	key := keyFor(newAQuery(name))
	srv.cache.mu.Lock()
	defer srv.cache.mu.Unlock()
	elem, ok := srv.cache.items[key]
	if !ok {
		t.Fatalf("%s not cached", name)
	}
	elem.Value.(*cacheEntry).expiresAt = wallNow().Add(expiresIn)
}

func aAddr(t *testing.T, m *mdns.Msg) string {
	t.Helper()
	if m == nil || len(m.Answer) == 0 {
		t.Fatalf("no answer: %v", m)
	}
	return m.Answer[0].(*mdns.A).A.String()
}

func TestServeStaleWhenUpstreamDown(t *testing.T) {
	up := startFakeUpstream(t, "192.0.2.1")
	srv := newTestServer(t, up)
	ctx := context.Background()
	if _, _, err := srv.Exchange(ctx, newAQuery("stale.example.com")); err != nil {
		t.Fatalf("prime: %v", err)
	}
	age(t, srv, "stale.example.com", -time.Minute)
	up.down.Store(true)

	// First stale query waits at most the client timeout, then answers stale.
	start := time.Now()
	resp, stat, err := srv.Exchange(ctx, newAQuery("stale.example.com"))
	if err != nil || !stat.Stale || aAddr(t, resp) != "192.0.2.1" {
		t.Fatalf("want stale answer, got resp=%v stat=%+v err=%v", resp, stat, err)
	}
	if el := time.Since(start); el > defaultStaleClientTimeout+300*time.Millisecond {
		t.Fatalf("stale answer took %v", el)
	}
	if ttl := resp.Answer[0].Header().Ttl; ttl != staleAnswerTTL {
		t.Fatalf("stale TTL = %d, want %d", ttl, staleAnswerTTL)
	}

	// Once the refresh has failed, upstreams count as down: stale is answered at once.
	deadline := time.Now().Add(4 * time.Second)
	for !srv.upstreamsDown() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !srv.upstreamsDown() {
		t.Fatal("pool not marked down after failed refresh")
	}
	start = time.Now()
	_, stat, err = srv.Exchange(ctx, newAQuery("stale.example.com"))
	if err != nil || !stat.Stale || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("want instant stale while down, stat=%+v err=%v took=%v", stat, err, time.Since(start))
	}

	// Offline hook: answered immediately without waiting.
	srv.CloseIdleConnections() // session change clears the down state
	srv.SetOnlineFunc(func() bool { return false })
	start = time.Now()
	_, stat, _ = srv.Exchange(ctx, newAQuery("stale.example.com"))
	if !stat.Stale || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("offline: want instant stale, stat=%+v took %v", stat, time.Since(start))
	}
	srv.SetOnlineFunc(nil)

	// Upstream recovers: the refresh replaces the stale entry.
	up.down.Store(false)
	up.ip.Store("192.0.2.2")
	srv.CloseIdleConnections()
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		resp, stat, err = srv.Exchange(ctx, newAQuery("stale.example.com"))
		if err == nil && !stat.Stale && aAddr(t, resp) == "192.0.2.2" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if stat.Stale || aAddr(t, resp) != "192.0.2.2" {
		t.Fatalf("stale entry not refreshed after recovery: %+v", stat)
	}
	if s := srv.Stats(); s.StaleServed < 3 || s.HitRatio <= 0 {
		t.Fatalf("stats not counting stale answers: %+v", s)
	}
}

func TestServeStaleWhenUpstreamSlowThenRefreshes(t *testing.T) {
	up := startFakeUpstream(t, "192.0.2.1")
	srv := newTestServer(t, up)
	ctx := context.Background()
	if _, _, err := srv.Exchange(ctx, newAQuery("slow.example.com")); err != nil {
		t.Fatalf("prime: %v", err)
	}
	age(t, srv, "slow.example.com", -time.Second)
	up.delay.Store(int64(1500 * time.Millisecond))
	up.ip.Store("192.0.2.9")

	start := time.Now()
	resp, stat, err := srv.Exchange(ctx, newAQuery("slow.example.com"))
	el := time.Since(start)
	if err != nil || !stat.Stale || aAddr(t, resp) != "192.0.2.1" {
		t.Fatalf("want stale, got stat=%+v err=%v", stat, err)
	}
	if el < defaultStaleClientTimeout-50*time.Millisecond || el > defaultStaleClientTimeout+400*time.Millisecond {
		t.Fatalf("stale answer after %v, want ~%v", el, defaultStaleClientTimeout)
	}
	// The refresh keeps running in the background and lands in the cache.
	time.Sleep(1200 * time.Millisecond)
	resp, stat, err = srv.Exchange(ctx, newAQuery("slow.example.com"))
	if err != nil || !stat.Cached || stat.Stale || aAddr(t, resp) != "192.0.2.9" {
		t.Fatalf("background refresh missing: stat=%+v err=%v", stat, err)
	}
	if up.hits.Load() != 2 {
		t.Fatalf("upstream hits = %d, want 2", up.hits.Load())
	}
}

func TestStaleRefreshFastUpstreamReturnsFresh(t *testing.T) {
	up := startFakeUpstream(t, "192.0.2.1")
	srv := newTestServer(t, up)
	ctx := context.Background()
	_, _, _ = srv.Exchange(ctx, newAQuery("fresh.example.com"))
	age(t, srv, "fresh.example.com", -time.Second)
	up.ip.Store("192.0.2.3")
	resp, stat, err := srv.Exchange(ctx, newAQuery("fresh.example.com"))
	if err != nil || stat.Stale || stat.Cached || aAddr(t, resp) != "192.0.2.3" {
		t.Fatalf("want fresh upstream answer, got stat=%+v err=%v", stat, err)
	}
}

func TestPrefetchBeforeExpiry(t *testing.T) {
	up := startFakeUpstream(t, "192.0.2.1")
	srv := newTestServer(t, up)
	ctx := context.Background()
	_, _, _ = srv.Exchange(ctx, newAQuery("hot.example.com"))
	age(t, srv, "hot.example.com", 3*time.Second) // < 10% of the 60 s TTL left
	up.ip.Store("192.0.2.7")

	_, stat, err := srv.Exchange(ctx, newAQuery("hot.example.com"))
	if err != nil || !stat.Cached {
		t.Fatalf("want cache hit, got %+v err=%v", stat, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, _, _ := srv.Exchange(ctx, newAQuery("hot.example.com"))
		if aAddr(t, resp) == "192.0.2.7" && resp.Answer[0].Header().Ttl > 50 {
			if srv.Stats().Prefetches != 1 || up.hits.Load() != 2 {
				t.Fatalf("prefetches=%d hits=%d", srv.Stats().Prefetches, up.hits.Load())
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("entry was not prefetched")
}

func TestSingleflightCoalescesIdenticalQueries(t *testing.T) {
	up := startFakeUpstream(t, "192.0.2.1")
	up.delay.Store(int64(150 * time.Millisecond))
	srv := newTestServer(t, up)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	var fails atomic.Int64
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			q := newAQuery("dedup.example.com")
			q.Id = uint16(1000 + i)
			resp, _, err := srv.Exchange(ctx, q)
			if err != nil || resp.Id != q.Id || len(resp.Answer) != 1 {
				fails.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if fails.Load() != 0 {
		t.Fatalf("%d coalesced queries failed", fails.Load())
	}
	if h := up.hits.Load(); h != 1 {
		t.Fatalf("upstream hits = %d, want 1", h)
	}
	if c := srv.Stats().Coalesced; c != 19 {
		t.Fatalf("coalesced = %d, want 19", c)
	}
}

func TestCacheKeySeparatesDOBitAndPreservesQuestionCase(t *testing.T) {
	up := startFakeUpstream(t, "192.0.2.1")
	srv := newTestServer(t, up)
	ctx := context.Background()
	_, _, _ = srv.Exchange(ctx, newAQuery("case.example.com"))
	q := newAQuery("CaSe.Example.COM")
	resp, stat, err := srv.Exchange(ctx, q)
	if err != nil || !stat.Cached || resp.Question[0].Name != "CaSe.Example.COM." || resp.IsEdns0() != nil {
		t.Fatalf("bad cached reply: %v stat=%+v", resp, stat)
	}
	do := newAQuery("case.example.com")
	do.SetEdns0(1232, true)
	if _, stat, _ = srv.Exchange(ctx, do); stat.Cached {
		t.Fatal("DO=1 query must not share the DO=0 cache entry")
	}
}

func TestCacheLRUBoundAndStaleExpiry(t *testing.T) {
	c := newDNSCache(3, time.Hour)
	now := wallNow()
	for i := 0; i < 5; i++ {
		m := newAQuery(fmt.Sprintf("n%d.example.com", i))
		rr, _ := mdns.NewRR(fmt.Sprintf("n%d.example.com. 60 IN A 192.0.2.1", i))
		m.Answer = append(m.Answer, rr)
		c.put(keyFor(m), m, now)
	}
	if c.len() != 3 {
		t.Fatalf("cache len %d, want 3", c.len())
	}
	key := keyFor(newAQuery("n4.example.com"))
	if _, st := c.get(key, now.Add(2*time.Minute)); st.state != cacheStale {
		t.Fatalf("want stale within max age, got %v", st.state)
	}
	if _, st := c.get(key, now.Add(2*time.Hour)); st.state != cacheMiss {
		t.Fatalf("want miss beyond max stale age, got %v", st.state)
	}
}

func TestNoGoroutineLeakAfterClose(t *testing.T) {
	before := runtime.NumGoroutine()
	up := startFakeUpstream(t, "192.0.2.1")
	srv, err := NewServer(config.DNSConfig{Upstreams: []string{"udp://" + up.addr}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		name := fmt.Sprintf("leak%d.example.com", i)
		_, _, _ = srv.Exchange(ctx, newAQuery(name))
		age(t, srv, name, -time.Second)
		_, _, _ = srv.Exchange(ctx, newAQuery(name)) // stale -> background refresh
	}
	up.down.Store(true)
	for i := 0; i < 10; i++ {
		name := fmt.Sprintf("leak%d.example.com", i)
		age(t, srv, name, -time.Second)
		_, _, _ = srv.Exchange(ctx, newAQuery(name))
	}
	srv.Close()
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before+4 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before+4 {
		buf := make([]byte, 1<<16)
		t.Fatalf("goroutines %d > %d after Close:\n%s", n, before+4, buf[:runtime.Stack(buf, true)])
	}
}
