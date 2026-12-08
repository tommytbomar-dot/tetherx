// Package dns implements TetherX's embedded DNS forwarder with UDP, TCP, DoT,
// and DoH upstreams, EWMA latency-ranked upstream pools, TTL caching, and domain blocklists.
package dns

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	mdns "github.com/miekg/dns"
)

const (
	defaultUpstreamTimeout = 10 * time.Second
	ewmaAlpha              = 0.3
	maxCooldown            = 30 * time.Second
	baseCooldown           = 2 * time.Second
)

var (
	// ErrNoUpstreams indicates no DNS upstreams are configured for the selected mode.
	ErrNoUpstreams = errors.New("dns: no upstreams configured")

	udpBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, mdns.MaxMsgSize)
			return &b
		},
	}
)

// DialFunc establishes a network connection for DNS upstream requests.
// If nil, a standard net.Dialer is used.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

type upstreamClient struct {
	raw        string
	scheme     string
	addr       string
	serverName string
	endpoint   string
	index      int
	dial       DialFunc

	mu            sync.Mutex
	ewmaRTT       time.Duration
	samples       uint64
	failures      uint64
	lastSuccess   time.Time
	cooldownUntil time.Time
	rootCAs       *x509.CertPool
	httpClient    *http.Client
}

func parseUpstream(raw string, index int, dial DialFunc) (*upstreamClient, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("dns: empty upstream entry")
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "udp://" + trimmed
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("dns: parse upstream %q: %w", raw, err)
	}

	if dial == nil {
		d := &net.Dialer{Timeout: defaultUpstreamTimeout}
		dial = d.DialContext
	}

	scheme := strings.ToLower(u.Scheme)
	client := &upstreamClient{
		raw:    raw,
		scheme: scheme,
		index:  index,
		dial:   dial,
	}

	switch scheme {
	case "udp", "tcp":
		host := u.Hostname()
		if host == "" {
			return nil, fmt.Errorf("dns: upstream %q missing host", raw)
		}
		port := u.Port()
		if port == "" {
			port = "53"
		}
		client.addr = net.JoinHostPort(host, port)
	case "tls":
		host := u.Hostname()
		if host == "" {
			return nil, fmt.Errorf("dns: DoT upstream %q missing host", raw)
		}
		port := u.Port()
		if port == "" {
			port = "853"
		}
		client.addr = net.JoinHostPort(host, port)
		client.serverName = host
	case "https":
		if u.Host == "" {
			return nil, fmt.Errorf("dns: DoH upstream %q missing host", raw)
		}
		if u.Path == "" {
			u.Path = "/dns-query"
		}
		client.endpoint = u.String()
	default:
		return nil, fmt.Errorf("dns: unsupported upstream scheme %q in %q", u.Scheme, raw)
	}

	return client, nil
}

func (u *upstreamClient) setRootCAs(pool *x509.CertPool) {
	u.mu.Lock()
	u.rootCAs = pool
	client := u.httpClient
	u.httpClient = nil
	u.mu.Unlock()
	if client != nil {
		client.CloseIdleConnections()
	}
}

func (u *upstreamClient) closeIdleConnections() {
	u.mu.Lock()
	client := u.httpClient
	u.failures = 0
	u.cooldownUntil = time.Time{}
	u.mu.Unlock()
	if client != nil {
		client.CloseIdleConnections()
	}
}

func (u *upstreamClient) getRootCAs() *x509.CertPool {
	u.mu.Lock()
	pool := u.rootCAs
	u.mu.Unlock()
	return pool
}

func (u *upstreamClient) getHTTPClient() *http.Client {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.httpClient != nil {
		return u.httpClient
	}
	transport := &http.Transport{
		DialContext: u.dial,
		TLSClientConfig: &tls.Config{
			RootCAs:    u.rootCAs,
			MinVersion: tls.VersionTLS12,
		},
		ForceAttemptHTTP2: true,
		MaxIdleConns:      16,
		IdleConnTimeout:   60 * time.Second,
	}
	u.httpClient = &http.Client{
		Transport: transport,
	}
	return u.httpClient
}

