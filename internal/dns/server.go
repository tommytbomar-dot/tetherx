package dns

import (
	"bufio"
	"container/list"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/tetherx/tetherx/internal/config"
)

const (
	recentQueriesCapacity = 200
	defaultCacheCapacity  = 10000
	maxCacheTTLSeconds    = 86400
	maxNegativeTTLSeconds = 3600
)

// QueryStat captures per-query telemetry for the Web UI and CLI logs.
type QueryStat struct {
	Timestamp time.Time     `json:"timestamp"`
	Name      string        `json:"name"`
	Type      string        `json:"type"`
	Upstream  string        `json:"upstream"`
	Rcode     string        `json:"rcode"`
	Latency   time.Duration `json:"latency_ns"`
	LatencyMs float64       `json:"latency_ms"`
	Cached    bool          `json:"cached"`
	Blocked   bool          `json:"blocked"`
	// Stale is true when an expired cache entry was served (RFC 8767) because
	// upstreams were slow or unreachable.
	Stale bool `json:"stale,omitempty"`
}

// Server is an embedded DNS forwarder supporting UDP/TCP, DoT, and DoH upstreams,
// latency-ranked upstream selection, TTL-aware LRU caching, and domain blocklists.
type Server struct {
	pool      *upstreamPool
	cache     *dnsCache
	blocklist *blocklistMatcher
	log       *queryRing

	// Resilience (RFC 8767 serve-stale, Unbound-style prefetch, request coalescing).
	staleMaxAge        time.Duration // 0 disables serve-stale
	staleClientTimeout time.Duration
	prefetch           bool

	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup
	flightMu sync.Mutex
	flights  map[cacheKey]*flight
	bgSem    chan struct{}
	online   atomic.Pointer[func() bool]

	stats serverCounters

	// Cache persistence (persist.go).
	persistOn   bool
	persistPath atomic.Pointer[string]
	savedGen    atomic.Uint64
	closeOnce   sync.Once
}

// NewServer constructs an embedded DNS Server from cfg and an optional dialer.
func NewServer(cfg config.DNSConfig, dialer DialFunc) (*Server, error) {
	pool, err := newUpstreamPool(cfg.Upstreams, cfg.Mode, dialer)
	if err != nil {
		return nil, err
	}
	bl, err := loadBlocklist(cfg.BlocklistPaths)
	if err != nil {
		return nil, err
	}
	capacity := cfg.CacheSize
	if capacity <= 0 {
		capacity = defaultCacheCapacity
	}
	staleMaxAge := defaultStaleMaxAge
	switch {
	case cfg.StaleMaxAgeSeconds < 0:
		staleMaxAge = 0
	case cfg.StaleMaxAgeSeconds > 0:
		staleMaxAge = time.Duration(cfg.StaleMaxAgeSeconds) * time.Second
	}
	staleTimeout := defaultStaleClientTimeout
	if cfg.StaleClientTimeoutMs > 0 {
		staleTimeout = time.Duration(cfg.StaleClientTimeoutMs) * time.Millisecond
	}
	pool.hedge = !cfg.DisableHedging
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Server{
		persistOn:          !cfg.DisableCachePersist,
		pool:               pool,
		cache:              newDNSCache(capacity, staleMaxAge),
		blocklist:          bl,
		log:                &queryRing{},
		staleMaxAge:        staleMaxAge,
		staleClientTimeout: staleTimeout,
		prefetch:           !cfg.DisablePrefetch,
		bgCtx:              bgCtx,
		bgCancel:           bgCancel,
		flights:            make(map[cacheKey]*flight),
		bgSem:              make(chan struct{}, maxBackgroundRefreshes),
	}, nil
}

// SetOnlineFunc installs a hook reporting whether any phone uplink is usable. While it
// returns false, expired cache entries are answered immediately (serve-stale) instead
// of waiting on upstreams that cannot be reached.
func (s *Server) SetOnlineFunc(fn func() bool) {
	if fn == nil {
		s.online.Store(nil)
		return
	}
	s.online.Store(&fn)
}

// Close stops background refreshes, waits for them, saves the cache (when
// persistence is enabled) and closes warm DoT connections.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.bgCancel()
		s.bgWG.Wait()
		_ = s.saveCache()
		for _, u := range s.pool.upstreams {
			u.dropDoT()
		}
	})
}

