package license

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestSignVerifyAndStoreLifecycle(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1796700000, 0).UTC()
	keyStr, err := Sign(priv, Payload{
		Version:  1,
		Tier:     "pro",
		OrderID:  "ORD-1234",
		Email:    "buyer@example.com",
		IssuedAt: now.Unix(),
	})
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}

	got, err := Verify(keyStr, pub, now)
	if err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	if got.OrderID != "ORD-1234" || got.Email != "buyer@example.com" || got.Tier != "pro" {
		t.Fatalf("unexpected verified payload: %+v", got)
	}

	// Tampering or wrong public key must fail verification.
	if _, err := Verify(keyStr+"X", pub, now); !errors.Is(err, ErrInvalidLicense) {
		t.Fatalf("expected ErrInvalidLicense for tampered key, got %v", err)
	}
	otherPub, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := Verify(keyStr, otherPub, now); !errors.Is(err, ErrInvalidLicense) {
		t.Fatalf("expected ErrInvalidLicense for wrong public key, got %v", err)
	}

	// Expired key must return ErrExpiredLicense.
	expKey, err := Sign(priv, Payload{
		Version:   1,
		Tier:      "pro",
		OrderID:   "ORD-EXP",
		IssuedAt:  now.Add(-48 * time.Hour).Unix(),
		ExpiresAt: now.Add(-1 * time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(expKey, pub, now); !errors.Is(err, ErrExpiredLicense) {
		t.Fatalf("expected ErrExpiredLicense, got %v", err)
	}

	// Store persistence + Deactivate + Reload.
	licPath := filepath.Join(t.TempDir(), "license.key")
	st := NewStore(licPath, pub)
	st.nowFn = func() time.Time { return now }
	if st.IsPro() {
		t.Fatal("expected new empty Store to default to Free")
	}

	status, err := st.Activate(keyStr)
	if err != nil {
		t.Fatalf("Activate failed: %v", err)
	}
	if !status.Active || status.Tier != "pro" || status.OrderID != "ORD-1234" {
		t.Fatalf("unexpected activated status: %+v", status)
	}

	reloaded := NewStore(licPath, pub)
	reloaded.nowFn = func() time.Time { return now }
	if !reloaded.IsPro() {
		t.Fatal("expected reloaded Store to remain Pro")
	}

	if err := reloaded.Deactivate(); err != nil {
		t.Fatalf("Deactivate failed: %v", err)
	}
	if reloaded.IsPro() {
		t.Fatal("expected Free tier after Deactivate")
	}

	// TETHERX_LICENSE_KEY environment variable override.
	t.Setenv(envLicenseKey, keyStr)
	if !reloaded.IsPro() || reloaded.Status().Source != "env" {
		t.Fatalf("expected TETHERX_LICENSE_KEY override to activate Pro, got %+v", reloaded.Status())
	}
}

func TestDefaultPublicKeyValidAndUnlockedTestStore(t *testing.T) {
	pub, err := DefaultPublicKey()
	if err != nil {
		t.Fatalf("DefaultPublicKey failed: %v", err)
	}
	if len(pub) != ed25519.PublicKeySize {
		t.Fatalf("unexpected DefaultPublicKey size: %d", len(pub))
	}
	testStore := NewUnlockedForTest()
	if !testStore.IsPro() || testStore.Status().Tier != "pro" {
		t.Fatalf("expected NewUnlockedForTest to unlock Pro: %+v", testStore.Status())
	}
}
