package wireless

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/transport"
)

func generateTestTLSConfig(t *testing.T) (*tls.Config, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{der},
			PrivateKey:  priv,
			Leaf:        leaf,
		}},
	}, SPKIFingerprint(leaf)
}

func TestPairingURIAndStoreRoundTrip(t *testing.T) {
	info := PairingInfo{
		DeviceID:    "PIXEL-WIRELESS-1",
		Name:        "Pixel 10 Pro XL",
		Host:        "192.168.49.1",
		Port:        DefaultPort,
		Fingerprint: "abc123_fp",
		Token:       "tok-xyz",
		SSID:        "DIRECT-TX-1234",
		PSK:         "passphrase99",
	}
	raw := FormatPairingURI(info)
	got, err := ParsePairingURI(raw)
	if err != nil {
		t.Fatalf("ParsePairingURI(%q): %v", raw, err)
	}
	if got != info {
		t.Fatalf("pairing info mismatch:\n got: %+v\nwant: %+v", got, info)
	}

	if _, err := ParsePairingURI("http://not-tetherx/pair"); err == nil {
		t.Fatal("expected error for invalid scheme")
	}

	storePath := filepath.Join(t.TempDir(), "wireless_peers.json")
	store, err := NewStore(storePath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	peer := Peer{
		DeviceID:     info.DeviceID,
		Name:         info.Name,
		Host:         info.Host,
		Port:         info.Port,
		Fingerprint:  info.Fingerprint,
		ClientID:     "cid1",
		ClientSecret: "sec1",
		SSID:         info.SSID,
		PSK:          info.PSK,
		PairedAt:     time.Unix(1700000000, 0).UTC(),
	}
	if err := store.Upsert(peer); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	reloaded, err := NewStore(storePath)
	if err != nil {
		t.Fatalf("reload NewStore: %v", err)
	}
	loadedPeer, ok := reloaded.Get(info.DeviceID)
	if !ok || loadedPeer.ClientSecret != "sec1" || loadedPeer.SSID != info.SSID {
		t.Fatalf("reloaded peer mismatch: ok=%v peer=%+v", ok, loadedPeer)
	}
	if err := reloaded.Remove(info.DeviceID); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if len(reloaded.List()) != 0 {
		t.Fatalf("expected empty store after Remove")
	}
}

func TestSPKIPinnedTLSPairAndDial(t *testing.T) {
	tlsCfg, fp := generateTestTLSConfig(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", tlsCfg)
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	defer ln.Close()

	const validToken = "one-time-token-42"
	var mu sync.Mutex
	pinnedSecrets := make(map[string]string)

	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				line, rerr := br.ReadBytes('\n')
				if rerr != nil {
					return
				}
				var req wireAuthRequest
				if jerr := json.Unmarshal(line, &req); jerr != nil {
					_, _ = io.WriteString(c, `{"status":"error","error":"bad json"}`+"\n")
					return
				}
				switch req.Op {
				case "pair":
					if subtle.ConstantTimeCompare([]byte(req.Token), []byte(validToken)) != 1 {
						_, _ = io.WriteString(c, `{"status":"error","error":"invalid token"}`+"\n")
						return
					}
					sum := sha256.Sum256([]byte(req.ClientSecret))
					mu.Lock()
					pinnedSecrets[req.ClientID] = hex.EncodeToString(sum[:])
					mu.Unlock()
					_, _ = io.WriteString(c, `{"status":"ok","device_id":"DEV-1","device_name":"Pixel Test"}`+"\n")
				case "connect":
					mu.Lock()
					wantHash := pinnedSecrets[req.ClientID]
					mu.Unlock()
					sum := sha256.Sum256([]byte(req.ClientSecret))
					gotHash := hex.EncodeToString(sum[:])
					if wantHash == "" || subtle.ConstantTimeCompare([]byte(wantHash), []byte(gotHash)) != 1 {
						_, _ = io.WriteString(c, `{"status":"error","error":"unauthorized"}`+"\n")
						return
					}
					_, _ = io.WriteString(c, `{"status":"ok"}`+"\n")
					_, _ = io.Copy(c, br)
				default: // an app without pairing v2
					_, _ = io.WriteString(c, `{"status":"error","error":"unsupported op"}`+"\n")
				}
			}(conn)
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	store, err := NewStore(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Fingerprint mismatch must be rejected at TLS handshake.
	if _, err := Pair(ctx, PairingInfo{
		DeviceID:    "DEV-1",
		Host:        host,
		Port:        port,
		Fingerprint: "wrong-fingerprint",
		Token:       validToken,
	}, store); err == nil {
		t.Fatal("expected SPKI fingerprint mismatch failure")
	}

	// 2. Wrong pairing token must be rejected.
	if _, err := Pair(ctx, PairingInfo{
		DeviceID:    "DEV-1",
		Host:        host,
		Port:        port,
		Fingerprint: fp,
		Token:       "wrong-token",
	}, store); err == nil {
		t.Fatal("expected invalid token rejection")
	}

	// 3. Valid pair + subsequent Dial link echo must succeed.
	peer, err := Pair(ctx, PairingInfo{
		DeviceID:    "DEV-1",
		Name:        "Pixel Test",
		Host:        host,
		Port:        port,
		Fingerprint: fp,
		Token:       validToken,
	}, store)
	if err != nil {
		t.Fatalf("Pair valid: %v", err)
	}
	if !Probe(ctx, peer) {
		t.Fatal("expected Probe to return true for listening TLS peer")
	}

	link, err := Dial(ctx, peer)
	if err != nil {
		t.Fatalf("Dial paired peer: %v", err)
	}
	defer link.Close()
	if link.Kind() != transport.KindWireless || link.Serial() != "DEV-1" {
		t.Fatalf("unexpected link metadata: kind=%q serial=%q", link.Kind(), link.Serial())
	}
	if _, err := io.WriteString(link, "PING_WIRELESS"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 32)
	n, err := link.Read(buf)
	if err != nil || string(buf[:n]) != "PING_WIRELESS" {
		t.Fatalf("wireless link echo mismatch: got %q err=%v", string(buf[:n]), err)
	}

	// 4. 6-digit code pairing with an app that lacks v2 is refused unless explicitly
	// allowed (--insecure-legacy), then pins SPKI via TOFU and authenticates cleanly.
	if _, err := PairWithCode(ctx, host, port, validToken, store); !errors.Is(err, ErrLegacyPhone) {
		t.Fatalf("legacy phone without opt-in: err=%v, want ErrLegacyPhone", err)
	}
	legacy := CodePairOptions{InsecureLegacy: true}
	if _, err := PairWithCodeOpts(ctx, host, port, "999999", store, legacy); err == nil {
		t.Fatal("expected PairWithCode to reject wrong code")
	}
	var warned atomic.Int32
	legacy.Warn = func(string) { warned.Add(1) }
	codePeer, err := PairWithCodeOpts(ctx, host, port, validToken, store, legacy)
	if err != nil {
		t.Fatalf("PairWithCode failed: %v", err)
	}
	if warned.Load() == 0 {
		t.Fatal("legacy pairing did not warn")
	}
	if codePeer.DeviceID != "DEV-1" || codePeer.Name != "Pixel Test" || codePeer.Fingerprint != fp {
		t.Fatalf("unexpected PairWithCode peer: %+v", codePeer)
	}
}

func TestParseProcRouteAndARP(t *testing.T) {
	routeSample := `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
tetherx0	00000000	00000000	0001	0	0	0	00000000	0	0	0
wlp0s20f3	00000000	A6FF8B0A	0003	0	0	600	00000000	0	0	0
wlp0s20f3	00FF8B0A	00000000	0001	0	0	600	00FFFFFF	0	0	0
`
	gws := parseProcRouteGateways(strings.NewReader(routeSample))
	if len(gws) != 1 || gws[0] != "10.139.255.166" {
		t.Fatalf("unexpected parsed gateways: %v", gws)
	}

	arpSample := `IP address       HW type     Flags       HW address            Mask     Device
10.42.0.99       0x1         0x2         aa:bb:cc:dd:ee:ff     *        enp60s0
10.139.255.166   0x1         0x2         11:22:33:44:55:66     *        wlp0s20f3
192.0.0.4        0x1         0x2         00:00:00:00:00:00     *        tetherx0
192.168.43.1     0x1         0x0         00:00:00:00:00:00     *        wlp0s20f3
`
	neighbors := parseProcARPNeighbors(strings.NewReader(arpSample))
	if len(neighbors) != 2 || neighbors[0] != "10.139.255.166" || neighbors[1] != "10.42.0.99" {
		t.Fatalf("unexpected parsed ARP neighbors (wifi should be prioritized, unresolved skipped): %v", neighbors)
	}
}

func TestDrainReaderSwitchesToDirectReads(t *testing.T) {
	raw := bytes.NewBufferString("hello world")
	br := bufio.NewReader(raw)
	head, err := br.ReadBytes(' ')
	if err != nil || string(head) != "hello " {
		t.Fatalf("ReadBytes failed: %q err=%v", head, err)
	}
	dr := &drainReader{br: br, raw: raw}
	got, err := io.ReadAll(dr)
	if err != nil {
		t.Fatalf("ReadAll failed: %v", err)
	}
	if string(got) != "world" {
		t.Fatalf("drainReader got %q, want %q", string(got), "world")
	}
	if dr.br != nil {
		t.Fatal("expected drainReader.br to clear after draining buffered bytes")
	}
}

func TestIsLocalNonTunIPv4(t *testing.T) {
	if !isLocalNonTunIPv4("127.0.0.1") {
		t.Fatal("expected 127.0.0.1 to be recognized as local loopback")
	}
	if isLocalNonTunIPv4("198.51.100.42") {
		t.Fatal("expected unrouted TEST-NET IP not on any local interface to return false")
	}
	if isLocalNonTunIPv4("not-an-ip") {
		t.Fatal("expected malformed IP to return false")
	}
}

// fakePhone is a TetherX wireless listener stand-in speaking pairing v2 (or only the
// legacy "pair" op when legacy is set) that accepts only its own pairing code.
type fakePhone struct {
	fp       string
	pairs    atomic.Int32 // pairing attempts received (hello, or legacy pair)
	finishes atomic.Int32 // pair2_finish messages received
	accepted atomic.Int32 // pairings accepted
	ln       net.Listener
	mu       sync.Mutex
	secrets  map[string]string // client_id -> client_secret
}

func startFakePhone(t *testing.T, addr, code, deviceID, name string) *fakePhone {
	return startFakePhoneOpts(t, addr, code, deviceID, name, false)
}

func startFakePhoneOpts(t *testing.T, addr, code, deviceID, name string, legacy bool) *fakePhone {
	t.Helper()
	tlsCfg, fp := generateTestTLSConfig(t)
	ln, err := tls.Listen("tcp", addr, tlsCfg)
	if err != nil {
		t.Fatalf("listen %s: %v", addr, err)
	}
	ph := &fakePhone{fp: fp, ln: ln, secrets: map[string]string{}}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go ph.serve(c, code, deviceID, name, legacy)
		}
	}()
	return ph
}