// SetRootCAs configures custom trusted root CAs for DoH and DoT upstreams
// without disabling certificate verification.
func (s *Server) SetRootCAs(pool *x509.CertPool) {
	s.pool.setRootCAs(pool)
}

// CloseIdleConnections drops every pooled upstream socket (a fresh transport is
// built on next use, so nothing keeps waiting on a dead phone), clears transient
// failure cooldowns and the "upstreams down" state. Call it when the phone session changes.
func (s *Server) CloseIdleConnections() {
	s.pool.closeIdleConnections()
	s.stats.downSince.Store(0)
}

// Exchange resolves a single DNS message against the blocklist, TTL cache, or ranked upstream pool.
func (s *Server) Exchange(ctx context.Context, req *mdns.Msg) (*mdns.Msg, QueryStat, error) {
	if req == nil {
		return nil, QueryStat{}, errors.New("dns: nil request")
	}
	start := time.Now()
	var q mdns.Question
	var qname, qtypeStr string
	if len(req.Question) > 0 {
		q = req.Question[0]
		qname = normalizeDomain(q.Name)
		qtypeStr = qtypeString(q.Qtype)
	}

	if len(req.Question) == 0 {
		resp := new(mdns.Msg)
		resp.SetRcode(req, mdns.RcodeFormatError)
		stat := newQueryStat(start, qname, qtypeStr, "local", rcodeString(resp.Rcode), time.Since(start), false, false)
		s.log.add(stat)
		return resp, stat, nil
	}

	if req.Opcode == mdns.OpcodeQuery && s.blocklist.isBlocked(q.Name) {
		resp := new(mdns.Msg)
		resp.SetRcode(req, mdns.RcodeNameError)
		stat := newQueryStat(start, qname, qtypeStr, "blocklist", rcodeString(resp.Rcode), time.Since(start), false, true)
		s.log.add(stat)
		return resp, stat, nil
	}

	canCache := req.Opcode == mdns.OpcodeQuery && len(req.Question) == 1
	if !canCache {
		resp, upstream, _, err := s.pool.exchange(ctx, req)
		return s.finish(start, qname, qtypeStr, req, resp, upstream, err, false, false)
	}
	s.stats.queries.Add(1)
	key := keyFor(req)
	now := wallNow()
	cached, st := s.cache.get(key, now)
	switch st.state {
	case cacheFresh:
		s.stats.hits.Add(1)
		if s.prefetch && st.origTTL >= minPrefetchTTL && st.remaining*10 <= time.Duration(st.origTTL)*time.Second {
			s.refreshAsync(key, req, true)
		}
		shapeResponse(cached, req)
		stat := newQueryStat(start, qname, qtypeStr, "cache", rcodeString(cached.Rcode), time.Since(start), true, false)
		s.log.add(stat)
		return cached, stat, nil
	case cacheStale:
		f := s.refreshAsync(key, req, false)
		wait := s.staleClientTimeout
		if s.upstreamsDown() || f == nil {
			wait = 0
		}
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-f.done:
				timer.Stop()
				if f.err == nil && cacheableRcode(f.resp.Rcode) {
					resp := f.resp.Copy()
					return s.finish(start, qname, qtypeStr, req, resp, f.upstream, nil, false, true)
				}
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
			}
		}
		s.stats.stale.Add(1)
		setStaleTTL(cached)
		shapeResponse(cached, req)
		stat := newQueryStat(start, qname, qtypeStr, "stale", rcodeString(cached.Rcode), time.Since(start), true, false)
		stat.Stale = true
		s.log.add(stat)
		return cached, stat, nil
	}

	s.stats.misses.Add(1)
	deadline, _ := ctx.Deadline()
	f, joined := s.join(key, req, deadline)
	if joined {
		s.stats.coalesced.Add(1)
	}
	select {
	case <-f.done:
	case <-ctx.Done():
		return s.finish(start, qname, qtypeStr, req, nil, "", ctx.Err(), true, true)
	}
	var resp *mdns.Msg
	if f.resp != nil {
		resp = f.resp.Copy()
	}
	return s.finish(start, qname, qtypeStr, req, resp, f.upstream, f.err, true, true)
}

