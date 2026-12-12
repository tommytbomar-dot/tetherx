package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/dns"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/stealth"
)

const httpHeaderReadTimeout = 15 * time.Second

// HTTPConnect serves an unprivileged HTTP/1.1 CONNECT tunnel proxy (plus plain HTTP
// forwarding fallback) over active TetherX sessions and the Virtual LAN.
type HTTPConnect struct {
	addr   string
	router *targetRouter

	lnMu sync.RWMutex
	ln   net.Listener
}

// NewHTTPConnect constructs an HTTP CONNECT proxy bound to addr, routing non-LAN
// traffic via selector and resolving hostnames through dnsSrv.
func NewHTTPConnect(addr string, selector func() *session.Session, dnsSrv *dns.Server) *HTTPConnect {
	return &HTTPConnect{
		addr:   addr,
		router: newTargetRouter(selector, dnsSrv),
	}
}

// SetManager configures the session Manager for Virtual LAN (10.214.0.0/24, fd7e:7e40::/64) lookup.
func (h *HTTPConnect) SetManager(mgr *session.Manager) {
	h.router.setManager(mgr)
}

// SetForwardDialer routes Internet connections through fn (e.g. Manager.DialForward,
// which follows phone bonding) instead of the selector given at construction.
func (h *HTTPConnect) SetForwardDialer(fn ForwardDialer) {
	h.router.setForwardDialer(fn)
}

// SetSubnets overrides the Virtual LAN IPv4 and IPv6 subnets recognized by the proxy.
func (h *HTTPConnect) SetSubnets(v4, v6 netip.Prefix) {
	h.router.setSubnets(v4, v6)
}

// SetIPv6Mode sets the IPv6 DNS/routing mode ("auto", "v4-only", "off").
func (h *HTTPConnect) SetIPv6Mode(mode string) {
	h.router.setIPv6Mode(mode)
}

// SetUserAgentMask enables/disables transparent plain-HTTP User-Agent masking.
func (h *HTTPConnect) SetUserAgentMask(enabled bool, overrideUA string) {
	h.router.setUserAgentMask(enabled, overrideUA)
}

// Addr returns the active listening address once ListenAndServe or Serve has started.
func (h *HTTPConnect) Addr() net.Addr {
	h.lnMu.RLock()
	defer h.lnMu.RUnlock()
	if h.ln == nil {
		return nil
	}
	return h.ln.Addr()
}

// ListenAndServe binds h.addr and serves HTTP CONNECT requests until ctx is canceled.
func (h *HTTPConnect) ListenAndServe(ctx context.Context) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", h.addr)
	if err != nil {
		return fmt.Errorf("http proxy: listen %q: %w", h.addr, err)
	}
	defer ln.Close()
	return h.Serve(ctx, ln)
}

// Serve accepts and handles HTTP proxy connections on ln until ctx is canceled.
func (h *HTTPConnect) Serve(ctx context.Context, ln net.Listener) error {
	h.lnMu.Lock()
	h.ln = ln
	h.lnMu.Unlock()
	return serveAcceptLoop(ctx, ln, h.HandleConn)
}

// HandleConn processes a single HTTP CONNECT or plain HTTP proxy request.
func (h *HTTPConnect) HandleConn(ctx context.Context, conn net.Conn) {
	closedByRelay := false
	defer func() {
		if !closedByRelay {
			_ = conn.Close()
		}
	}()

	_ = conn.SetReadDeadline(time.Now().Add(httpHeaderReadTimeout))
	br := bufio.NewReader(conn)
	req, err := http.ReadRequest(br)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return
	}

	if req.Method == http.MethodConnect {
		target := req.Host
		if target == "" {
			target = req.URL.Host
		}
		host, port, err := parseHostPortDefault(target, 443)
		if err != nil {
			writeHTTPError(conn, http.StatusBadRequest, "invalid CONNECT target")
			return
		}
		remote, sess, _, dialErr := h.router.dialTCP(ctx, host, port)
		if dialErr != nil {
			writeHTTPError(conn, mapDialErrorToHTTP(dialErr), dialErr.Error())
			return
		}
		if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			_ = remote.Close()
			return
		}
		closedByRelay = true
		relayBidirectional(ctx, &bufferedConn{Conn: conn, br: br}, remote, h.router.effectiveUserAgent(sess))
		return
	}

	// Plain HTTP proxy fallback (e.g., http_proxy=http://127.0.0.1:8080 curl http://...).
	defer req.Body.Close()
	hostPort := req.URL.Host
	if hostPort == "" {
		hostPort = req.Host
	}
	host, port, err := parseHostPortDefault(hostPort, 80)
	if err != nil {
		writeHTTPError(conn, http.StatusBadRequest, "invalid HTTP proxy target")
		return
	}
	remote, sess, _, dialErr := h.router.dialTCP(ctx, host, port)
	if dialErr != nil {
		writeHTTPError(conn, mapDialErrorToHTTP(dialErr), dialErr.Error())
		return
	}
	defer remote.Close()

	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
		_ = remote.Close()
	})
	defer stop()

	stripHopByHopHeaders(req.Header)
	if maskUA := h.router.effectiveUserAgent(sess); maskUA != "" {
		stealth.SanitizeHTTPRequestHeaders(req, maskUA)
	}
	req.URL.Scheme = ""
	req.URL.Host = ""
	req.RequestURI = ""
	req.Close = true
	req.Header.Set("Connection", "close")
	if err := req.Write(remote); err != nil {
		return
	}
	_, _ = io.Copy(conn, remote)
}

func stripHopByHopHeaders(hdr http.Header) {
	for _, k := range []string{
		"Proxy-Connection",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Keep-Alive",
		"TE",
		"Trailers",
		"Upgrade",
	} {
		hdr.Del(k)
	}
}

func mapDialErrorToHTTP(err error) int {
	switch {
	case errors.Is(err, errBlocked):
		return http.StatusForbidden
	case errors.Is(err, errNoSession):
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadGateway
	}
}

func writeHTTPError(w io.Writer, status int, msg string) {
	body := msg + "\n"
	_, _ = fmt.Fprintf(w, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		status, http.StatusText(status), len(body), body)
}

type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	if c.br != nil && c.br.Buffered() > 0 {
		return c.br.Read(p)
	}
	return c.Conn.Read(p)
}

func (c *bufferedConn) CloseWrite() error {
	if cw, ok := c.Conn.(closeWriter); ok {
		return cw.CloseWrite()
	}
	return nil
}
