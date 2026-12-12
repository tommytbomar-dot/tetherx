package dns

import (
	"context"
	"sync/atomic"
	"time"

	mdns "github.com/miekg/dns"
)

const (
	// defaultStaleMaxAge bounds how long expired answers stay servable (RFC 8767 §5
	// suggests a max stale timer of 1-3 days).
	defaultStaleMaxAge = 24 * time.Hour
	// defaultStaleClientTimeout is how long a query for an expired entry waits on a
	// refresh before the stale answer is returned (RFC 8767 suggests 1.8 s; we are
	// tighter because phone-link outages are the common failure here).
	defaultStaleClientTimeout = 800 * time.Millisecond
	// staleAnswerTTL is the TTL of served stale records (RFC 8767 §4: 30 s).
	staleAnswerTTL = 30
	// minPrefetchTTL: entries with shorter TTLs are not prefetched (Unbound-style
	// prefetch refreshes a hit entry when <10% of its original TTL is left).
	minPrefetchTTL = 10
	// resolveTimeout bounds one coalesced upstream resolution (all upstream attempts).
	resolveTimeout = 5 * time.Second
	// maxBackgroundRefreshes caps concurrent stale refreshes/prefetches.
	maxBackgroundRefreshes = 32
)

// flight is one in-progress upstream resolution shared by every identical query
// (singleflight). It runs on the server's background context, so it finishes and
// fills the cache even after the client that started it has given up.
type flight struct {
	done     chan struct{}
	resp     *mdns.Msg
	upstream string
	err      error
}

type serverCounters struct {
	queries    atomic.Uint64
	hits       atomic.Uint64
	stale      atomic.Uint64
	misses     atomic.Uint64
	coalesced  atomic.Uint64
	prefetches atomic.Uint64
	failures   atomic.Uint64
	// downSince is the unix-nano time the last resolution failed with no success since (0 = up).
	downSince atomic.Int64
}

// Stats summarizes cache and upstream health for status pages.
type Stats struct {
	Queries       uint64          `json:"queries"`
	CacheHits     uint64          `json:"cache_hits"`
	StaleServed   uint64          `json:"stale_served"`
	CacheMisses   uint64          `json:"cache_misses"`
	HitRatio      float64         `json:"hit_ratio"`
	Coalesced     uint64          `json:"coalesced"`
	Prefetches    uint64          `json:"prefetches"`
	Failures      uint64          `json:"failures"`
	CacheEntries  int             `json:"cache_entries"`
	UpstreamsDown bool            `json:"upstreams_down"`
	Upstreams     []UpstreamStats `json:"upstreams"`
}

// UpstreamStats is one upstream's latency EWMA and health.
type UpstreamStats struct {
	Upstream string  `json:"upstream"`
	EWMAMs   float64 `json:"ewma_ms"`
	Samples  uint64  `json:"samples"`
	Failures uint64  `json:"consecutive_failures"`
	Cooldown bool    `json:"cooldown"`
}

// Stats returns cache hit ratio, stale/prefetch counters, and per-upstream EWMA latency.
func (s *Server) Stats() Stats {
	st := Stats{
		Queries:       s.stats.queries.Load(),
		CacheHits:     s.stats.hits.Load(),
		StaleServed:   s.stats.stale.Load(),
		CacheMisses:   s.stats.misses.Load(),
		Coalesced:     s.stats.coalesced.Load(),
		Prefetches:    s.stats.prefetches.Load(),
		Failures:      s.stats.failures.Load(),
		CacheEntries:  s.cache.len(),
		UpstreamsDown: s.upstreamsDown(),
	}
	if st.Queries > 0 {
		st.HitRatio = float64(st.CacheHits+st.StaleServed) / float64(st.Queries)
	}
	now := time.Now()
	for _, u := range s.pool.upstreams {
		u.mu.Lock()
		st.Upstreams = append(st.Upstreams, UpstreamStats{
			Upstream: u.raw,
			EWMAMs:   float64(u.ewmaRTT) / float64(time.Millisecond),
			Samples:  u.samples,
			Failures: u.failures,
			Cooldown: now.Before(u.cooldownUntil),
		})
		u.mu.Unlock()
	}
	return st
}