// finish logs one upstream-answered query and shapes the reply for req.
func (s *Server) finish(start time.Time, qname, qtypeStr string, req, resp *mdns.Msg, upstream string, err error, _ bool, shaped bool) (*mdns.Msg, QueryStat, error) {
	elapsed := time.Since(start)
	if err != nil || resp == nil {
		if err == nil {
			err = ErrNoUpstreams
		}
		s.stats.failures.Add(1)
		stat := newQueryStat(start, qname, qtypeStr, upstream, "SERVFAIL", elapsed, false, false)
		s.log.add(stat)
		return nil, stat, err
	}
	if shaped {
		shapeResponse(resp, req)
	}
	stat := newQueryStat(start, qname, qtypeStr, upstream, rcodeString(resp.Rcode), elapsed, false, false)
	s.log.add(stat)
	return resp, stat, nil
}

// ServePacketConn serves datagram DNS requests on pc until pc is closed or errors.
func (s *Server) ServePacketConn(pc net.PacketConn) error {
	srv := &mdns.Server{
		PacketConn: pc,
		Handler:    s.handler(),
	}
	return srv.ActivateAndServe()
}

// ServeListener serves stream DNS requests on ln until ln is closed or errors.
func (s *Server) ServeListener(ln net.Listener) error {
	srv := &mdns.Server{
		Listener: ln,
		Handler:  s.handler(),
	}
	return srv.ActivateAndServe()
}

// RecentQueries returns up to limit recent query records, ordered newest-first.
// If limit <= 0, all retained records (up to 200) are returned.
func (s *Server) RecentQueries(limit int) []QueryStat {
	return s.log.recent(limit)
}

func (s *Server) handler() mdns.Handler {
	return mdns.HandlerFunc(func(w mdns.ResponseWriter, r *mdns.Msg) {
		ctx, cancel := context.WithTimeout(context.Background(), defaultUpstreamTimeout)
		defer cancel()

		resp, _, err := s.Exchange(ctx, r)
		if err != nil || resp == nil {
			fail := new(mdns.Msg)
			fail.SetRcode(r, mdns.RcodeServerFailure)
			_ = w.WriteMsg(fail)
			return
		}
		_ = w.WriteMsg(resp)
	})
}

func newQueryStat(ts time.Time, name, qtype, upstream, rcode string, latency time.Duration, cached, blocked bool) QueryStat {
	return QueryStat{
		Timestamp: ts,
		Name:      name,
		Type:      qtype,
		Upstream:  upstream,
		Rcode:     rcode,
		Latency:   latency,
		LatencyMs: float64(latency) / float64(time.Millisecond),
		Cached:    cached,
		Blocked:   blocked,
	}
}

func qtypeString(qtype uint16) string {
	if s, ok := mdns.TypeToString[qtype]; ok {
		return s
	}
	return fmt.Sprintf("TYPE%d", qtype)
}

func rcodeString(rcode int) string {
	if s, ok := mdns.RcodeToString[rcode]; ok {
		return s
	}
	return fmt.Sprintf("RCODE%d", rcode)
}

type queryRing struct {
	mu      sync.Mutex
	entries [recentQueriesCapacity]QueryStat
	head    int
	count   int
}

func (r *queryRing) add(stat QueryStat) {
	r.mu.Lock()
	r.entries[r.head] = stat
	r.head = (r.head + 1) % recentQueriesCapacity
	if r.count < recentQueriesCapacity {
		r.count++
	}
	r.mu.Unlock()
}

func (r *queryRing) recent(limit int) []QueryStat {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.count == 0 {
		return nil
	}
	n := r.count
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]QueryStat, n)
	for i := 0; i < n; i++ {
		idx := (r.head - 1 - i + recentQueriesCapacity) % recentQueriesCapacity
		out[i] = r.entries[idx]
	}
	return out
}

type cacheKey struct {
	name   string
	qtype  uint16
	qclass uint16
	do, cd bool
}

func keyFor(req *mdns.Msg) cacheKey {
	q := req.Question[0]
	k := cacheKey{
		name:   lowerFqdn(q.Name),
		qtype:  q.Qtype,
		qclass: q.Qclass,
		cd:     req.CheckingDisabled,
	}
	if opt := req.IsEdns0(); opt != nil {
		k.do = opt.Do()
	}
	return k
}

type cacheEntry struct {
	key       cacheKey
	msg       *mdns.Msg
	storedAt  time.Time
	expiresAt time.Time
	origTTL   uint32
}

type cacheState int

