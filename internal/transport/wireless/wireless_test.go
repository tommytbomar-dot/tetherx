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
	"io"
	"math/big"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

	// 4. 6-digit code pairing (PairWithCode) pins SPKI via TOFU and authenticates cleanly.
	if _, err := PairWithCode(ctx, host, port, "999999", store); err == nil {
		t.Fatal("expected PairWithCode to reject wrong code")
	}
	codePeer, err := PairWithCode(ctx, host, port, validToken, store)
	if err != nil {
		t.Fatalf("PairWithCode failed: %v", err)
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
