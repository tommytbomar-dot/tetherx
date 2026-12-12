package wireless

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Golden vectors shared with the Android PairingV2Test (keep both in sync).
const (
	goldCode    = "482915"
	goldNonceL  = "bkw4TFNHaHhpbW5nb25jZQ"
	goldNonceP  = "cGhvbmVub25jZTEyMzQ1Ng"
	goldReveal  = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	goldFP      = "Xc2s9Yv1fp-ABCdef_0123456789abcdefGHIJKLmnop"
	goldClient  = "a1b2c3d4e5f60718"
	goldCommit  = "c798400fa6bb0e03dcdb2b3a855ba6547c5a623b4e76b7feb2e3ec07435aea0b"
	goldPhone   = "f2a58dcb901a7ca88da94808f997fdb99ccacf901dc0c8660b88aa8be495774f"
	goldLaptop  = "aa0239f431daa143293a12af7210a992f0b7bcf1cb46ebccdccc6b71d5f4e38a"
	pairTestTTL = 5 * time.Second
)

func TestPairV2GoldenVectors(t *testing.T) {
	if got := PairV2Commit(goldCode, goldNonceL, goldReveal); got != goldCommit {
		t.Fatalf("commit = %s", got)
	}
	if got := PairV2Proof(goldCode, pairV2RolePhone, goldNonceL, goldNonceP, goldFP, goldClient, goldCommit); got != goldPhone {
		t.Fatalf("phone proof = %s", got)
	}
	if got := PairV2Proof(goldCode, pairV2RoleLap, goldNonceL, goldNonceP, goldFP, goldClient, goldCommit); got != goldLaptop {
		t.Fatalf("laptop proof = %s", got)
	}
	if PairV2Proof("482916", pairV2RolePhone, goldNonceL, goldNonceP, goldFP, goldClient, goldCommit) == goldPhone {
		t.Fatal("proof does not depend on the code")
	}
}

func listenAddr(t *testing.T) (string, int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return "127.0.0.1", port
}

func TestPairV2SuccessAndWrongCode(t *testing.T) {
	host, port := listenAddr(t)
	ph := startFakePhone(t, net.JoinHostPort(host, strconv.Itoa(port)), "424242", "tx-p", "Pixel")
	ctx, cancel := context.WithTimeout(context.Background(), pairTestTTL)
	defer cancel()
	store, err := NewStore(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatal(err)
	}

	// Wrong code: the laptop rejects the phone's proof and hangs up without a finish.
	if _, err := PairWithCode(ctx, host, port, "111111", store); !errors.Is(err, errPhoneProof) {
		t.Fatalf("wrong code: err=%v, want errPhoneProof", err)
	}
	if ph.finishes.Load() != 0 || ph.accepted.Load() != 0 || len(store.List()) != 0 {
		t.Fatalf("wrong code leaked a finish: finishes=%d accepted=%d", ph.finishes.Load(), ph.accepted.Load())
	}

	peer, err := PairWithCode(ctx, host, port, "424 242", store)
	if err != nil {
		t.Fatalf("PairWithCode: %v", err)
	}
	if peer.DeviceID != "tx-p" || peer.Fingerprint != ph.fp || ph.accepted.Load() != 1 {
		t.Fatalf("peer %+v accepted=%d", peer, ph.accepted.Load())
	}
	ph.mu.Lock()
	got := ph.secrets[peer.ClientID]
	ph.mu.Unlock()
	if got == "" || got != peer.ClientSecret {
		t.Fatal("phone did not receive the stored client secret")
	}
}

// rogueHost records every line a laptop sends it and answers with a made-up proof
// (or, when relayTo is set, terminates TLS with its own cert and relays to a real phone).
type rogueHost struct {
	mu    sync.Mutex
	lines []string
}

func startRogue(t *testing.T, addr, relayTo string) *rogueHost {
	t.Helper()
	tlsCfg, _ := generateTestTLSConfig(t)
	ln, err := tls.Listen("tcp", addr, tlsCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	r := &rogueHost{}
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				var up net.Conn
				var upR *bufio.Reader
				if relayTo != "" {
					uc, derr := tls.Dial("tcp", relayTo, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13})
					if derr != nil {
						return
					}
					defer uc.Close()
					up, upR = uc, bufio.NewReader(uc)
				}
				for {
					line, rerr := br.ReadString('\n')
					if rerr != nil {
						return
					}
					r.mu.Lock()
					r.lines = append(r.lines, line)
					r.mu.Unlock()
					if up != nil {
						if _, werr := up.Write([]byte(line)); werr != nil {
							return
						}
						resp, rerr := upR.ReadString('\n')
						if rerr != nil {
							return
						}
						_, _ = c.Write([]byte(resp))
						continue
					}
					nonce, _ := randomB64(32)
					proof, _ := randomHex(32)
					raw, _ := json.Marshal(wireAuthResponse{Status: "ok", Nonce: nonce, Proof: proof})
					_, _ = c.Write(append(raw, '\n'))
				}
			}(c)
		}
	}()
	return r
}

