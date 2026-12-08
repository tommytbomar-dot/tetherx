// Command tetherx-keygen is the offline Ed25519 license key generator for TetherX Pro.
// Keep generated signing keys strictly offline (never commit them into source control).
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tetherx/tetherx/internal/license"
)

func main() {
	initPath := flag.String("init-key", "", "Generate a new Ed25519 signing keypair and write private key to PATH")
	privPath := flag.String("key", "", "Path to base64url Ed25519 private signing key")
	email := flag.String("email", "", "Buyer email to embed in license payload")
	orderID := flag.String("order", "", "Order or receipt ID to embed in license payload")
	days := flag.Int("days", 0, "Optional validity duration in days (0 = lifetime)")
	flag.Parse()

	if *initPath != "" {
		if err := initKey(*initPath); err != nil {
			fmt.Fprintf(os.Stderr, "tetherx-keygen: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *privPath == "" {
		fmt.Fprintln(os.Stderr, "usage: tetherx-keygen --init-key <path> | --key <privPath> --email <email> --order <orderID> [--days N]")
		os.Exit(2)
	}

	raw, err := os.ReadFile(*privPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tetherx-keygen: read key: %v\n", err)
		os.Exit(1)
	}
	privBytes, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(privBytes) != ed25519.PrivateKeySize {
		fmt.Fprintf(os.Stderr, "tetherx-keygen: invalid ed25519 private key file\n")
		os.Exit(1)
	}

	now := time.Now().UTC()
	var exp int64
	if *days > 0 {
		exp = now.Add(time.Duration(*days) * 24 * time.Hour).Unix()
	}

	keyStr, err := license.Sign(ed25519.PrivateKey(privBytes), license.Payload{
		Version:   1,
		Tier:      "pro",
		OrderID:   strings.TrimSpace(*orderID),
		Email:     strings.TrimSpace(*email),
		IssuedAt:  now.Unix(),
		ExpiresAt: exp,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "tetherx-keygen: sign: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(keyStr)
}

func initKey(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	privB64 := base64.RawURLEncoding.EncodeToString(priv)
	pubB64 := base64.RawURLEncoding.EncodeToString(pub)
	if err := os.WriteFile(path, []byte(privB64+"\n"), 0o600); err != nil {
		return err
	}
	pubPath := strings.TrimSuffix(path, filepath.Ext(path)) + ".pub"
	_ = os.WriteFile(pubPath, []byte(pubB64+"\n"), 0o644)
	fmt.Printf("Private key: %s (0600 — keep secret & offline!)\n", path)
	fmt.Printf("Public key:  %s\n", pubPath)
	fmt.Printf("DefaultPublicKeyB64=%s\n", pubB64)
	return nil
}
