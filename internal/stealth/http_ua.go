// Package stealth implements transparent outbound HTTP header masking
// so desktop and LAN-tethered plain-HTTP traffic blends with the mobile device.
package stealth

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"strings"
)

var httpMethodPrefixes = []string{
	"GET ",
	"POST ",
	"HEAD ",
	"PUT ",
	"DELETE ",
	"OPTIONS ",
	"PATCH ",
	"CONNECT ",
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (cw *countingWriter) Write(p []byte) (int, error) {
	n, err := cw.w.Write(p)
	cw.n += int64(n)
	return n, err
}

// CopyWithHTTPUserAgentMask copies from src to dst. If the stream begins with a
// plain HTTP/1.x request method, it rewrites the User-Agent header to userAgent and
// strips forwarding headers (X-Forwarded-For, Via, Forwarded, X-Real-IP, Proxy-Connection)
// while preserving keep-alive, request bodies, and WebSocket Upgrade tunnels.
// Non-HTTP streams (such as TLS, SSH, binary protocols) pass through untouched after a
// minimal non-blocking prefix check.
func CopyWithHTTPUserAgentMask(dst io.Writer, src io.Reader, userAgent string) (int64, error) {
	userAgent = strings.TrimSpace(userAgent)
	if userAgent == "" {
		return io.Copy(dst, src)
	}

	prefix, isHTTP, hitEOF, err := readHTTPMethodPrefix(src)
	cw := &countingWriter{w: dst}

	if !isHTTP {
		if len(prefix) > 0 {
			if _, werr := cw.Write(prefix); werr != nil {
				return cw.n, werr
			}
		}
		if err != nil && err != io.EOF {
			return cw.n, err
		}
		if hitEOF || err == io.EOF {
			return cw.n, nil
		}
		_, copyErr := io.Copy(cw, src)
		return cw.n, copyErr
	}

	br := bufio.NewReaderSize(io.MultiReader(bytes.NewReader(prefix), src), 32*1024)
	for {
		req, rerr := http.ReadRequest(br)
		if rerr != nil {
			if rerr == io.EOF {
				return cw.n, nil
			}
			return cw.n, rerr
		}

		SanitizeHTTPRequestHeaders(req, userAgent)
		upgrade := isTunnelOrUpgrade(req)

		werr := req.Write(cw)
		_ = req.Body.Close()
		if werr != nil {
			return cw.n, werr
		}

		if upgrade {
			_, copyErr := io.Copy(cw, br)
			return cw.n, copyErr
		}
	}
}

// SanitizeHTTPRequestHeaders replaces the User-Agent with userAgent (if non-empty),
// deletes forwarding headers that expose downstream hotspot clients, and normalizes
// browser Client Hints so desktop OS/platform strings aren't leaked over plain HTTP.
func SanitizeHTTPRequestHeaders(req *http.Request, userAgent string) {
	if req == nil || req.Header == nil {
		return
	}
	req.Header.Del("X-Forwarded-For")
	req.Header.Del("Via")
	req.Header.Del("Forwarded")
	req.Header.Del("X-Real-IP")
	req.Header.Del("Proxy-Connection")
	req.Header.Del("Sec-CH-UA-Full-Version")
	req.Header.Del("Sec-CH-UA-Full-Version-List")
	req.Header.Del("Sec-CH-UA-Arch")
	req.Header.Del("Sec-CH-UA-Bitness")
	req.Header.Del("Sec-CH-UA-Model")
	req.Header.Del("Sec-CH-UA-WoW64")
	if req.Header.Get("Sec-CH-UA-Platform") != "" {
		req.Header.Set("Sec-CH-UA-Platform", "\"Android\"")
	}
	if req.Header.Get("Sec-CH-UA-Mobile") != "" {
		req.Header.Set("Sec-CH-UA-Mobile", "?1")
	}
	if ua := strings.TrimSpace(userAgent); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
}

func isTunnelOrUpgrade(req *http.Request) bool {
	if req.Method == http.MethodConnect {
		return true
	}
	if strings.TrimSpace(req.Header.Get("Upgrade")) != "" {
		return true
	}
	for _, v := range req.Header.Values("Connection") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
				return true
			}
		}
	}
	return false
}

func readHTTPMethodPrefix(r io.Reader) (prefix []byte, isHTTP bool, hitEOF bool, err error) {
	// Read into a buffer large enough to capture an entire initial TLS ClientHello or
	// binary message in one Read call, avoiding splitting the first byte into a separate
	// packet when the stream is non-HTTP.
	buf := make([]byte, 2048)
	n := 0
	for n < len(buf) {
		rn, rerr := r.Read(buf[n:])
		if rn > 0 {
			n += rn
			cur := string(buf[:n])
			exact := false
			possible := false
			for _, m := range httpMethodPrefixes {
				if strings.HasPrefix(cur, m) {
					exact = true
					break
				}
				if len(cur) < len(m) && strings.HasPrefix(m, cur) {
					possible = true
				}
			}
			if exact {
				return append([]byte(nil), buf[:n]...), true, rerr == io.EOF, nil
			}
			if !possible {
				return append([]byte(nil), buf[:n]...), false, rerr == io.EOF, rerr
			}
		}
		if rerr != nil {
			return append([]byte(nil), buf[:n]...), false, rerr == io.EOF, rerr
		}
	}
	return append([]byte(nil), buf[:n]...), false, false, nil
}