const (
	cacheMiss cacheState = iota
	cacheFresh
	cacheStale
)

type cacheStatus struct {
	state     cacheState
	remaining time.Duration
	origTTL   uint32
}

type dnsCache struct {
	mu          sync.Mutex
	capacity    int
	staleMaxAge time.Duration
	ll          *list.List
	items       map[cacheKey]*list.Element
	gen         atomic.Uint64 // bumped on every insert; lets the saver skip unchanged caches
}

func newDNSCache(capacity int, staleMaxAge time.Duration) *dnsCache {
	return &dnsCache{
		capacity:    capacity,
		staleMaxAge: staleMaxAge,
		ll:          list.New(),
		items:       make(map[cacheKey]*list.Element, min(capacity, 1024)),
	}
}

func (c *dnsCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

// get returns a private copy of the cached answer with TTLs aged to now. Expired
// entries younger than staleMaxAge are returned with state cacheStale.
func (c *dnsCache) get(key cacheKey, now time.Time) (*mdns.Msg, cacheStatus) {
	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.items[key]
	if !ok {
		return nil, cacheStatus{}
	}
	entry := elem.Value.(*cacheEntry)
	if !now.Before(entry.expiresAt) {
		if c.staleMaxAge <= 0 || now.Sub(entry.expiresAt) > c.staleMaxAge {
			c.ll.Remove(elem)
			delete(c.items, key)
			return nil, cacheStatus{}
		}
		c.ll.MoveToFront(elem)
		return entry.msg.Copy(), cacheStatus{state: cacheStale, origTTL: entry.origTTL}
	}
	c.ll.MoveToFront(elem)

	remaining := entry.expiresAt.Sub(now)
	rem := uint32(math.Ceil(remaining.Seconds()))
	if rem < 1 {
		rem = 1
	}
	cp := entry.msg.Copy()
	clampMsgTTL(cp, rem)
	return cp, cacheStatus{state: cacheFresh, remaining: remaining, origTTL: entry.origTTL}
}

func (c *dnsCache) put(key cacheKey, msg *mdns.Msg, now time.Time) {
	if msg == nil || msg.Truncated || !cacheableRcode(msg.Rcode) {
		return
	}
	ttl, ok := responseMinTTL(msg)
	if !ok || ttl == 0 {
		return
	}
	limit := uint32(maxCacheTTLSeconds)
	if msg.Rcode == mdns.RcodeNameError || len(msg.Answer) == 0 {
		limit = maxNegativeTTLSeconds // RFC 2308 §5
	}
	ttl = min(ttl, limit)
	expiresAt := now.Add(time.Duration(ttl) * time.Second)
	stored := msg.Copy()

	c.gen.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()

	if elem, exists := c.items[key]; exists {
		entry := elem.Value.(*cacheEntry)
		entry.msg, entry.storedAt, entry.expiresAt, entry.origTTL = stored, now, expiresAt, ttl
		c.ll.MoveToFront(elem)
		return
	}
	for c.ll.Len() >= c.capacity {
		oldest := c.ll.Back()
		if oldest == nil {
			break
		}
		c.ll.Remove(oldest)
		delete(c.items, oldest.Value.(*cacheEntry).key)
	}
	entry := &cacheEntry{key: key, msg: stored, storedAt: now, expiresAt: expiresAt, origTTL: ttl}
	c.items[key] = c.ll.PushFront(entry)
}

func cacheableRcode(rcode int) bool {
	return rcode == mdns.RcodeSuccess || rcode == mdns.RcodeNameError
}

func responseMinTTL(msg *mdns.Msg) (uint32, bool) {
	var minTTL uint32
	found := false
	inspect := func(rrs []mdns.RR) {
		for _, rr := range rrs {
			if _, isOPT := rr.(*mdns.OPT); isOPT {
				continue
			}
			ttl := rr.Header().Ttl
			if soa, isSOA := rr.(*mdns.SOA); isSOA && soa.Minttl < ttl {
				ttl = soa.Minttl
			}
			if !found || ttl < minTTL {
				minTTL = ttl
				found = true
			}
		}
	}
	inspect(msg.Answer)
	inspect(msg.Ns)
	inspect(msg.Extra)
	return minTTL, found
}

func clampMsgTTL(msg *mdns.Msg, rem uint32) {
	clamp := func(rrs []mdns.RR) {
		for _, rr := range rrs {
			if _, isOPT := rr.(*mdns.OPT); isOPT {
				continue
			}
			if rr.Header().Ttl > rem {
				rr.Header().Ttl = rem
			}
		}
	}
	clamp(msg.Answer)
	clamp(msg.Ns)
	clamp(msg.Extra)
}

type blocklistMatcher struct {
	blocked map[string]struct{}
	allowed map[string]struct{}
}

func loadBlocklist(paths []string) (*blocklistMatcher, error) {
	m := &blocklistMatcher{
		blocked: make(map[string]struct{}),
		allowed: make(map[string]struct{}),
	}
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if err := m.loadFile(p); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (m *blocklistMatcher) loadFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("dns: open blocklist %q: %w", path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		m.parseLine(scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("dns: read blocklist %q: %w", path, err)
	}
	return nil
}

func (m *blocklistMatcher) parseLine(line string) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") || strings.HasPrefix(line, "[") {
		return
	}

	commentIdx := findInlineComment(line)
	cosmeticIdx := findCosmeticMarker(line)
	if cosmeticIdx >= 0 && (commentIdx < 0 || cosmeticIdx < commentIdx) {
		return
	}
	if commentIdx >= 0 {
		line = strings.TrimSpace(line[:commentIdx])
		if line == "" {
			return
		}
	}

	if strings.HasPrefix(line, "@@||") {
		if dom, ok := parseAdGuardDomain(line[4:]); ok {
			m.allowed[dom] = struct{}{}
		}
		return
	}
	if strings.HasPrefix(line, "||") {
		if dom, ok := parseAdGuardDomain(line[2:]); ok {
			m.blocked[dom] = struct{}{}
		}
		return
	}

	fields := strings.Fields(line)
	if len(fields) == 0 {
		return
	}
	if ip := net.ParseIP(fields[0]); ip != nil {
		loopback := ip.IsLoopback() || ip.IsUnspecified()
		for _, host := range fields[1:] {
			dom := normalizeDomain(host)
			if dom == "" || (loopback && isLocalhostAlias(dom)) {
				continue
			}
			m.blocked[dom] = struct{}{}
		}
		return
	}
	if len(fields) == 1 {
		if dom := normalizeDomain(fields[0]); isSimpleDomain(dom) {
			m.blocked[dom] = struct{}{}
		}
	}
}

func findInlineComment(line string) int {
	for i := 1; i < len(line); i++ {
		if line[i] == '#' && (line[i-1] == ' ' || line[i-1] == '\t') {
			return i
		}
	}
	return -1
}

var cosmeticMarkers = []string{"##", "#@#", "#?#", "#@?#", "#$#", "#@$#", "#%#", "#@%#", "$$", "$@$"}

func findCosmeticMarker(line string) int {
	earliest := -1
	for _, marker := range cosmeticMarkers {
		if idx := strings.Index(line, marker); idx >= 0 {
			if earliest < 0 || idx < earliest {
				earliest = idx
			}
		}
	}
	return earliest
}

func parseAdGuardDomain(rest string) (string, bool) {
	if idx := strings.IndexAny(rest, "^$"); idx >= 0 {
		rest = rest[:idx]
	}
	dom := normalizeDomain(rest)
	if !isSimpleDomain(dom) {
		return "", false
	}
	return dom, true
}

func normalizeDomain(s string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
}

func isSimpleDomain(dom string) bool {
	if dom == "" || strings.ContainsAny(dom, "/*?# \t") {
		return false
	}
	return net.ParseIP(dom) == nil
}

func isLocalhostAlias(dom string) bool {
	switch dom {
	case "localhost", "localhost.localdomain", "local", "broadcasthost",
		"ip6-localhost", "ip6-loopback", "ip6-localnet", "ip6-mcastprefix",
		"ip6-allnodes", "ip6-allrouters", "ip6-allhosts":
		return true
	default:
		return false
	}
}

func (m *blocklistMatcher) isBlocked(qname string) bool {
	if len(m.blocked) == 0 {
		return false
	}
	cur := normalizeDomain(qname)
	for cur != "" {
		if _, ok := m.allowed[cur]; ok {
			return false
		}
		if _, ok := m.blocked[cur]; ok {
			return true
		}
		dot := strings.IndexByte(cur, '.')
		if dot < 0 {
			break
		}
		cur = cur[dot+1:]
	}
	return false
}
