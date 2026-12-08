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
	"time"

	mdns "github.com/miekg/dns"

	"github.com/tetherx/tetherx/internal/config"
)

const (
	recentQueriesCapacity = 200
	defaultCacheCapacity  = 4096
	maxCacheTTLSeconds    = 86400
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
}

// Server is an embedded DNS forwarder supporting UDP/TCP, DoT, and DoH upstreams,
// latency-ranked upstream selection, TTL-aware LRU caching, and domain blocklists.
type Server struct {
	pool      *upstreamPool
	cache     *dnsCache
	blocklist *blocklistMatcher
	log       *queryRing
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
	return &Server{
		pool:      pool,
		cache:     newDNSCache(defaultCacheCapacity),
		blocklist: bl,
		log:       &queryRing{},
	}, nil
}

// SetRootCAs configures custom trusted root CAs for DoH and DoT upstreams
// without disabling certificate verification.
func (s *Server) SetRootCAs(pool *x509.CertPool) {
	s.pool.setRootCAs(pool)
}

// CloseIdleConnections drops pooled idle HTTP/2 upstream sockets and clears
// transient failure cooldowns (for example when the active USB phone session changes).
func (s *Server) CloseIdleConnections() {
	s.pool.closeIdleConnections()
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
	var key cacheKey
	if canCache {
		key = cacheKey{
			name:   strings.ToLower(mdns.Fqdn(q.Name)),
			qtype:  q.Qtype,
			qclass: q.Qclass,
		}
		if cached, ok := s.cache.get(key, start); ok {
			cached.Id = req.Id
			stat := newQueryStat(start, qname, qtypeStr, "cache", rcodeString(cached.Rcode), time.Since(start), true, false)
			s.log.add(stat)
			return cached, stat, nil
		}
	}

	resp, upstream, _, err := s.pool.exchange(ctx, req)
	elapsed := time.Since(start)
	if err != nil {
		stat := newQueryStat(start, qname, qtypeStr, upstream, "SERVFAIL", elapsed, false, false)
		s.log.add(stat)
		return nil, stat, err
	}

	if canCache {
		s.cache.put(key, resp, time.Now())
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
}

type cacheEntry struct {
	key       cacheKey
	msg       *mdns.Msg
	expiresAt time.Time
}

type dnsCache struct {
	mu       sync.Mutex
	capacity int
	ll       *list.List
	items    map[cacheKey]*list.Element
}

func newDNSCache(capacity int) *dnsCache {
	return &dnsCache{
		capacity: capacity,
		ll:       list.New(),
		items:    make(map[cacheKey]*list.Element, capacity),
	}
}

func (c *dnsCache) get(key cacheKey, now time.Time) (*mdns.Msg, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.items[key]
	if !ok {
		return nil, false
	}
	entry := elem.Value.(*cacheEntry)
	if !now.Before(entry.expiresAt) {
		c.ll.Remove(elem)
		delete(c.items, key)
		return nil, false
	}
	c.ll.MoveToFront(elem)

	rem := uint32(math.Ceil(entry.expiresAt.Sub(now).Seconds()))
	if rem < 1 {
		rem = 1
	}

	cp := entry.msg.Copy()
	clampMsgTTL(cp, rem)
	return cp, true
}

func (c *dnsCache) put(key cacheKey, msg *mdns.Msg, now time.Time) {
	if msg == nil || msg.Truncated {
		return
	}
	if msg.Rcode != mdns.RcodeSuccess && msg.Rcode != mdns.RcodeNameError {
		return
	}
	ttl, ok := responseMinTTL(msg)
	if !ok || ttl == 0 {
		return
	}
	if ttl > maxCacheTTLSeconds {
		ttl = maxCacheTTLSeconds
	}
	expiresAt := now.Add(time.Duration(ttl) * time.Second)

	c.mu.Lock()
	defer c.mu.Unlock()

	if elem, exists := c.items[key]; exists {
		entry := elem.Value.(*cacheEntry)
		entry.msg = msg.Copy()
		entry.expiresAt = expiresAt
		c.ll.MoveToFront(elem)
		return
	}

	if c.ll.Len() >= c.capacity {
		oldest := c.ll.Back()
		if oldest != nil {
			c.ll.Remove(oldest)
			delete(c.items, oldest.Value.(*cacheEntry).key)
		}
	}

	entry := &cacheEntry{
		key:       key,
		msg:       msg.Copy(),
		expiresAt: expiresAt,
	}
	elem := c.ll.PushFront(entry)
	c.items[key] = elem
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
