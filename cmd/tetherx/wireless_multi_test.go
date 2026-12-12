package main

import (
	"net"
	"path/filepath"
	"slices"
	"testing"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/license"
	"github.com/tetherx/tetherx/internal/netstack"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/transport"
	"github.com/tetherx/tetherx/internal/transport/wireless"
)

// Two phones over Wi-Fi with bonding on: a second paired phone must connect while the
// first is already connected, and a phone also on USB must not double up over Wi-Fi.
func TestReconcileSecondWirelessPhoneWhileFirstConnected(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Transport.Preferred = "auto"
	cfg.Network.Bonding = true
	leases, err := config.NewLeaseStore(filepath.Join(dir, "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(leases)
	d := newDaemonRuntime(cfg, config.Paths{StateDir: dir}, mgr, nil, nil, nil, nil, netstack.Config{}, "")
	d.licenseStore = license.NewUnlockedForTest()

	register := func(serial, name string, kind transport.Kind) *session.Session {
		c1, c2 := net.Pipe()
		t.Cleanup(func() {
			_ = c1.Close()
			_ = c2.Close()
		})
		s := session.New(&cliTestLink{Conn: c1, kind: kind, serial: serial}, session.Options{DeviceID: serial, DeviceName: name, Mode: "forward"})
		if err := mgr.Register(s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	register("tx-1391152034d4", "Pixel 10 Pro XL", transport.KindWireless)
	d.wirelessObserved = map[string]wireless.Peer{
		"tx-1391152034d4": {DeviceID: "tx-1391152034d4", Name: "Pixel 10 Pro XL"},
		"tx-5b2e9a01c7d3": {DeviceID: "tx-5b2e9a01c7d3", Name: "SM-S938U"},
	}

	serials := func(cands []connectCandidate) []string {
		var out []string
		for _, c := range cands {
			if c.transport != "wifi" {
				t.Fatalf("candidate %s transport %q, want wifi", c.serial, c.transport)
			}
			out = append(out, c.serial)
		}
		return out
	}

	d.devMu.Lock()
	cands, _, toClose := d.reconcileLocked(cfg)
	d.devMu.Unlock()
	if got := serials(cands); !slices.Equal(got, []string{"tx-5b2e9a01c7d3"}) || len(toClose) != 0 {
		t.Fatalf("Pixel on Wi-Fi: candidates=%v toClose=%d, want only the Galaxy", got, len(toClose))
	}

	// Galaxy also plugged in over USB (serial R5CY42PP8GB): it stays on USB, no Wi-Fi double.
	usb := register("R5CY42PP8GB", "SM-S938U", transport.KindADB)
	d.devMu.Lock()
	cands, _, toClose = d.reconcileLocked(cfg)
	d.devMu.Unlock()
	if got := serials(cands); len(got) != 0 || len(toClose) != 0 {
		t.Fatalf("Galaxy on USB: candidates=%v toClose=%d, want none", got, len(toClose))
	}
	_ = usb.Close()
}
