package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDefaultConfigAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	cfg := Default()
	if cfg.Transport.AOAAutoSwitch {
		t.Fatal("aoa_auto_switch must default to false to protect MTP")
	}
	if cfg.Network.Mode != "forward" || !cfg.Network.MaskUserAgent {
		t.Fatalf("expected default network mode forward and mask_user_agent=true, got %+v", cfg.Network)
	}
	wantUpstreams := []string{
		"https://1.1.1.1/dns-query",
		"https://8.8.8.8/dns-query",
		"tls://1.1.1.1:853",
		"tls://8.8.8.8:853",
	}
	if !slices.Equal(cfg.DNS.Upstreams, wantUpstreams) {
		t.Fatalf("unexpected default DNS upstreams: got %v want %v", cfg.DNS.Upstreams, wantUpstreams)
	}
	if cfg.Network.SubnetV4 != "10.214.0.0/24" {
		t.Fatalf("unexpected subnet: %s", cfg.Network.SubnetV4)
	}
	if cfg.Proxy.Socks5Addr != "127.0.0.1:1080" || cfg.Proxy.HTTPAddr != "127.0.0.1:8080" || cfg.Proxy.AutoSystemProxy {
		t.Fatalf("unexpected proxy defaults: %+v", cfg.Proxy)
	}
	if cfg.Control.WebUIAddr != "127.0.0.1:17420" {
		t.Fatal("unexpected webui default")
	}
	cfg.Devices["TETHERX-TEST01"] = DeviceConfig{
		DeviceProxyPort: 1081,
		Transport:       "adb",
		AOAAutoSwitch:   false,
	}
	if err := Save(p, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil || got.Network.MTU != 1500 {
		t.Fatalf("round-trip failed: %+v %v", got, err)
	}
	dev, ok := got.Devices["TETHERX-TEST01"]
	if !ok || dev.DeviceProxyPort != 1081 || dev.Transport != "adb" || dev.AOAAutoSwitch {
		t.Fatalf("device config mismatch: %+v ok=%v", dev, ok)
	}

	// Legacy config omitting auto_system_proxy must safely default to false.
	legacyPath := filepath.Join(dir, "legacy.toml")
	if err := os.WriteFile(legacyPath, []byte("[proxy]\nsocks5_addr = \"127.0.0.1:1080\"\nhttp_addr = \"127.0.0.1:8080\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyCfg, err := Load(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if legacyCfg.Proxy.AutoSystemProxy {
		t.Fatal("expected omitted auto_system_proxy in legacy config to default to false")
	}
	if !legacyCfg.Network.MaskUserAgent {
		t.Fatal("expected omitted mask_user_agent in legacy config to default to true")
	}
}

func TestRuntimePaths(t *testing.T) {
	sys := RuntimePaths(true)
	if sys.ConfigDir != "/etc/tetherx" || sys.RuntimeDir != "/run/tetherx" || sys.StateDir != "/var/lib/tetherx" {
		t.Fatalf("unexpected system paths: %+v", sys)
	}
	if sys.ConfigFile != "/etc/tetherx/config.toml" || sys.SocketFile != "/run/tetherx/tetherx.sock" || sys.LeasesFile != "/var/lib/tetherx/leases.json" || sys.ProxyStateFile != "/run/tetherx/proxystate.json" {
		t.Fatalf("unexpected system derived paths: %+v", sys)
	}

	usr := RuntimePaths(false)
	wantRun := fmt.Sprintf("/run/user/%d", os.Getuid())
	if usr.RuntimeDir != wantRun {
		t.Fatalf("unexpected user runtime dir: got %s want %s", usr.RuntimeDir, wantRun)
	}
	if usr.ProxyStateFile != filepath.Join(wantRun, "proxystate.json") {
		t.Fatalf("unexpected user proxy state file: %s", usr.ProxyStateFile)
	}
	if !strings.HasSuffix(usr.ConfigDir, filepath.Join(".config", "tetherx")) {
		t.Fatalf("unexpected user config dir: %s", usr.ConfigDir)
	}
	if !strings.HasSuffix(usr.StateDir, filepath.Join(".local", "state", "tetherx")) {
		t.Fatalf("unexpected user state dir: %s", usr.StateDir)
	}
}

func TestLeaseStoreDeterministicPersistence(t *testing.T) {
	p := filepath.Join(t.TempDir(), "leases.json")
	s1, err := NewLeaseStore(p)
	if err != nil {
		t.Fatal(err)
	}
	v4a, v6a, err := s1.Allocate("TETHERX-TEST01")
	if err != nil || v4a.String() != "10.214.0.10" || v6a.String() != "fd7e:7e40::10" {
		t.Fatalf("bad first lease: %v %v %v", v4a, v6a, err)
	}
	v4b, v6b, err := s1.Allocate("DEVICE_2")
	if err != nil || v4b.String() != "10.214.0.11" || v6b.String() != "fd7e:7e40::11" {
		t.Fatalf("bad second lease: %s %s %v", v4b, v6b, err)
	}
	s2, err := NewLeaseStore(p)
	if err != nil {
		t.Fatal(err)
	}
	v4a2, v6a2, err := s2.Allocate("TETHERX-TEST01")
	if err != nil || v4a2 != v4a || v6a2 != v6a {
		t.Fatalf("lease not persisted: %v/%v vs %v/%v err=%v", v4a2, v6a2, v4a, v6a, err)
	}
	if id, ok := s2.ByIP(v4b); !ok || id != "DEVICE_2" {
		t.Fatalf("ByIP failed: %q ok=%v", id, ok)
	}
	if id, ok := s2.ByIP(v6a); !ok || id != "TETHERX-TEST01" {
		t.Fatalf("ByIP v6 failed: %q ok=%v", id, ok)
	}
}

func TestLeaseStoreValidationAndRange(t *testing.T) {
	p := filepath.Join(t.TempDir(), "leases.json")
	s, err := NewLeaseStore(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Allocate(""); err == nil {
		t.Fatal("expected error for empty deviceID")
	}
	// Allocate 10..250 -> 241 unique addresses.
	for i := 0; i < 241; i++ {
		_, _, err := s.Allocate(fmt.Sprintf("dev-%03d", i))
		if err != nil {
			t.Fatalf("unexpected allocation failure at %d: %v", i, err)
		}
	}
	if _, _, err := s.Allocate("dev-overflow"); err == nil {
		t.Fatal("expected error when lease pool is exhausted")
	}
}

func TestBondingModeCompat(t *testing.T) {
	for _, tc := range []struct {
		body, want string
		sticky     time.Duration
	}{
		{"[network]\nbonding = false\n", "off", 10 * time.Minute},
		{"[network]\nbonding = true\n", "auto", 10 * time.Minute},
		{"[network]\nbonding = true\nbonding_mode = \"spread\"\n", "spread", 10 * time.Minute},
		{"[network]\nbonding = false\nbonding_mode = \"spread\"\n", "off", 10 * time.Minute},
		{"[network]\nbonding_mode = \"Auto\"\nbonding_sticky_minutes = 3\n", "auto", 3 * time.Minute},
		{"[network]\nbonding = true\nbonding_mode = \"off\"\nbonding_sticky_minutes = -1\n", "off", 0},
		{"", "off", 10 * time.Minute},
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(tc.body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.Network.EffectiveBondingMode(); got != tc.want {
			t.Errorf("%q: mode %q, want %q", tc.body, got, tc.want)
		}
		if got := cfg.Network.BondingSticky(); got != tc.sticky {
			t.Errorf("%q: sticky %v, want %v", tc.body, got, tc.sticky)
		}
	}
}

func TestDefaultSessionResumeOff(t *testing.T) {
	// Experimental until tested live against the 1.3.0 phone app.
	if Default().Network.SessionResume {
		t.Fatal("network.session_resume should default to false")
	}
}
