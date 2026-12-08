//go:build linux

package tun

import (
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestOpenValidationAndUnprivilegedError(t *testing.T) {
	// Ensure *Device satisfies io.ReadWriteCloser at compile time.
	var _ io.ReadWriteCloser = (*Device)(nil)

	if _, err := Open("", 1500); err == nil {
		t.Fatal("expected error for empty interface name")
	}
	if _, err := Open("interface_name_exceeding_ifnamsiz", 1500); err == nil {
		t.Fatal("expected error for oversized interface name")
	}
	if _, err := Open("bad/name", 1500); err == nil {
		t.Fatal("expected error for invalid characters in interface name")
	}
	if _, err := Open("tetherx0", 100); err == nil {
		t.Fatal("expected error for MTU below minimum")
	}
	if _, err := Open("tetherx0", 70000); err == nil {
		t.Fatal("expected error for MTU above maximum")
	}

	// Missing device node returns ENOENT.
	missingPath := filepath.Join(t.TempDir(), "missing-tun")
	if _, err := openAt(missingPath, "tetherx0", 1500); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist for missing tun path, got %v", err)
	}

	// Non-root Open on /dev/net/tun (when present and unprivileged) should fail cleanly with permission/ioctl error.
	if os.Geteuid() != 0 {
		if _, err := os.Stat(defaultTUNPath); err == nil {
			dev, err := Open("tetherxtest0", 1500)
			if err == nil {
				_ = dev.Close()
				t.Skip("environment has CAP_NET_ADMIN; skipping unprivileged EPERM check")
			}
			if !errors.Is(err, os.ErrPermission) && !errors.Is(err, unix.EPERM) && !errors.Is(err, unix.EACCES) {
				t.Fatalf("expected permission error for unprivileged TUN open, got %v", err)
			}
		}
	}
}

func TestPrefixValidationAndNetlinkConversion(t *testing.T) {
	v4 := netip.MustParsePrefix("10.214.0.1/24")
	v6 := netip.MustParsePrefix("fd7e:7e40::1/64")

	if err := validateConfigurePrefixes(v4, v6); err != nil {
		t.Fatalf("expected valid dual-stack prefixes, got %v", err)
	}
	if err := validateConfigurePrefixes(v4, netip.Prefix{}); err != nil {
		t.Fatalf("expected valid IPv4-only prefix, got %v", err)
	}
	if err := validateConfigurePrefixes(netip.Prefix{}, netip.Prefix{}); err == nil {
		t.Fatal("expected error when both prefixes are invalid")
	}
	if err := validateConfigurePrefixes(v6, netip.Prefix{}); err == nil {
		t.Fatal("expected error when IPv6 prefix passed in IPv4 slot")
	}
	if err := validateConfigurePrefixes(v4, v4); err == nil {
		t.Fatal("expected error when IPv4 prefix passed in IPv6 slot")
	}

	nl4 := prefixToNetlinkAddr(v4)
	if nl4.IP.String() != "10.214.0.1" {
		t.Fatalf("expected unmasked IP 10.214.0.1, got %s", nl4.IP.String())
	}
	ones, bits := nl4.Mask.Size()
	if ones != 24 || bits != 32 {
		t.Fatalf("expected /24 IPv4 mask, got /%d (%d bits)", ones, bits)
	}

	nl6 := prefixToNetlinkAddr(v6)
	if nl6.IP.String() != "fd7e:7e40::1" {
		t.Fatalf("expected unmasked IP fd7e:7e40::1, got %s", nl6.IP.String())
	}
	ones6, bits6 := nl6.Mask.Size()
	if ones6 != 64 || bits6 != 128 {
		t.Fatalf("expected /64 IPv6 mask, got /%d (%d bits)", ones6, bits6)
	}

	// Nil/closed Device guards.
	var nilDev *Device
	if err := nilDev.Close(); err != nil {
		t.Fatalf("nil Close should return nil, got %v", err)
	}
	if err := nilDev.Configure(v4, v6); err == nil {
		t.Fatal("nil Configure should return error")
	}
}
