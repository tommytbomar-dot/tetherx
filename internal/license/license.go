// Package license implements offline Ed25519-signed Pro license verification and local persistence.
package license

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// KeyPrefix identifies TetherX v1 offline Ed25519-signed Pro license keys.
	KeyPrefix = "TXPRO-1."

	// DefaultCheckoutURL points users to the TetherX Pro checkout & pricing page.
	DefaultCheckoutURL = "https://tommytbomar-dot.github.io/tetherx/#pricing"

	// DefaultPublicKeyB64 is the base64url-encoded raw 32-byte Ed25519 public key used
	// to verify offline TXPRO-1 license keys. Only the matching offline keygen holds the private key.
	DefaultPublicKeyB64 = "mCcDLOhCvzhdOsN1udtqcxenw3FwWvPf2kmi7qnfvNc"

	envLicenseKey = "TETHERX_LICENSE_KEY"
)

var (
	// ErrInvalidLicense reports a malformed, tampered, or untrusted license key.
	ErrInvalidLicense = errors.New("license: invalid or untrusted license key")
	// ErrExpiredLicense reports a license whose expiration timestamp has passed.
	ErrExpiredLicense = errors.New("license: license key has expired")
)

// Payload represents the signed claims inside a TXPRO-1 license key.
type Payload struct {
	Version   int    `json:"v"`
	Tier      string `json:"tier"`
	OrderID   string `json:"order_id,omitempty"`
	Email     string `json:"email,omitempty"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp,omitempty"`
}

// Status summarizes the currently active TetherX edition and license metadata.
type Status struct {
	Tier        string `json:"tier"`
	Active      bool   `json:"active"`
	OrderID     string `json:"order_id,omitempty"`
	Email       string `json:"email,omitempty"`
	IssuedAt    int64  `json:"iat,omitempty"`
	ExpiresAt   int64  `json:"exp,omitempty"`
	Source      string `json:"source"`
	CheckoutURL string `json:"checkout_url"`
	Error       string `json:"error,omitempty"`
}

// DefaultPublicKey decodes DefaultPublicKeyB64 into an ed25519.PublicKey.
func DefaultPublicKey() (ed25519.PublicKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(DefaultPublicKeyB64))
	if err != nil {
		return nil, fmt.Errorf("decode public key: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("unexpected public key length %d", len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

// Sign encodes p as a canonical TXPRO-1.<payload>.<sig> offline license key using priv.
func Sign(priv ed25519.PrivateKey, p Payload) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", fmt.Errorf("invalid ed25519 private key length %d", len(priv))
	}
	if p.Version == 0 {
		p.Version = 1
	}
	if p.Tier == "" {
		p.Tier = "pro"
	}
	if p.IssuedAt == 0 {
		p.IssuedAt = time.Now().UTC().Unix()
	}
	payloadJSON, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(payloadJSON)
	signingInput := KeyPrefix + payloadB64
	sig := ed25519.Sign(priv, []byte(signingInput))
	sigB64 := base64.RawURLEncoding.EncodeToString(sig)
	return signingInput + "." + sigB64, nil
}

// Verify parses and cryptographically verifies a TXPRO-1 license key against pub at now.
func Verify(keyStr string, pub ed25519.PublicKey, now time.Time) (Payload, error) {
	trimmed := strings.TrimSpace(keyStr)
	if !strings.HasPrefix(trimmed, KeyPrefix) {
		return Payload{}, ErrInvalidLicense
	}
	if len(pub) != ed25519.PublicKeySize {
		return Payload{}, ErrInvalidLicense
	}
	rest := strings.TrimPrefix(trimmed, KeyPrefix)
	dot := strings.IndexByte(rest, '.')
	if dot <= 0 || dot >= len(rest)-1 {
		return Payload{}, ErrInvalidLicense
	}
	payloadB64 := rest[:dot]
	sigB64 := rest[dot+1:]
	if strings.ContainsRune(sigB64, '.') {
		return Payload{}, ErrInvalidLicense
	}

	payloadJSON, err := base64.RawURLEncoding.DecodeString(payloadB64)
	if err != nil {
		return Payload{}, ErrInvalidLicense
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return Payload{}, ErrInvalidLicense
	}

	signingInput := KeyPrefix + payloadB64
	if !ed25519.Verify(pub, []byte(signingInput), sig) {
		return Payload{}, ErrInvalidLicense
	}

	var p Payload
	if err := json.Unmarshal(payloadJSON, &p); err != nil {
		return Payload{}, ErrInvalidLicense
	}
	if p.Version != 1 || !strings.EqualFold(p.Tier, "pro") {
		return Payload{}, ErrInvalidLicense
	}
	if p.ExpiresAt > 0 && now.UTC().Unix() > p.ExpiresAt {
		return Payload{}, ErrExpiredLicense
	}
	return p, nil
}

