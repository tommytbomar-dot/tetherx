// Package proxy implements unprivileged local SOCKS5 (TCP + UDP ASSOCIATE),
// HTTP CONNECT / HTTP fallback proxies, and local TCP port forwarders for TetherX.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/tetherx/tetherx/internal/dns"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/stealth"
)

const (
	defaultDialTimeout = 15 * time.Second
	defaultDNSTimeout  = 8 * time.Second
)

var (
	defaultLANSubnetV4 = netip.MustParsePrefix("10.214.0.0/24")
	defaultLANSubnetV6 = netip.MustParsePrefix("fd7e:7e40::/64")

	errBlocked        = errors.New("proxy: domain blocked by DNS policy")
	errNoSession      = errors.New("proxy: no active Forward Tether session")
	errLANUnreachable = errors.New("proxy: virtual LAN destination not connected")
)

type closeWriter interface {
	CloseWrite() error
}

// targetRouter resolves hostnames via dnsSrv and selects either the matching
// Virtual LAN session (10.214.0.0/24 or fd7e:7e40::/64) or the Forward selector.
type targetRouter struct {
	mu       sync.RWMutex
	selector func() *session.Session
	// fwdDial, when set, opens Internet (non-LAN) connections instead of selector,
	// so the daemon's main proxies follow phone bonding. Per-device proxies leave it nil.
	fwdDial ForwardDialer
	mgr      *session.Manager
	dnsSrv   *dns.Server
	subnetV4   netip.Prefix
	subnetV6   netip.Prefix
	ipv6Mode   string
	maskMu     sync.RWMutex
	maskUA     bool
	overrideUA string
}

func (r *targetRouter) setUserAgentMask(enabled bool, ua string) {
	r.maskMu.Lock()
	r.maskUA = enabled
	r.overrideUA = strings.TrimSpace(ua)
	r.maskMu.Unlock()
}

func (r *targetRouter) effectiveUserAgent(sess *session.Session) string {
	r.maskMu.RLock()
	enabled := r.maskUA
	ua := r.overrideUA
	r.maskMu.RUnlock()
	if !enabled {
		return ""
	}
	if ua != "" {
		return ua
	}
	return sess.PeerUserAgent()
}

func newTargetRouter(selector func() *session.Session, dnsSrv *dns.Server) *targetRouter {
	return &targetRouter{
		selector: selector,
		dnsSrv:   dnsSrv,
		subnetV4: defaultLANSubnetV4,
		subnetV6: defaultLANSubnetV6,
		ipv6Mode: "auto",
	}
}

// ForwardDialer opens a Forward Tether TCP stream to dst and reports which phone carries it.
type ForwardDialer func(ctx context.Context, dst netip.AddrPort, timeout time.Duration) (net.Conn, *session.Session, error)

func (r *targetRouter) setForwardDialer(fn ForwardDialer) {
	r.mu.Lock()
	r.fwdDial = fn
	r.mu.Unlock()
}

func (r *targetRouter) setManager(mgr *session.Manager) {
	r.mu.Lock()
	r.mgr = mgr
	r.mu.Unlock()
}

func (r *targetRouter) setSubnets(v4, v6 netip.Prefix) {
	r.mu.Lock()
	if v4.IsValid() {
		r.subnetV4 = v4
	}
	if v6.IsValid() {
		r.subnetV6 = v6
	}
	r.mu.Unlock()
}

func (r *targetRouter) setIPv6Mode(mode string) {
	r.mu.Lock()
	if mode != "" {
		r.ipv6Mode = mode
	}
	r.mu.Unlock()
}

func (r *targetRouter) snapshot() (selector func() *session.Session, mgr *session.Manager, dnsSrv *dns.Server, v4, v6 netip.Prefix, ipv6Mode string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.selector, r.mgr, r.dnsSrv, r.subnetV4, r.subnetV6, r.ipv6Mode
}