func (u *upstreamClient) exchange(ctx context.Context, req *mdns.Msg) (*mdns.Msg, time.Duration, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultUpstreamTimeout)
		defer cancel()
	}

	start := time.Now()
	var (
		resp *mdns.Msg
		err  error
	)

	switch u.scheme {
	case "udp":
		resp, err = u.exchangeUDP(ctx, req)
	case "tcp":
		resp, err = u.exchangeTCP(ctx, req)
	case "tls":
		resp, err = u.exchangeDoT(ctx, req)
	case "https":
		resp, err = u.exchangeDoH(ctx, req)
	default:
		return nil, 0, fmt.Errorf("dns: unsupported scheme %q", u.scheme)
	}
	rtt := time.Since(start)
	if err != nil {
		return nil, rtt, err
	}
	return resp, rtt, nil
}

func (u *upstreamClient) exchangeUDP(ctx context.Context, req *mdns.Msg) (*mdns.Msg, error) {
	wire, err := req.Pack()
	if err != nil {
		return nil, fmt.Errorf("dns: pack udp query: %w", err)
	}

	conn, err := u.dial(ctx, "udp", u.addr)
	if err != nil {
		return nil, fmt.Errorf("dns: dial udp %s: %w", u.addr, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() {
		stop()
		_ = conn.Close()
	}()

	if _, err := conn.Write(wire); err != nil {
		return nil, fmt.Errorf("dns: write udp %s: %w", u.addr, err)
	}

	bufPtr := udpBufPool.Get().(*[]byte)
	buf := *bufPtr
	defer udpBufPool.Put(bufPtr)

	for attempt := 0; attempt < 4; attempt++ {
		n, err := conn.Read(buf)
		if err != nil {
			return nil, fmt.Errorf("dns: read udp %s: %w", u.addr, err)
		}
		resp := new(mdns.Msg)
		if err := resp.Unpack(buf[:n]); err != nil {
			return nil, fmt.Errorf("dns: unpack udp %s: %w", u.addr, err)
		}
		if resp.Id == req.Id {
			return resp, nil
		}
	}
	return nil, fmt.Errorf("dns: mismatched response id from %s", u.addr)
}

func (u *upstreamClient) exchangeTCP(ctx context.Context, req *mdns.Msg) (*mdns.Msg, error) {
	conn, err := u.dial(ctx, "tcp", u.addr)
	if err != nil {
		return nil, fmt.Errorf("dns: dial tcp %s: %w", u.addr, err)
	}
	return exchangeStream(ctx, conn, req, u.addr)
}

func (u *upstreamClient) exchangeDoT(ctx context.Context, req *mdns.Msg) (*mdns.Msg, error) {
	rawConn, err := u.dial(ctx, "tcp", u.addr)
	if err != nil {
		return nil, fmt.Errorf("dns: dial dot %s: %w", u.addr, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = rawConn.Close() })

	tlsCfg := &tls.Config{
		ServerName: u.serverName,
		RootCAs:    u.getRootCAs(),
		MinVersion: tls.VersionTLS13,
	}
	tlsConn := tls.Client(rawConn, tlsCfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		stop()
		_ = rawConn.Close()
		return nil, fmt.Errorf("dns: dot handshake %s: %w", u.addr, err)
	}
	stop()
	return exchangeStream(ctx, tlsConn, req, u.addr)
}

func exchangeStream(ctx context.Context, conn net.Conn, req *mdns.Msg, addr string) (*mdns.Msg, error) {
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() {
		stop()
		_ = conn.Close()
	}()

	wire, err := req.Pack()
	if err != nil {
		return nil, fmt.Errorf("dns: pack stream query: %w", err)
	}
	if len(wire) > mdns.MaxMsgSize {
		return nil, fmt.Errorf("dns: message too large (%d bytes)", len(wire))
	}

	frame := make([]byte, 2+len(wire))
	binary.BigEndian.PutUint16(frame[:2], uint16(len(wire)))
	copy(frame[2:], wire)
	if _, err := conn.Write(frame); err != nil {
		return nil, fmt.Errorf("dns: write stream %s: %w", addr, err)
	}

	var lenBuf [2]byte
	if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
		return nil, fmt.Errorf("dns: read stream length %s: %w", addr, err)
	}
	respLen := int(binary.BigEndian.Uint16(lenBuf[:]))
	if respLen == 0 {
		return nil, fmt.Errorf("dns: empty stream response from %s", addr)
	}
	payload := make([]byte, respLen)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return nil, fmt.Errorf("dns: read stream payload %s: %w", addr, err)
	}

	resp := new(mdns.Msg)
	if err := resp.Unpack(payload); err != nil {
		return nil, fmt.Errorf("dns: unpack stream response %s: %w", addr, err)
	}
	if resp.Id != req.Id {
		return nil, fmt.Errorf("dns: mismatched stream response id from %s", addr)
	}
	return resp, nil
}