// Store verifies and atomically persists an activated TetherX Pro license at filePath.
type Store struct {
	filePath    string
	pub         ed25519.PublicKey
	testUnlocks bool
	nowFn       func() time.Time

	mu     sync.RWMutex
	status Status
}

// NewStore opens or creates a license Store at filePath using pub (or DefaultPublicKey when nil).
func NewStore(filePath string, pub ed25519.PublicKey) *Store {
	if pub == nil {
		if defPub, err := DefaultPublicKey(); err == nil {
			pub = defPub
		}
	}
	s := &Store{
		filePath: filePath,
		pub:      pub,
		nowFn:    time.Now,
	}
	s.reloadLocked()
	return s
}

// NewUnlockedForTest returns an in-memory Store with Pro unlocked for automated unit tests.
func NewUnlockedForTest() *Store {
	return &Store{
		testUnlocks: true,
		nowFn:       time.Now,
		status: Status{
			Tier:        "pro",
			Active:      true,
			OrderID:     "TEST-PRO",
			Source:      "test",
			CheckoutURL: DefaultCheckoutURL,
		},
	}
}

// IsPro reports whether TetherX Pro is currently unlocked.
func (s *Store) IsPro() bool {
	return s.Status().Active
}

// Status returns the current verified license status (checking env override or persisted file).
func (s *Store) Status() Status {
	s.mu.RLock()
	if s.testUnlocks {
		st := s.status
		s.mu.RUnlock()
		return st
	}
	s.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	return s.status
}

// Activate validates keyStr against the configured Ed25519 public key and persists it to disk.
func (s *Store) Activate(keyStr string) (Status, error) {
	trimmed := strings.TrimSpace(keyStr)
	if trimmed == "" {
		return Status{}, errors.New("license key is required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	p, err := Verify(trimmed, s.pub, s.nowFn())
	if err != nil {
		return Status{}, err
	}
	if s.filePath != "" {
		if err := writeAtomic(s.filePath, []byte(trimmed+"\n"), 0o600); err != nil {
			return Status{}, fmt.Errorf("persist license %q: %w", s.filePath, err)
		}
	}
	s.status = Status{
		Tier:        "pro",
		Active:      true,
		OrderID:     p.OrderID,
		Email:       p.Email,
		IssuedAt:    p.IssuedAt,
		ExpiresAt:   p.ExpiresAt,
		Source:      "file",
		CheckoutURL: DefaultCheckoutURL,
	}
	return s.status, nil
}

// Deactivate removes any persisted license key file and reverts to the Free tier.
func (s *Store) Deactivate() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.testUnlocks {
		s.testUnlocks = false
	}
	if s.filePath != "" {
		if err := os.Remove(s.filePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	s.status = freeStatus("")
	return nil
}

func (s *Store) reloadLocked() {
	if envKey := strings.TrimSpace(os.Getenv(envLicenseKey)); envKey != "" {
		if p, err := Verify(envKey, s.pub, s.nowFn()); err == nil {
			s.status = Status{
				Tier:        "pro",
				Active:      true,
				OrderID:     p.OrderID,
				Email:       p.Email,
				IssuedAt:    p.IssuedAt,
				ExpiresAt:   p.ExpiresAt,
				Source:      "env",
				CheckoutURL: DefaultCheckoutURL,
			}
			return
		} else {
			s.status = freeStatus(err.Error())
			return
		}
	}

	if s.filePath != "" {
		raw, err := os.ReadFile(s.filePath)
		if err == nil {
			if p, verr := Verify(string(raw), s.pub, s.nowFn()); verr == nil {
				s.status = Status{
					Tier:        "pro",
					Active:      true,
					OrderID:     p.OrderID,
					Email:       p.Email,
					IssuedAt:    p.IssuedAt,
					ExpiresAt:   p.ExpiresAt,
					Source:      "file",
					CheckoutURL: DefaultCheckoutURL,
				}
				return
			} else {
				s.status = freeStatus(verr.Error())
				return
			}
		}
	}
	s.status = freeStatus("")
}

func freeStatus(errMsg string) Status {
	return Status{
		Tier:        "free",
		Active:      false,
		Source:      "none",
		CheckoutURL: DefaultCheckoutURL,
		Error:       errMsg,
	}
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