func (r *targetRouter) resolveHost(ctx context.Context, host string) ([]netip.Addr, error) {
	host = strings.TrimSpace(host)
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	if host == "" {
		return nil, errors.New("proxy: empty target host")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip.Unmap()}, nil
	}

	_, _, dnsSrv, _, _, ipv6Mode := r.snapshot()
	allowV6 := ipv6Mode != "v4-only" && ipv6Mode != "off"

	qCtx, cancel := context.WithTimeout(ctx, defaultDNSTimeout)
	defer cancel()

	if dnsSrv == nil {
		network := "ip"
		if !allowV6 {
			network = "ip4"
		}
		ips, err := net.DefaultResolver.LookupNetIP(qCtx, network, host)
		if err != nil {
			return nil, err
		}
		out := make([]netip.Addr, 0, len(ips))
		for _, ip := range ips {
			ip = ip.Unmap()
			if ip.Is6() && !allowV6 {
				continue
			}
			out = append(out, ip)
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("proxy: no addresses resolved for %q", host)
		}
		return out, nil
	}

	ips, blocked, err := queryDNS(qCtx, dnsSrv, host, mdns.TypeA)
	if blocked {
		return nil, errBlocked
	}
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 && allowV6 {
		v6IPs, blocked6, err6 := queryDNS(qCtx, dnsSrv, host, mdns.TypeAAAA)
		if blocked6 {
			return nil, errBlocked
		}
		if err6 != nil {
			return nil, err6
		}
		ips = append(ips, v6IPs...)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("proxy: no addresses resolved for %q", host)
	}
	return ips, nil
}

func queryDNS(ctx context.Context, srv *dns.Server, host string, qtype uint16) ([]netip.Addr, bool, error) {
	req := new(mdns.Msg)
	req.SetQuestion(mdns.Fqdn(host), qtype)
	req.RecursionDesired = true

	resp, stat, err := srv.Exchange(ctx, req)
	if stat.Blocked {
		return nil, true, errBlocked
	}
	if err != nil {
		return nil, false, err
	}
	if resp == nil {
		return nil, false, errors.New("proxy: nil DNS response")
	}

	var ips []netip.Addr
	for _, rr := range resp.Answer {
		switch rec := rr.(type) {
		case *mdns.A:
			if addr, ok := netip.AddrFromSlice(rec.A); ok {
				ips = append(ips, addr.Unmap())
			}
		case *mdns.AAAA:
			if addr, ok := netip.AddrFromSlice(rec.AAAA); ok {
				ips = append(ips, addr.Unmap())
			}
		}
	}
	return ips, false, nil
}

func (r *targetRouter) isLANAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	_, _, _, v4, v6, _ := r.snapshot()
	return (v4.IsValid() && v4.Contains(ip)) || (v6.IsValid() && v6.Contains(ip))
}

func (r *targetRouter) selectSession(ip netip.Addr) (*session.Session, bool, error) {
	ip = ip.Unmap()
	selector, mgr, _, v4, v6, _ := r.snapshot()

	isLAN := (v4.IsValid() && v4.Contains(ip)) || (v6.IsValid() && v6.Contains(ip))
	if isLAN && mgr != nil {
		sess := mgr.ByIP(ip)
		if sess == nil || sess.IsClosed() || !sess.CanLAN() {
			return nil, true, errLANUnreachable
		}
		return sess, true, nil
	}

	if selector == nil {
		return nil, isLAN, errNoSession
	}
	sess := selector()
	if sess == nil || sess.IsClosed() {
		return nil, isLAN, errNoSession
	}
	if !isLAN && !sess.CanForward() {
		return nil, false, errNoSession
	}
	return sess, isLAN, nil
}

