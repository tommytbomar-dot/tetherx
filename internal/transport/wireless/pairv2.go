package wireless

// Pairing v2: code pairing in which neither side ever sends the 6-digit code, and the
// phone proves it knows the code before the laptop reveals anything code-dependent.
//
//	L -> P  {"op":"pair2_hello","client_id":cid,"nonce":nL,"commit":C}
//	        C = hex SHA-256("tx-pair-v2|commit|" nL "|" reveal "|" code), reveal = 32 random bytes (hex)
//	P -> L  {"status":"ok","nonce":nP,"proof":hex HMAC-SHA256(code, T("phone"))}
//	        T(role) = "tx-pair-v2|" role "|" nL "|" nP "|" phoneSPKI "|" cid "|" C
//	L verifies the phone proof against the SPKI it saw in TLS; on mismatch it hangs up
//	without sending anything else (C hides the code: reveal is secret).
//	L -> P  {"op":"pair2_finish","reveal":reveal,"proof":hex HMAC-SHA256(code, T("laptop")),
//	         "client_id":cid,"client_secret":secret}
//	P checks C opens to its code and the laptop proof, then stores the credential.
//
// The phone's proof lets whoever receives it crack the code offline, so the phone
// rotates its code after every attempt that does not complete, and allows one attempt
// at a time: a cracked code is already dead. The laptop's commitment, sent before the
// phone proof, stops a rogue laptop from finishing the same attempt with a cracked code.
// A rogue phone gets only the hiding commitment, and a relay fails because the proof
// binds the phone SPKI the laptop pinned.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const (
	pairV2Label     = "tx-pair-v2"
	pairV2OpHello   = "pair2_hello"
	pairV2OpFinish  = "pair2_finish"
	pairV2RolePhone = "phone"
	pairV2RoleLap   = "laptop"
)

// ErrLegacyPhone reports a phone app that predates pairing v2: pairing it by code would
// send the code to an unauthenticated host, so it is refused unless explicitly allowed.
var ErrLegacyPhone = errors.New("wireless: phone app does not support secure code pairing (v2); update TetherX on the phone, pair with the QR/pairing URI, or pass --insecure-legacy")

// errPhoneProof means the host answered but could not prove it knows the code.
var errPhoneProof = errors.New("wireless: phone did not prove it knows the pairing code (wrong code, or not your phone)")

// CodePairOptions tunes PairWithCodeOpts.
type CodePairOptions struct {
	// InsecureLegacy allows the old code pairing (code sent in the clear inside an
	// unauthenticated TLS session) with phone apps that lack v2. Unsafe on shared networks.
	InsecureLegacy bool
	// Warn receives a warning whenever legacy pairing is used.
	Warn func(string)
}

// PairV2Commit returns the laptop's commitment to code (hex SHA-256).
func PairV2Commit(code, nonceL, revealHex string) string {
	sum := sha256.Sum256([]byte(pairV2Label + "|commit|" + nonceL + "|" + revealHex + "|" + code))
	return hex.EncodeToString(sum[:])
}

// PairV2Proof returns hex HMAC-SHA256(code, transcript) for role "phone" or "laptop".
func PairV2Proof(code, role, nonceL, nonceP, phoneFP, clientID, commit string) string {
	m := hmac.New(sha256.New, []byte(code))
	m.Write([]byte(pairV2Label + "|" + role + "|" + nonceL + "|" + nonceP + "|" + phoneFP + "|" + clientID + "|" + commit))
	return hex.EncodeToString(m.Sum(nil))
}

func randomB64(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func proofEqual(a, b string) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// pairCodeV2At runs pairing v2 against one host. The client secret is sent only after
// the host proved knowledge of code over the TLS session whose SPKI is returned.
func pairCodeV2At(ctx context.Context, host string, port int, code, clientID, clientSecret string) (wireAuthResponse, string, error) {
	aCtx, cancel := context.WithTimeout(ctx, pairAttemptTimeout)
	defer cancel()
	conn, br, fp, err := dialTOFUTLS(aCtx, host, port)
	if err != nil {
		return wireAuthResponse{}, "", err
	}
	defer conn.Close()

	nonceL, err := randomB64(32)
	if err != nil {
		return wireAuthResponse{}, "", err
	}
	reveal, err := randomHex(32)
	if err != nil {
		return wireAuthResponse{}, "", err
	}
	commit := PairV2Commit(code, nonceL, reveal)
	hello, err := sendWireAuth(aCtx, conn, br, wireAuthRequest{
		Op: pairV2OpHello, ClientID: clientID, Nonce: nonceL, Commit: commit,
	})
	if err != nil {
		return wireAuthResponse{}, "", fmt.Errorf("%s: %w", host, err)
	}
	if !strings.EqualFold(hello.Status, "ok") {
		if strings.Contains(strings.ToLower(hello.Error), "unsupported op") {
			return wireAuthResponse{}, fp, fmt.Errorf("%s: %w", host, ErrLegacyPhone)
		}
		return wireAuthResponse{}, "", fmt.Errorf("%s: wireless: pair failed: %s", host, replyErr(hello))
	}
	nonceP := strings.TrimSpace(hello.Nonce)
	want := PairV2Proof(code, pairV2RolePhone, nonceL, nonceP, fp, clientID, commit)
	if nonceP == "" || !proofEqual(want, strings.ToLower(strings.TrimSpace(hello.Proof))) {
		return wireAuthResponse{}, "", fmt.Errorf("%s: %w", host, errPhoneProof)
	}
	resp, err := performWireAuth(aCtx, conn, br, wireAuthRequest{
		Op:           pairV2OpFinish,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		Reveal:       reveal,
		Proof:        PairV2Proof(code, pairV2RoleLap, nonceL, nonceP, fp, clientID, commit),
	})
	if err != nil {
		return wireAuthResponse{}, "", fmt.Errorf("%s: %w", host, err)
	}
	if resp.DeviceID == "" {
		resp.DeviceID = hello.DeviceID
	}
	if resp.DeviceName == "" {
		resp.DeviceName = hello.DeviceName
	}
	return resp, fp, nil
}

func replyErr(r wireAuthResponse) string {
	if msg := strings.TrimSpace(r.Error); msg != "" {
		return msg
	}
	return "rejected"
}