func (u *upstreamClient) exchangeDoH(ctx context.Context, req *mdns.Msg) (*mdns.Msg, error) {
	dohReq := *req
	dohReq.Id = 0
	wire, err := dohReq.Pack()
	if err != nil {
		return nil, fmt.Errorf("dns: pack doh query: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u.endpoint, bytes.NewReader(wire))
	if err != nil {
		return nil, fmt.Errorf("dns: build doh request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/dns-message")
	httpReq.Header.Set("Accept", "application/dns-message")

	httpResp, err := u.getHTTPClient().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("dns: doh request %s: %w", u.endpoint, err)
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("dns: doh %s returned HTTP %d", u.endpoint, httpResp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(httpResp.Body, mdns.MaxMsgSize+1))
	if err != nil {
		return nil, fmt.Errorf("dns: read doh body %s: %w", u.endpoint, err)
	}
	if len(body) > mdns.MaxMsgSize {
		return nil, fmt.Errorf("dns: doh response too large from %s", u.endpoint)
	}

	resp := new(mdns.Msg)
	if err := resp.Unpack(body); err != nil {
		return nil, fmt.Errorf("dns: unpack doh response %s: %w", u.endpoint, err)
	}
	resp.Id = req.Id
	return resp, nil
}

func (u *upstreamClient) recordSuccess(rtt time.Duration, now time.Time) {
	if rtt < time.Microsecond {
		rtt = time.Microsecond
	}
	u.mu.Lock()
	if u.samples == 0 {
		u.ewmaRTT = rtt
	} else {
		u.ewmaRTT = time.Duration(ewmaAlpha*float64(rtt) + (1-ewmaAlpha)*float64(u.ewmaRTT))
	}
	u.samples++
	u.failures = 0
	u.lastSuccess = now
	u.cooldownUntil = time.Time{}
	u.mu.Unlock()
}

func (u *upstreamClient) recordFailure(now time.Time) {
	u.mu.Lock()
	u.failures++
	backoff := min(time.Duration(u.failures)*baseCooldown, maxCooldown)
	u.cooldownUntil = now.Add(backoff)
	u.mu.Unlock()
}

type upstreamSnapshot struct {
	client        *upstreamClient
	samples       uint64
	ewmaRTT       time.Duration
	cooldownUntil time.Time
	index         int
}

func (u *upstreamClient) isEncrypted() bool {
	return u.scheme == "https" || u.scheme == "tls"
}

func (u *upstreamClient) snapshot() upstreamSnapshot {
	u.mu.Lock()
	snap := upstreamSnapshot{
		client:        u,
		samples:       u.samples,
		ewmaRTT:       u.ewmaRTT,
		cooldownUntil: u.cooldownUntil,
		index:         u.index,
	}
	u.mu.Unlock()
	return snap
}

type upstreamPool struct {
	upstreams []*upstreamClient
}

func newUpstreamPool(rawUpstreams []string, mode string, dial DialFunc) (*upstreamPool, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	var wantScheme string
	switch mode {
	case "", "auto":
	case "doh", "https":
		wantScheme = "https"
	case "dot", "tls":
		wantScheme = "tls"
	case "udp":
		wantScheme = "udp"
	case "tcp":
		wantScheme = "tcp"
	default:
		return nil, fmt.Errorf("dns: unsupported mode %q", mode)
	}

	var clients []*upstreamClient
	for _, raw := range rawUpstreams {
		c, err := parseUpstream(raw, len(clients), dial)
		if err != nil {
			return nil, err
		}
		if wantScheme != "" && c.scheme != wantScheme {
			continue
		}
		c.index = len(clients)
		clients = append(clients, c)
	}
	if wantScheme != "" && len(rawUpstreams) > 0 && len(clients) == 0 {
		return nil, fmt.Errorf("dns: no upstreams match mode %q", mode)
	}

	return &upstreamPool{upstreams: clients}, nil
}

func (p *upstreamPool) setRootCAs(pool *x509.CertPool) {
	for _, u := range p.upstreams {
		u.setRootCAs(pool)
	}
}

func (p *upstreamPool) closeIdleConnections() {
	for _, u := range p.upstreams {
		u.closeIdleConnections()
	}
}

func (p *upstreamPool) ordered(now time.Time) []*upstreamClient {
	snaps := make([]upstreamSnapshot, len(p.upstreams))
	for i, u := range p.upstreams {
		snaps[i] = u.snapshot()
	}
	sort.SliceStable(snaps, func(i, j int) bool {
		a, b := snaps[i], snaps[j]
		aCool := !a.cooldownUntil.IsZero() && now.Before(a.cooldownUntil)
		bCool := !b.cooldownUntil.IsZero() && now.Before(b.cooldownUntil)
		if aCool != bCool {
			return !aCool
		}
		aEnc := a.client.isEncrypted()
		bEnc := b.client.isEncrypted()
		if aEnc != bEnc {
			return aEnc
		}
		if aCool && bCool && !a.cooldownUntil.Equal(b.cooldownUntil) {
			return a.cooldownUntil.Before(b.cooldownUntil)
		}
		if (a.samples == 0) != (b.samples == 0) {
			return a.samples == 0
		}
		if a.samples > 0 && b.samples > 0 && a.ewmaRTT != b.ewmaRTT {
			return a.ewmaRTT < b.ewmaRTT
		}
		return a.index < b.index
	})

	out := make([]*upstreamClient, len(snaps))
	for i, s := range snaps {
		out[i] = s.client
	}
	return out
}

func (p *upstreamPool) exchange(ctx context.Context, req *mdns.Msg) (*mdns.Msg, string, time.Duration, error) {
	if len(p.upstreams) == 0 {
		return nil, "", 0, ErrNoUpstreams
	}

	candidates := p.ordered(time.Now())
	var (
		lastErr  error
		lastResp *mdns.Msg
		lastUp   string
		lastRTT  time.Duration
	)
	for i, u := range candidates {
		if err := ctx.Err(); err != nil {
			if lastErr == nil {
				lastErr = err
			}
			break
		}
		attemptCtx, cancel := withAttemptBudget(ctx, len(candidates)-i)
		resp, rtt, err := u.exchange(attemptCtx, req)
		cancel()
		now := time.Now()
		if err != nil {
			u.recordFailure(now)
			lastErr = err
			continue
		}
		if resp.Rcode == mdns.RcodeServerFailure || resp.Rcode == mdns.RcodeRefused {
			u.recordFailure(now)
			lastResp = resp
			lastUp = u.raw
			lastRTT = rtt
			continue
		}
		u.recordSuccess(rtt, now)
		return resp, u.raw, rtt, nil
	}
	if lastResp != nil {
		return lastResp, lastUp, lastRTT, nil
	}
	if lastErr != nil {
		return nil, "", 0, lastErr
	}
	return nil, "", 0, ErrNoUpstreams
}

func withAttemptBudget(ctx context.Context, remaining int) (context.Context, context.CancelFunc) {
	if remaining <= 1 {
		if _, ok := ctx.Deadline(); ok {
			return ctx, func() {}
		}
		return context.WithTimeout(ctx, defaultUpstreamTimeout)
	}
	if dl, ok := ctx.Deadline(); ok {
		remTime := time.Until(dl)
		if remTime <= 0 {
			return context.WithDeadline(ctx, dl)
		}
		budget := remTime / time.Duration(remaining)
		if budget < time.Millisecond {
			budget = remTime
		}
		return context.WithTimeout(ctx, budget)
	}
	return context.WithTimeout(ctx, defaultUpstreamTimeout/time.Duration(remaining))
}