// upstreamsDown reports whether upstreams are known unreachable: no phone uplink
// (online hook) or the last resolution failed with no success since.
func (s *Server) upstreamsDown() bool {
	if fn := s.online.Load(); fn != nil && !(*fn)() {
		return true
	}
	return s.stats.downSince.Load() != 0
}

// join returns the in-flight resolution for key, starting one if none exists.
// A client deadline shorter than resolveTimeout bounds the flight, so per-upstream
// attempt budgets still split the time that client will actually wait.
func (s *Server) join(key cacheKey, req *mdns.Msg, deadline time.Time) (*flight, bool) {
	s.flightMu.Lock()
	defer s.flightMu.Unlock()
	if f, ok := s.flights[key]; ok {
		return f, true
	}
	f := &flight{done: make(chan struct{})}
	s.flights[key] = f
	s.bgWG.Add(1)
	go s.runFlight(key, req.Copy(), f, deadline, nil)
	return f, false
}

// refreshAsync starts (or joins) a background refresh of key, bounded by bgSem.
// It returns nil when the server is closed or too many refreshes are running.
func (s *Server) refreshAsync(key cacheKey, req *mdns.Msg, prefetch bool) *flight {
	s.flightMu.Lock()
	defer s.flightMu.Unlock()
	if f, ok := s.flights[key]; ok {
		return f
	}
	if s.bgCtx.Err() != nil {
		return nil
	}
	select {
	case s.bgSem <- struct{}{}:
	default:
		return nil
	}
	if prefetch {
		s.stats.prefetches.Add(1)
	}
	f := &flight{done: make(chan struct{})}
	s.flights[key] = f
	s.bgWG.Add(1)
	go s.runFlight(key, req.Copy(), f, time.Time{}, func() { <-s.bgSem })
	return f
}

func (s *Server) runFlight(key cacheKey, req *mdns.Msg, f *flight, deadline time.Time, release func()) {
	defer s.bgWG.Done()
	if release != nil {
		defer release()
	}
	if limit := time.Now().Add(resolveTimeout); deadline.IsZero() || deadline.After(limit) {
		deadline = limit
	}
	ctx, cancel := context.WithDeadline(s.bgCtx, deadline)
	resp, upstream, _, err := s.pool.exchange(ctx, req)
	cancel()
	if err == nil && resp != nil && cacheableRcode(resp.Rcode) {
		s.cache.put(key, resp, wallNow())
		s.stats.downSince.Store(0)
	} else if s.bgCtx.Err() == nil {
		s.stats.downSince.CompareAndSwap(0, time.Now().UnixNano())
	}
	f.resp, f.upstream, f.err = resp, upstream, err

	s.flightMu.Lock()
	delete(s.flights, key)
	s.flightMu.Unlock()
	close(f.done)
}

// shapeResponse makes a cached/shared answer fit req: its ID, its question (keeping
// the client's letter case), and no OPT record unless the client sent EDNS.
func shapeResponse(resp, req *mdns.Msg) {
	resp.Id = req.Id
	resp.Question = append([]mdns.Question(nil), req.Question...)
	if req.IsEdns0() == nil {
		extra := resp.Extra[:0]
		for _, rr := range resp.Extra {
			if _, isOPT := rr.(*mdns.OPT); !isOPT {
				extra = append(extra, rr)
			}
		}
		resp.Extra = extra
	}
}

// setStaleTTL sets every record's TTL to the RFC 8767 stale-answer TTL.
func setStaleTTL(msg *mdns.Msg) {
	for _, sec := range [][]mdns.RR{msg.Answer, msg.Ns, msg.Extra} {
		for _, rr := range sec {
			if _, isOPT := rr.(*mdns.OPT); !isOPT {
				rr.Header().Ttl = staleAnswerTTL
			}
		}
	}
}

// wallNow returns wall-clock time without the monotonic reading: TTLs must keep
// running while the laptop is suspended (Linux CLOCK_MONOTONIC stops in suspend).
func wallNow() time.Time {
	return time.Now().Round(0)
}