func (ph *fakePhone) serve(c net.Conn, code, deviceID, name string, legacy bool) {
	defer c.Close()
	br := bufio.NewReader(c)
	line, rerr := br.ReadBytes('\n')
	if rerr != nil {
		return // reachability probe: handshake then close
	}
	var req wireAuthRequest
	_ = json.Unmarshal(line, &req)
	reply := func(v any) {
		raw, _ := json.Marshal(v)
		_, _ = c.Write(append(raw, '\n'))
	}
	switch {
	case req.Op == "pair" && legacy:
		ph.pairs.Add(1)
		if req.Token != code {
			reply(wireAuthResponse{Status: "error", Error: "invalid pairing token"})
			return
		}
	case req.Op == pairV2OpHello && !legacy:
		ph.pairs.Add(1)
		nonceP, _ := randomB64(32)
		reply(wireAuthResponse{Status: "ok", Nonce: nonceP,
			Proof: PairV2Proof(code, pairV2RolePhone, req.Nonce, nonceP, ph.fp, req.ClientID, req.Commit)})
		line, rerr = br.ReadBytes('\n')
		if rerr != nil {
			return // laptop hung up: the real phone rotates its code here
		}
		var fin wireAuthRequest
		_ = json.Unmarshal(line, &fin)
		ph.finishes.Add(1)
		if fin.Op != pairV2OpFinish || fin.ClientID != req.ClientID ||
			PairV2Commit(code, req.Nonce, fin.Reveal) != req.Commit ||
			fin.Proof != PairV2Proof(code, pairV2RoleLap, req.Nonce, nonceP, ph.fp, req.ClientID, req.Commit) {
			reply(wireAuthResponse{Status: "error", Error: "pairing proof mismatch"})
			return
		}
		req = fin
	default:
		reply(wireAuthResponse{Status: "error", Error: "unsupported op"})
		return
	}
	ph.mu.Lock()
	ph.secrets[req.ClientID] = req.ClientSecret
	ph.mu.Unlock()
	ph.accepted.Add(1)
	reply(wireAuthResponse{Status: "ok", DeviceID: deviceID, DeviceName: name})
}