func (r *targetRouter) dialTCP(ctx context.Context, host string, port uint16) (net.Conn, *session.Session, netip.Addr, error) {
	if port == 0 {
		return nil, nil, netip.Addr{}, errors.New("proxy: invalid destination port 0")
	}
	ips, err := r.resolveHost(ctx, host)
	if err != nil {
		return nil, nil, netip.Addr{}, err
	}

	r.mu.RLock()
	fwdDial := r.fwdDial
	r.mu.RUnlock()
	ctx = session.WithDestHost(ctx, host) // auto bonding keeps this site on one phone

	var lastErr error
	for _, ip := range ips {
		if fwdDial != nil && !r.isLANAddr(ip) {
			conn, sess, dialErr := fwdDial(ctx, netip.AddrPortFrom(ip.Unmap(), port), defaultDialTimeout)
			if dialErr == nil {
				return conn, sess, ip, nil
			}
			lastErr = dialErr
			continue
		}
		sess, _, selErr := r.selectSession(ip)
		if selErr != nil {
			lastErr = selErr
			continue
		}
		dialCtx, cancel := context.WithTimeout(ctx, defaultDialTimeout)
		conn, dialErr := sess.OpenTCP(dialCtx, netip.AddrPortFrom(ip, port))
		cancel()
		if dialErr == nil {
			return conn, sess, ip, nil
		}
		lastErr = dialErr
	}
	if lastErr == nil {
		lastErr = errNoSession
	}
	return nil, nil, netip.Addr{}, lastErr
}

// relayBidirectional copies bytes in both directions until EOF/error or ctx cancellation,
// preserving half-close via CloseWrite when supported and optionally masking plain HTTP User-Agent.
func relayBidirectional(ctx context.Context, client, remote net.Conn, maskUA string) {
	stop := context.AfterFunc(ctx, func() {
		_ = client.Close()
		_ = remote.Close()
	})
	defer stop()
	defer client.Close()
	defer remote.Close()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if maskUA != "" {
			_, _ = stealth.CopyWithHTTPUserAgentMask(remote, client, maskUA)
		} else {
			_, _ = io.Copy(remote, client)
		}
		if cw, ok := remote.(closeWriter); ok {
			_ = cw.CloseWrite()
		} else {
			_ = remote.Close()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client, remote)
		if cw, ok := client.(closeWriter); ok {
			_ = cw.CloseWrite()
		} else {
			_ = client.Close()
		}
	}()
	wg.Wait()
}

func serveAcceptLoop(ctx context.Context, ln net.Listener, handle func(context.Context, net.Conn)) error {
	connCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()

	stop := context.AfterFunc(ctx, func() {
		_ = ln.Close()
	})
	defer stop()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			handle(connCtx, c)
		}(conn)
	}
}

func parseHostPortDefault(hostPort string, defaultPort uint16) (string, uint16, error) {
	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		// Handle bare host without port (or unbracketed IPv6).
		if strings.Contains(hostPort, ":") {
			if ip, ipErr := netip.ParseAddr(strings.Trim(hostPort, "[]")); ipErr == nil {
				return ip.String(), defaultPort, nil
			}
			return "", 0, err
		}
		if defaultPort == 0 {
			return "", 0, err
		}
		return hostPort, defaultPort, nil
	}
	p, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || p == 0 {
		return "", 0, fmt.Errorf("proxy: invalid port %q", portStr)
	}
	return host, uint16(p), nil
}

// StartPortForward listens on listenAddr and forwards accepted TCP connections directly
// to dst over the session returned by selector until ctx is canceled.
func StartPortForward(ctx context.Context, listenAddr string, dst netip.AddrPort, selector func() *session.Session) error {
	if !dst.IsValid() {
		return errors.New("proxy: invalid port-forward destination")
	}
	if selector == nil {
		return errors.New("proxy: nil session selector")
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("proxy: listen port forward %q: %w", listenAddr, err)
	}
	defer ln.Close()

	return ServePortForward(ctx, ln, dst, selector)
}

// ServePortForward accepts TCP connections on ln and forwards them to dst over selector().
func ServePortForward(ctx context.Context, ln net.Listener, dst netip.AddrPort, selector func() *session.Session) error {
	if !dst.IsValid() {
		return errors.New("proxy: invalid port-forward destination")
	}
	if selector == nil {
		return errors.New("proxy: nil session selector")
	}
	return serveAcceptLoop(ctx, ln, func(connCtx context.Context, client net.Conn) {
		sess := selector()
		if sess == nil || sess.IsClosed() || !sess.CanLAN() {
			_ = client.Close()
			return
		}
		dialCtx, cancel := context.WithTimeout(connCtx, defaultDialTimeout)
		remote, err := sess.OpenTCP(dialCtx, dst)
		cancel()
		if err != nil {
			_ = client.Close()
			return
		}
		relayBidirectional(connCtx, client, remote, "")
	})
}
