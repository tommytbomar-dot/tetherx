package wireless

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/tetherx/tetherx/internal/transport"
)

const (
	defaultDialTimeout = 5 * time.Second
	// peerProbeTimeout bounds one reachability check of a paired phone: TCP connect plus
	// a TLS handshake that proves it is that phone (by SPKI pin), not another one.
	peerProbeTimeout = 1500 * time.Millisecond
	// pairAttemptTimeout bounds one code-pairing try against one candidate host.
	pairAttemptTimeout = 4 * time.Second
)

type wireAuthRequest struct {
	Op           string `json:"op"`
	Token        string `json:"token,omitempty"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	// Pairing v2 (see pairv2.go).
	Nonce  string `json:"nonce,omitempty"`
	Commit string `json:"commit,omitempty"`
	Reveal string `json:"reveal,omitempty"`
	Proof  string `json:"proof,omitempty"`
}

type wireAuthResponse struct {
	Status     string `json:"status"`
	Error      string `json:"error,omitempty"`
	DeviceID   string `json:"device_id,omitempty"`
	DeviceName string `json:"device_name,omitempty"`
	Nonce      string `json:"nonce,omitempty"`
	Proof      string `json:"proof,omitempty"`
}

// SPKIFingerprint computes the canonical base64url(SHA-256(SPKI)) pin for cert.
func SPKIFingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Pair exchanges a one-time pairing token over SPKI-pinned TLS 1.3 and persists
// the resulting client credential to store (if non-nil).
func Pair(ctx context.Context, info PairingInfo, store *Store) (Peer, error) {
	if strings.TrimSpace(info.DeviceID) == "" || strings.TrimSpace(info.Host) == "" ||
		strings.TrimSpace(info.Fingerprint) == "" || strings.TrimSpace(info.Token) == "" {
		return Peer{}, errors.New("wireless: incomplete pairing info")
	}
	port := info.Port
	if port <= 0 {
		port = DefaultPort
	}

	clientID, err := randomHex(8)
	if err != nil {
		return Peer{}, err
	}
	clientSecret, err := randomHex(32)
	if err != nil {
		return Peer{}, err
	}

	conn, br, err := dialPinnedTLS(ctx, info.Host, port, info.Fingerprint)
	if err != nil {
		return Peer{}, err
	}
	defer conn.Close()

	resp, err := performWireAuth(ctx, conn, br, wireAuthRequest{
		Op:           "pair",
		Token:        info.Token,
		ClientID:     clientID,
		ClientSecret: clientSecret,
	})
	if err != nil {
		return Peer{}, err
	}

	deviceID := strings.TrimSpace(info.DeviceID)
	if respID := strings.TrimSpace(resp.DeviceID); respID != "" {
		deviceID = respID
	}
	deviceName := strings.TrimSpace(info.Name)
	if respName := strings.TrimSpace(resp.DeviceName); respName != "" {
		deviceName = respName
	}

	peer := Peer{
		DeviceID:     deviceID,
		Name:         deviceName,
		Host:         info.Host,
		Port:         port,
		Fingerprint:  info.Fingerprint,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		SSID:         info.SSID,
		PSK:          info.PSK,
		PairedAt:     time.Now().UTC(),
	}
	if store != nil {
		if err := store.Upsert(peer); err != nil {
			return Peer{}, err
		}
	}
	return peer, nil
}

// PairWithCode pairs with a TetherX Android phone using only its 6-digit pairing code,
// over pairing v2 (pairv2.go): the code itself is never sent, and nothing secret goes to a
// host until it proves it knows the code. Phone apps without v2 are refused; see
// PairWithCodeOpts. When host is empty, local hotspot gateways and Wi-Fi neighbors are probed.
func PairWithCode(ctx context.Context, host string, port int, code string, store *Store) (Peer, error) {
	return PairWithCodeOpts(ctx, host, port, code, store, CodePairOptions{})
}

// PairWithCodeOpts is PairWithCode with options (legacy fallback for old phone apps).
func PairWithCodeOpts(ctx context.Context, host string, port int, code string, store *Store, opts CodePairOptions) (Peer, error) {
	normalizedCode := normalizePairCode(code)
	if normalizedCode == "" {
		return Peer{}, errors.New("wireless: 6-digit pairing code is required")
	}
	if port <= 0 {
		port = DefaultPort
	}

	// With no host given, every phone answering on port is a candidate: two TetherX
	// phones on one hotspot both listen there, and only the one showing this code can
	// prove it, so a failed proof moves on to the next. Hosts of already-paired phones go
	// last (fewer wasted attempts; v2 never sends the code, so order is not a secrecy issue).
	targets := []string{strings.TrimSpace(host)}
	if targets[0] == "" {
		targets = probeReachableHosts(ctx, discoverHosts(""), port)
		if len(targets) == 0 {
			return Peer{}, errors.New("could not find TetherX phone on hotspot/Wi-Fi — connect PC to your phone's hotspot and make sure Wireless Mode is ON in the TetherX app")
		}
		if store != nil {
			known := make(map[string]bool)
			for _, p := range store.List() {
				known[strings.TrimSpace(p.Host)] = true
			}
			var fresh, paired []string
			for _, t := range targets {
				if known[t] {
					paired = append(paired, t)
				} else {
					fresh = append(fresh, t)
				}
			}
			targets = append(fresh, paired...)
		}
	}

	var (
		targetHost, fp, clientID, clientSecret string
		resp                                   wireAuthResponse
		lastErr                                error
		legacyHosts                            []string
	)
	for _, target := range targets {
		if ctx.Err() != nil {
			break
		}
		// A fresh secret per try, so a host that fails never learns the secret that the
		// accepting phone will trust.
		cid, err := randomHex(8)
		if err != nil {
			return Peer{}, err
		}
		secret, err := randomHex(32)
		if err != nil {
			return Peer{}, err
		}
		r, gotFP, err := pairCodeV2At(ctx, target, port, normalizedCode, cid, secret)
		if errors.Is(err, ErrLegacyPhone) {
			legacyHosts = append(legacyHosts, target)
		}
		if err != nil {
			lastErr = err
			continue
		}
		targetHost, fp, clientID, clientSecret, resp = target, gotFP, cid, secret, r
		break
	}
	// Legacy fallback only when explicitly allowed, and only to hosts that answered as an
	// old TetherX app: the code is sent in the clear to an unauthenticated host.
	if targetHost == "" && opts.InsecureLegacy && ctx.Err() == nil {
		for _, target := range legacyHosts {
			if opts.Warn != nil {
				opts.Warn(fmt.Sprintf("WARNING: %s runs an old TetherX app without secure pairing; sending the pairing code unauthenticated (--insecure-legacy). Anyone on this network could intercept it. Update the phone app or pair by QR.", target))
			}
			cid, err := randomHex(8)
			if err != nil {
				return Peer{}, err
			}
			secret, err := randomHex(32)
			if err != nil {
				return Peer{}, err
			}
			r, gotFP, err := pairCodeAt(ctx, target, port, normalizedCode, cid, secret)
			if err != nil {
				lastErr = err
				continue
			}
			targetHost, fp, clientID, clientSecret, resp = target, gotFP, cid, secret, r
			break
		}
	}
	if targetHost == "" {
		if len(legacyHosts) > 0 && !opts.InsecureLegacy {
			lastErr = fmt.Errorf("%s: %w", strings.Join(legacyHosts, ", "), ErrLegacyPhone)
		}
		if lastErr == nil {
			lastErr = ctx.Err()
		}
		if len(targets) > 1 {
			return Peer{}, fmt.Errorf("wireless: no phone accepted the pairing code (tried %s): %w", strings.Join(targets, ", "), lastErr)
		}
		return Peer{}, lastErr
	}

	deviceID := strings.TrimSpace(resp.DeviceID)
	if deviceID == "" {
		shortFP := fp
		if len(shortFP) > 10 {
			shortFP = shortFP[:10]
		}
		deviceID = "wifi-" + shortFP
	}
	deviceName := strings.TrimSpace(resp.DeviceName)
	if deviceName == "" {
		deviceName = "Android Phone"
	}

	peer := Peer{
		DeviceID:     deviceID,
		Name:         deviceName,
		Host:         targetHost,
		Port:         port,
		Fingerprint:  fp,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		PairedAt:     time.Now().UTC(),
	}
	if store != nil {
		if err := store.Upsert(peer); err != nil {
			return Peer{}, err
		}
	}
	return peer, nil
}

// pairCodeAt tries code pairing against one host, bounded by pairAttemptTimeout,
// returning the phone's reply and its TLS SPKI pin.
func pairCodeAt(ctx context.Context, host string, port int, code, clientID, clientSecret string) (wireAuthResponse, string, error) {
	aCtx, cancel := context.WithTimeout(ctx, pairAttemptTimeout)
	defer cancel()
	conn, br, fp, err := dialTOFUTLS(aCtx, host, port)
	if err != nil {
		return wireAuthResponse{}, "", err
	}
	defer conn.Close()
	resp, err := performWireAuth(aCtx, conn, br, wireAuthRequest{
		Op:           "pair",
		Token:        code,
		ClientID:     clientID,
		ClientSecret: clientSecret,
	})
	if err != nil {
		return wireAuthResponse{}, "", fmt.Errorf("%s: %w", host, err)
	}
	return resp, fp, nil
}

// Dial connects to a paired peer over SPKI-pinned TLS 1.3, authenticates using
// the pinned ClientSecret, and returns a transport.Link ready for TX v1 multiplexing.
func Dial(ctx context.Context, peer Peer) (transport.Link, error) {
	if strings.TrimSpace(peer.DeviceID) == "" || strings.TrimSpace(peer.Host) == "" ||
		strings.TrimSpace(peer.Fingerprint) == "" || strings.TrimSpace(peer.ClientSecret) == "" {
		return nil, errors.New("wireless: invalid paired peer")
	}
	port := peer.Port
	if port <= 0 {
		port = DefaultPort
	}

	conn, br, err := dialPinnedTLS(ctx, peer.Host, port, peer.Fingerprint)
	if err != nil {
		return nil, err
	}

	if _, err := performWireAuth(ctx, conn, br, wireAuthRequest{
		Op:           "connect",
		ClientID:     peer.ClientID,
		ClientSecret: peer.ClientSecret,
	}); err != nil {
		_ = conn.Close()
		return nil, err
	}

	// Clear connect deadline so long-lived TX sessions rely on keepalive timeouts.
	_ = conn.SetDeadline(time.Time{})

	var r io.Reader = conn
	if br.Buffered() > 0 {
		r = &drainReader{br: br, raw: conn}
	}
	return trackLink(&tlsLink{
		conn:   conn,
		r:      r,
		serial: peer.DeviceID,
	}), nil
}

type drainReader struct {
	br  *bufio.Reader
	raw io.Reader
}

func (d *drainReader) Read(p []byte) (int, error) {
	if d.br != nil {
		if d.br.Buffered() > 0 {
			return d.br.Read(p)
		}
		d.br = nil
	}
	return d.raw.Read(p)
}

// Probe performs a short TCP reachability check against peer (checking its stored host
// and falling back to discovered hotspot/Wi-Fi candidate IPs).
func Probe(ctx context.Context, peer Peer) bool {
	_, ok := ProbeAndResolveHost(ctx, peer)
	return ok
}

// ProbeAndResolveHost checks whether peer is reachable at peer.Host or at a newly
// discovered hotspot/Wi-Fi gateway IP, returning the reachable host and true if found.
func ProbeAndResolveHost(ctx context.Context, peer Peer) (string, bool) {
	port := peer.Port
	if port <= 0 {
		port = DefaultPort
	}
	// Match by SPKI pin, not just an open port: with two TetherX phones on one hotspot
	// an open 17421 may be the other phone, and adopting its IP would point this peer
	// at the wrong phone for good (every later check of the stored host would pass).
	fp := strings.TrimSpace(peer.Fingerprint)
	stored := strings.TrimSpace(peer.Host)
	if stored != "" && isLocalNonTunIPv4(stored) {
		pCtx, cancel := context.WithTimeout(ctx, peerProbeTimeout)
		ok := probeHost(pCtx, stored, port, fp)
		cancel()
		if ok {
			return stored, true
		}
	}
	candidates := discoverHosts("")
	filtered := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if c != stored {
			filtered = append(filtered, c)
		}
	}
	if len(filtered) == 0 {
		return "", false
	}
	return probeFirstHost(ctx, filtered, port, fp)
}

func dialPinnedTLS(ctx context.Context, host string, port int, wantFP string) (*tls.Conn, *bufio.Reader, error) {
	if _, hasDL := ctx.Deadline(); !hasDL {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultDialTimeout)
		defer cancel()
	}

	var d net.Dialer
	raw, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, nil, fmt.Errorf("wireless: dial %s:%d: %w", host, port, err)
	}
	if tc, ok := raw.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetReadBuffer(1 << 20)
		_ = tc.SetWriteBuffer(1 << 20)
		transport.LimitUnsent(tc, 128<<10) // keep the session's fair scheduler in charge
	}

	tlsConn := tls.Client(raw, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // Verified via exact SPKI SHA-256 pin below.
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("wireless: peer presented no certificate")
			}
			cert, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return fmt.Errorf("wireless: parse peer cert: %w", err)
			}
			gotFP := SPKIFingerprint(cert)
			if subtle.ConstantTimeCompare([]byte(gotFP), []byte(strings.TrimSpace(wantFP))) != 1 {
				return errors.New("wireless: peer certificate fingerprint mismatch")
			}
			return nil
		},
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = tlsConn.Close()
		return nil, nil, fmt.Errorf("wireless: tls handshake %s:%d: %w", host, port, err)
	}
	return tlsConn, bufio.NewReader(tlsConn), nil
}

func dialTOFUTLS(ctx context.Context, host string, port int) (*tls.Conn, *bufio.Reader, string, error) {
	if _, hasDL := ctx.Deadline(); !hasDL {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultDialTimeout)
		defer cancel()
	}

	var d net.Dialer
	raw, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, nil, "", fmt.Errorf("wireless: dial %s:%d: %w", host, port, err)
	}
	if tc, ok := raw.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetReadBuffer(1 << 20)
		_ = tc.SetWriteBuffer(1 << 20)
		transport.LimitUnsent(tc, 128<<10) // keep the session's fair scheduler in charge
	}

	var fp string
	tlsConn := tls.Client(raw, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // Pin authenticated immediately via one-time pairing code.
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("wireless: peer presented no certificate")
			}
			cert, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return fmt.Errorf("wireless: parse peer cert: %w", err)
			}
			fp = SPKIFingerprint(cert)
			return nil
		},
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = tlsConn.Close()
		return nil, nil, "", fmt.Errorf("wireless: tls handshake %s:%d: %w", host, port, err)
	}
	if fp == "" {
		_ = tlsConn.Close()
		return nil, nil, "", errors.New("wireless: peer certificate missing")
	}
	return tlsConn, bufio.NewReader(tlsConn), fp, nil
}

func performWireAuth(ctx context.Context, conn net.Conn, br *bufio.Reader, req wireAuthRequest) (wireAuthResponse, error) {
	resp, err := sendWireAuth(ctx, conn, br, req)
	if err != nil {
		return wireAuthResponse{}, err
	}
	if !strings.EqualFold(resp.Status, "ok") {
		return wireAuthResponse{}, fmt.Errorf("wireless: %s failed: %s", req.Op, replyErr(resp))
	}
	return resp, nil
}

// sendWireAuth sends req and returns the decoded reply whatever its status.
func sendWireAuth(ctx context.Context, conn net.Conn, br *bufio.Reader, req wireAuthRequest) (wireAuthResponse, error) {
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(defaultDialTimeout))
	}

	raw, err := json.Marshal(req)
	if err != nil {
		return wireAuthResponse{}, err
	}
	raw = append(raw, '\n')
	if _, err := conn.Write(raw); err != nil {
		return wireAuthResponse{}, fmt.Errorf("wireless: send %s auth: %w", req.Op, err)
	}

	line, err := readLineLimited(br, 8192)
	if err != nil {
		return wireAuthResponse{}, fmt.Errorf("wireless: read %s auth reply: %w", req.Op, err)
	}
	var resp wireAuthResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return wireAuthResponse{}, fmt.Errorf("wireless: decode %s auth reply: %w", req.Op, err)
	}
	return resp, nil
}

func readLineLimited(br *bufio.Reader, maxBytes int) ([]byte, error) {
	var out []byte
	for len(out) < maxBytes {
		frag, err := br.ReadSlice('\n')
		out = append(out, frag...)
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("auth reply exceeded %d bytes", maxBytes)
}

func normalizePairCode(raw string) string {
	trimmed := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, strings.TrimSpace(raw))
	if trimmed == "" {
		return ""
	}
	digitsOnly := strings.ReplaceAll(trimmed, "-", "")
	allDigits := digitsOnly != ""
	for _, r := range digitsOnly {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return digitsOnly
	}
	return trimmed
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

type tlsLink struct {
	conn   net.Conn
	r      io.Reader
	serial string
}

func (l *tlsLink) Read(p []byte) (int, error)  { return l.r.Read(p) }
func (l *tlsLink) Write(p []byte) (int, error) { return l.conn.Write(p) }
func (l *tlsLink) Close() error                { untrackLink(l); return l.conn.Close() }
func (l *tlsLink) Kind() transport.Kind        { return transport.KindWireless }
func (l *tlsLink) Serial() string              { return l.serial }