// startTwoPhones starts phones at 127.0.0.1:P and 127.0.0.2:P (same port, like two
// phones on one hotspot) and makes discovery return both, the first phone first.
func startTwoPhones(t *testing.T) (pixel, galaxy *fakePhone, port int) {
	t.Helper()
	for range 20 {
		probe, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port = probe.Addr().(*net.TCPAddr).Port
		_ = probe.Close()
		l2, err := net.Listen("tcp", net.JoinHostPort("127.0.0.2", strconv.Itoa(port)))
		if err != nil {
			continue
		}
		_ = l2.Close()
		pixel = startFakePhone(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), "111111", "tx-pixel", "Pixel 10 Pro XL")
		galaxy = startFakePhone(t, net.JoinHostPort("127.0.0.2", strconv.Itoa(port)), "222222", "tx-galaxy", "SM-S938U")
		prev := discoverHosts
		discoverHosts = func(string) []string { return []string{"127.0.0.1", "127.0.0.2"} }
		t.Cleanup(func() { discoverHosts = prev })
		return pixel, galaxy, port
	}
	t.Skip("cannot bind the same port on 127.0.0.1 and 127.0.0.2")
	return nil, nil, 0
}

func TestPairWithCodeFindsRightPhoneAmongTwo(t *testing.T) {
	pixel, galaxy, port := startTwoPhones(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Empty store: the Pixel is tried first, rejects the Galaxy's code, and pairing moves on.
	store, err := NewStore(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatal(err)
	}
	peer, err := PairWithCode(ctx, "", port, "222-222", store)
	if err != nil {
		t.Fatalf("PairWithCode: %v", err)
	}
	if peer.DeviceID != "tx-galaxy" || peer.Host != "127.0.0.2" || peer.Fingerprint != galaxy.fp {
		t.Fatalf("paired wrong phone: %+v", peer)
	}
	if pixel.pairs.Load() != 1 || pixel.accepted.Load() != 0 || galaxy.accepted.Load() != 1 {
		t.Fatalf("pair attempts: pixel=%d/%d galaxy=%d", pixel.pairs.Load(), pixel.accepted.Load(), galaxy.accepted.Load())
	}

	// Pixel already paired at 127.0.0.1: its host is tried last, so it never sees the code.
	store2, err := NewStore(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store2.Upsert(Peer{DeviceID: "tx-pixel", Host: "127.0.0.1", Port: port, Fingerprint: pixel.fp, ClientID: "c", ClientSecret: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := PairWithCode(ctx, "", port, "222222", store2); err != nil {
		t.Fatalf("PairWithCode with Pixel paired: %v", err)
	}
	if pixel.pairs.Load() != 1 {
		t.Fatalf("paired Pixel should be tried last, got %d pair attempts", pixel.pairs.Load())
	}
	if got := len(store2.List()); got != 2 {
		t.Fatalf("store has %d peers, want 2", got)
	}

	// A code no phone shows fails cleanly after trying both.
	_, err = PairWithCode(ctx, "", port, "333333", nil)
	if err == nil || !strings.Contains(err.Error(), "no phone accepted") || !errors.Is(err, errPhoneProof) {
		t.Fatalf("wrong code: err=%v", err)
	}
}

func TestProbeAndResolveHostIgnoresOtherPhone(t *testing.T) {
	pixel, galaxy, port := startTwoPhones(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Galaxy's stored host now answers as the Pixel (IP reuse): must resolve to the Galaxy.
	gPeer := Peer{DeviceID: "tx-galaxy", Host: "127.0.0.1", Port: port, Fingerprint: galaxy.fp}
	if host, ok := ProbeAndResolveHost(ctx, gPeer); !ok || host != "127.0.0.2" {
		t.Fatalf("galaxy resolve = %q,%v; want 127.0.0.2", host, ok)
	}
	pPeer := Peer{DeviceID: "tx-pixel", Host: "127.0.0.1", Port: port, Fingerprint: pixel.fp}
	if host, ok := ProbeAndResolveHost(ctx, pPeer); !ok || host != "127.0.0.1" {
		t.Fatalf("pixel resolve = %q,%v; want 127.0.0.1", host, ok)
	}

	// Galaxy offline: only the Pixel answers on the port; that must not count as the Galaxy.
	_ = galaxy.ln.Close()
	if host, ok := ProbeAndResolveHost(ctx, Peer{DeviceID: "tx-galaxy", Host: "127.0.0.2", Port: port, Fingerprint: galaxy.fp}); ok {
		t.Fatalf("offline galaxy resolved to %q (the Pixel)", host)
	}
}

func TestStoreUpdateHostSkipsStaleRecord(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Upsert(Peer{DeviceID: "tx-g", Host: "10.42.0.50", ClientID: "new", ClientSecret: "s2"}); err != nil {
		t.Fatal(err)
	}
	// A scan that read the record before a re-pair (old client id) must not touch it.
	if err := store.UpdateHost("tx-g", "old", "10.42.0.99"); err != nil {
		t.Fatal(err)
	}
	if p, _ := store.Get("tx-g"); p.Host != "10.42.0.50" || p.ClientSecret != "s2" {
		t.Fatalf("stale UpdateHost changed record: %+v", p)
	}
	if err := store.UpdateHost("tx-g", "new", "10.42.0.99"); err != nil {
		t.Fatal(err)
	}
	if p, _ := store.Get("tx-g"); p.Host != "10.42.0.99" || p.ClientSecret != "s2" {
		t.Fatalf("UpdateHost: %+v", p)
	}
	// A removed peer is not brought back.
	if err := store.Remove("tx-g"); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateHost("tx-g", "new", "10.42.0.7"); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Get("tx-g"); ok {
		t.Fatal("UpdateHost resurrected a removed peer")
	}
}