func (r *rogueHost) assertNothingSecret(t *testing.T, code string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lines) == 0 {
		t.Fatal("rogue host was never contacted")
	}
	for _, l := range r.lines {
		var req wireAuthRequest
		if err := json.Unmarshal([]byte(l), &req); err != nil {
			t.Fatalf("bad line %q", l)
		}
		if req.Op != pairV2OpHello || req.Token != "" || req.ClientSecret != "" || req.Reveal != "" || req.Proof != "" {
			t.Fatalf("rogue host received more than a hello: %s", l)
		}
		if strings.Contains(l, code) {
			t.Fatalf("rogue host saw the code: %s", l)
		}
	}
}

func TestPairV2RogueHostGetsNothingSecret(t *testing.T) {
	host, port := listenAddr(t)
	rogue := startRogue(t, net.JoinHostPort(host, strconv.Itoa(port)), "")
	ctx, cancel := context.WithTimeout(context.Background(), pairTestTTL)
	defer cancel()
	store, err := NewStore(filepath.Join(t.TempDir(), "peers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PairWithCode(ctx, host, port, "135790", store); !errors.Is(err, errPhoneProof) {
		t.Fatalf("rogue: err=%v, want errPhoneProof", err)
	}
	if len(store.List()) != 0 {
		t.Fatal("rogue host got pinned")
	}
	rogue.assertNothingSecret(t, "135790")
}

// A rogue that relays to the real phone (showing the typed code) gets a valid phone proof,
// but for the real phone's SPKI, not its own: the laptop refuses and sends no secret.
func TestPairV2RelayToRealPhoneFails(t *testing.T) {
	phoneHost, phonePort := listenAddr(t)
	ph := startFakePhone(t, net.JoinHostPort(phoneHost, strconv.Itoa(phonePort)), "246810", "tx-real", "Real")
	rHost, rPort := listenAddr(t)
	rogue := startRogue(t, net.JoinHostPort(rHost, strconv.Itoa(rPort)), net.JoinHostPort(phoneHost, strconv.Itoa(phonePort)))
	ctx, cancel := context.WithTimeout(context.Background(), pairTestTTL)
	defer cancel()
	if _, err := PairWithCode(ctx, rHost, rPort, "246810", nil); !errors.Is(err, errPhoneProof) {
		t.Fatalf("relay: err=%v, want errPhoneProof", err)
	}
	if ph.pairs.Load() != 1 || ph.finishes.Load() != 0 || ph.accepted.Load() != 0 {
		t.Fatalf("relay reached finish: pairs=%d finishes=%d", ph.pairs.Load(), ph.finishes.Load())
	}
	rogue.assertNothingSecret(t, "246810")
}

func TestPairV2LegacyPhoneRefusedWithoutOptIn(t *testing.T) {
	host, port := listenAddr(t)
	ph := startFakePhoneOpts(t, net.JoinHostPort(host, strconv.Itoa(port)), "975310", "tx-old", "Old", true)
	ctx, cancel := context.WithTimeout(context.Background(), pairTestTTL)
	defer cancel()
	if _, err := PairWithCode(ctx, host, port, "975310", nil); !errors.Is(err, ErrLegacyPhone) {
		t.Fatalf("legacy: err=%v, want ErrLegacyPhone", err)
	}
	if ph.pairs.Load() != 0 {
		t.Fatal("code was sent to a legacy phone without --insecure-legacy")
	}
	var warns []string
	peer, err := PairWithCodeOpts(ctx, host, port, "975310", nil, CodePairOptions{InsecureLegacy: true, Warn: func(s string) { warns = append(warns, s) }})
	if err != nil || peer.DeviceID != "tx-old" {
		t.Fatalf("insecure legacy: peer=%+v err=%v", peer, err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "WARNING") {
		t.Fatalf("warns = %q", warns)
	}
}
