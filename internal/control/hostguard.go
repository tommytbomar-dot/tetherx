package control

import (
	"net"
	"net/http"
	"strings"
)

// hostGuard rejects TCP requests whose Host header is not a loopback name or the
// address the web UI is bound to. A DNS-rebinding page (evil.example resolving
// to 127.0.0.1) sends its own name as Host, so it can no longer read status,
// flows, DNS logs, config or /ws, nor change settings. The CLI and the web UI use
// 127.0.0.1/localhost and are unaffected; the Unix socket is not wrapped.
func (s *Server) hostGuard(next http.Handler) http.Handler {
	allowed := map[string]bool{"127.0.0.1": true, "localhost": true, "::1": true}
	if h, _, err := net.SplitHostPort(s.HTTPAddr()); err == nil {
		if ip := net.ParseIP(h); ip != nil && !ip.IsUnspecified() {
			allowed[ip.String()] = true
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := requestHostname(r.Host)
		// IP-literal Hosts cannot be produced by DNS rebinding (the attacker's page
		// must use its own DNS name), so they are safe: this keeps a web UI bound to
		// 0.0.0.0 reachable from LAN devices at http://<laptop-ip>:port.
		if !allowed[h] && net.ParseIP(h) == nil {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func requestHostname(hostport string) string {
	h := strings.TrimSpace(hostport)
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if ip := net.ParseIP(h); ip != nil {
		return ip.String()
	}
	return h
}
