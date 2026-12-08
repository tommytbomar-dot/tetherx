//go:build linux

package netmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

type mockBackend struct {
	defaultV4 *RouteSpec
	defaultV6 *RouteSpec
	routes    []RouteSpec

	dnsBackend string
	dnsSnap    DNSSnapshot
	appliedDNS []netip.Addr
	dnsActive  bool

	calls          []string
	failSetRoute   error
	failSetRouteFn func(RouteSpec) error
	failApplyDNS   error
}

func (m *mockBackend) GetDefaultRoute(family int) (*RouteSpec, error) {
	m.calls = append(m.calls, "GetDefaultRoute")
	switch family {
	case 4:
		if m.defaultV4 == nil {
			return nil, nil
		}
		cp := *m.defaultV4
		return &cp, nil
	case 6:
		if m.defaultV6 == nil {
			return nil, nil
		}
		cp := *m.defaultV6
		return &cp, nil
	default:
		return nil, nil
	}
}

func (m *mockBackend) SetDefaultRoute(route RouteSpec) error {
	m.calls = append(m.calls, "SetDefaultRoute:"+route.LinkName)
	if m.failSetRouteFn != nil {
		if err := m.failSetRouteFn(route); err != nil {
			return err
		}
	}
	if m.failSetRoute != nil {
		return m.failSetRoute
	}
	if route.Family == 4 {
		cp := route
		m.defaultV4 = &cp
	} else if route.Family == 6 {
		cp := route
		m.defaultV6 = &cp
	}
	m.routes = append(m.routes, route)
	return nil
}

func (m *mockBackend) DeleteRoute(route RouteSpec) error {
	m.calls = append(m.calls, "DeleteRoute:"+route.LinkName)
	if route.Family == 4 && m.defaultV4 != nil && m.defaultV4.LinkName == route.LinkName {
		m.defaultV4 = nil
	}
	if route.Family == 6 && m.defaultV6 != nil && m.defaultV6.LinkName == route.LinkName {
		m.defaultV6 = nil
	}
	m.routes = slices.DeleteFunc(m.routes, func(r RouteSpec) bool {
		return r.Family == route.Family && r.Dst == route.Dst && r.LinkName == route.LinkName
	})
	return nil
}

func (m *mockBackend) DetectDNSBackend() string {
	return m.dnsBackend
}

func (m *mockBackend) SnapshotDNS(ifName string) (DNSSnapshot, error) {
	m.calls = append(m.calls, "SnapshotDNS:"+ifName)
	snap := m.dnsSnap
	if snap.Backend == "" {
		snap.Backend = m.dnsBackend
	}
	if snap.Interface == "" {
		snap.Interface = ifName
	}
	return snap, nil
}

func (m *mockBackend) ApplyDNS(ifName string, servers []netip.Addr) error {
	m.calls = append(m.calls, "ApplyDNS:"+ifName)
	if m.failApplyDNS != nil {
		return m.failApplyDNS
	}
	m.appliedDNS = append([]netip.Addr(nil), servers...)
	m.dnsActive = true
	return nil
}

func (m *mockBackend) RestoreDNS(snap DNSSnapshot) error {
	m.calls = append(m.calls, "RestoreDNS:"+snap.Backend)
	m.appliedDNS = nil
	m.dnsActive = false
	return nil
}

func TestNetMgrRecoverFromStaleSnapshot(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "netstate.json")

	origV4 := RouteSpec{
		Family:   4,
		Dst:      "0.0.0.0/0",
		Gateway:  "192.168.1.1",
		LinkName: "wlan0",
		Metric:   600,
	}
	origV6 := RouteSpec{
		Family:   6,
		Dst:      "::/0",
		Gateway:  "fe80::1",
		LinkName: "wlan0",
		Metric:   600,
	}

	mb := &mockBackend{
		defaultV4:  &origV4,
		defaultV6:  &origV6,
		dnsBackend: "systemd-resolved",
		dnsSnap: DNSSnapshot{
			Backend:     "systemd-resolved",
			Interface:   "tetherx0",
			PrevServers: []string{"1.1.1.1"},
		},
	}

	mgr1 := New(statePath, mb)
	dnsServers := []netip.Addr{
		netip.MustParseAddr("10.214.0.1"),
		netip.MustParseAddr("fd7e:7e40::1"),
	}
	if err := mgr1.EnableGateway("tetherx0", dnsServers); err != nil {
		t.Fatalf("EnableGateway failed: %v", err)
	}

	// Verify netstate.json was written atomically before/during EnableGateway with original state.
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("expected netstate.json at %s: %v", statePath, err)
	}
	var snap StateSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("unmarshal netstate.json: %v", err)
	}
	if snap.DefaultV4 == nil || snap.DefaultV4.Gateway != "192.168.1.1" || snap.DefaultV4.LinkName != "wlan0" {
		t.Fatalf("snapshot missing original v4 default route: %+v", snap.DefaultV4)
	}
	if snap.DefaultV6 == nil || snap.DefaultV6.Gateway != "fe80::1" || snap.DefaultV6.LinkName != "wlan0" {
		t.Fatalf("snapshot missing original v6 default route: %+v", snap.DefaultV6)
	}
	if snap.DNS.Backend != "systemd-resolved" {
		t.Fatalf("snapshot missing DNS backend: %+v", snap.DNS)
	}
	if mb.defaultV4 == nil || mb.defaultV4.LinkName != "tetherx0" {
		t.Fatalf("expected active default v4 route on tetherx0, got %+v", mb.defaultV4)
	}
	if !mb.dnsActive {
		t.Fatal("expected DNS to be active after EnableGateway")
	}

	// Simulate ungraceful crash (no DisableGateway called) and new Manager startup.
	mgr2 := New(statePath, mb)
	recovered, err := mgr2.RecoverIfStale()
	if err != nil {
		t.Fatalf("RecoverIfStale failed: %v", err)
	}
	if !recovered {
		t.Fatal("expected RecoverIfStale to report recovered=true")
	}
	if _, err := os.Stat(statePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected netstate.json to be removed after recovery, stat err=%v", err)
	}
	if mb.defaultV4 == nil || !reflect.DeepEqual(*mb.defaultV4, origV4) {
		t.Fatalf("expected original v4 default route restored, got %+v", mb.defaultV4)
	}
	if mb.defaultV6 == nil || !reflect.DeepEqual(*mb.defaultV6, origV6) {
		t.Fatalf("expected original v6 default route restored, got %+v", mb.defaultV6)
	}
	if mb.dnsActive {
		t.Fatal("expected DNS to be restored/inactive after RecoverIfStale")
	}
}

func TestNetMgrEnableDisableLifecycleAndRollback(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "netstate.json")

	origV4 := RouteSpec{
		Family:   4,
		Dst:      "0.0.0.0/0",
		Gateway:  "10.0.0.1",
		LinkName: "eth0",
	}
	mb := &mockBackend{
		defaultV4:  &origV4,
		dnsBackend: "resolv.conf",
		dnsSnap: DNSSnapshot{
			Backend:       "resolv.conf",
			ResolvConfRaw: "nameserver 9.9.9.9\n",
		},
	}

	mgr := New(statePath, mb)
	if rec, err := mgr.RecoverIfStale(); err != nil || rec {
		t.Fatalf("expected clean RecoverIfStale on empty state, got rec=%v err=%v", rec, err)
	}

	if err := mgr.EnableGateway("tetherx0", []netip.Addr{netip.MustParseAddr("10.214.0.1")}); err != nil {
		t.Fatalf("EnableGateway failed: %v", err)
	}
	if err := mgr.DisableGateway(); err != nil {
		t.Fatalf("DisableGateway failed: %v", err)
	}
	if _, err := os.Stat(statePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected netstate.json removed on DisableGateway, got %v", err)
	}
	if mb.defaultV4 == nil || mb.defaultV4.LinkName != "eth0" {
		t.Fatalf("expected eth0 route restored, got %+v", mb.defaultV4)
	}

	// Failure during ApplyDNS must roll back routes and remove netstate.json.
	mb.failApplyDNS = errors.New("dns boom")
	if err := mgr.EnableGateway("tetherx0", []netip.Addr{netip.MustParseAddr("10.214.0.1")}); err == nil {
		t.Fatal("expected EnableGateway error on ApplyDNS failure")
	}
	if _, err := os.Stat(statePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected netstate.json cleaned up after rollback, got %v", err)
	}
	if mb.defaultV4 == nil || mb.defaultV4.LinkName != "eth0" {
		t.Fatalf("expected eth0 route rolled back after DNS failure, got %+v", mb.defaultV4)
	}
}

func TestLinuxBackendDetectDNSAndResolvConfBackupRestore(t *testing.T) {
	// 1. Verify detection order: systemd-resolved -> networkmanager -> resolvconf -> resolv.conf
	cases := []struct {
		name   string
		bins   map[string]bool
		nmOut  string
		expect string
	}{
		{name: "systemd-resolved", bins: map[string]bool{"resolvectl": true, "nmcli": true}, expect: "systemd-resolved"},
		{name: "networkmanager", bins: map[string]bool{"nmcli": true, "resolvconf": true}, nmOut: "running\n", expect: "networkmanager"},
		{name: "resolvconf", bins: map[string]bool{"resolvconf": true}, expect: "resolvconf"},
		{name: "fallback-resolv-conf", bins: map[string]bool{}, expect: "resolv.conf"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lb := &LinuxBackend{
				resolvConfPath: filepath.Join(t.TempDir(), "resolv.conf"),
				lookPath: func(file string) (string, error) {
					if tc.bins[file] {
						return "/usr/bin/" + file, nil
					}
					return "", errors.New("not found")
				},
				runCmd: func(_ context.Context, _ string, name string, _ ...string) (string, error) {
					if name == "nmcli" {
						return tc.nmOut, nil
					}
					return "ok", nil
				},
			}
			if got := lb.DetectDNSBackend(); got != tc.expect {
				t.Fatalf("DetectDNSBackend() = %q, want %q", got, tc.expect)
			}
		})
	}

	// 2. Verify regular /etc/resolv.conf backup & restore
	dir := t.TempDir()
	resolvPath := filepath.Join(dir, "resolv.conf")
	origContent := "nameserver 8.8.8.8\nsearch lan\n"
	if err := os.WriteFile(resolvPath, []byte(origContent), 0o644); err != nil {
		t.Fatal(err)
	}
	lb := &LinuxBackend{
		resolvConfPath: resolvPath,
		lookPath:       func(string) (string, error) { return "", errors.New("not found") },
		runCmd:         func(context.Context, string, string, ...string) (string, error) { return "", nil },
	}
	snap, err := lb.SnapshotDNS("tetherx0")
	if err != nil {
		t.Fatalf("SnapshotDNS failed: %v", err)
	}
	if err := lb.ApplyDNS("tetherx0", []netip.Addr{netip.MustParseAddr("10.214.0.1")}); err != nil {
		t.Fatalf("ApplyDNS failed: %v", err)
	}
	modified, _ := os.ReadFile(resolvPath)
	if !strings.Contains(string(modified), "nameserver 10.214.0.1") {
		t.Fatalf("expected 10.214.0.1 in resolv.conf, got:\n%s", string(modified))
	}
	if err := lb.RestoreDNS(snap); err != nil {
		t.Fatalf("RestoreDNS failed: %v", err)
	}
	restored, _ := os.ReadFile(resolvPath)
	if string(restored) != origContent {
		t.Fatalf("expected original resolv.conf restored, got %q", string(restored))
	}

	// 3. Verify symlink /etc/resolv.conf backup & restore
	symDir := t.TempDir()
	symTarget := filepath.Join(symDir, "stub-resolv.conf")
	if err := os.WriteFile(symTarget, []byte("nameserver 127.0.0.53\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	symResolv := filepath.Join(symDir, "resolv.conf")
	if err := os.Symlink(symTarget, symResolv); err != nil {
		t.Fatal(err)
	}
	lbSym := &LinuxBackend{
		resolvConfPath: symResolv,
		lookPath:       func(string) (string, error) { return "", errors.New("not found") },
		runCmd:         func(context.Context, string, string, ...string) (string, error) { return "", nil },
	}
	symSnap, err := lbSym.SnapshotDNS("tetherx0")
	if err != nil {
		t.Fatalf("SnapshotDNS symlink failed: %v", err)
	}
	if err := lbSym.ApplyDNS("tetherx0", []netip.Addr{netip.MustParseAddr("10.214.0.1")}); err != nil {
		t.Fatalf("ApplyDNS symlink failed: %v", err)
	}
	if err := lbSym.RestoreDNS(symSnap); err != nil {
		t.Fatalf("RestoreDNS symlink failed: %v", err)
	}
	gotLink, err := os.Readlink(symResolv)
	if err != nil || gotLink != symTarget {
		t.Fatalf("expected symlink restored to %q, got %q (err=%v)", symTarget, gotLink, err)
	}
}

func TestLinuxBackendNetworkManagerDualStackDNS(t *testing.T) {
	var recorded [][]string
	lb := &LinuxBackend{
		resolvConfPath: filepath.Join(t.TempDir(), "resolv.conf"),
		lookPath: func(file string) (string, error) {
			if file == "nmcli" {
				return "/usr/bin/nmcli", nil
			}
			return "", errors.New("not found")
		},
		runCmd: func(_ context.Context, _ string, name string, args ...string) (string, error) {
			recorded = append(recorded, append([]string{name}, args...))
			if name != "nmcli" {
				return "", errors.New("unexpected binary")
			}
			if len(args) >= 3 && args[0] == "-t" && args[1] == "-f" && args[2] == "RUNNING" {
				return "running\n", nil
			}
			if len(args) >= 4 && args[0] == "-t" && args[2] == "UUID,DEVICE" {
				return "uuid-wlan0:wlan0\nuuid-lo:lo\n", nil
			}
			if len(args) >= 4 && args[0] == "-g" && args[2] == "connection" && args[3] == "show" {
				switch args[1] {
				case "ipv4.dns":
					return "192.168.1.1\n", nil
				case "ipv4.ignore-auto-dns":
					return "no\n", nil
				case "ipv4.dns-priority":
					return "100\n", nil
				case "ipv6.dns":
					return "fe80::1\n", nil
				case "ipv6.ignore-auto-dns":
					return "no\n", nil
				case "ipv6.dns-priority":
					return "100\n", nil
				}
			}
			return "", nil
		},
	}

	snap, err := lb.SnapshotDNS("tetherx0")
	if err != nil {
		t.Fatalf("SnapshotDNS failed: %v", err)
	}
	if snap.Backend != "networkmanager" || len(snap.NMConnections) != 1 {
		t.Fatalf("unexpected NM snapshot: %+v", snap)
	}
	connSnap := snap.NMConnections[0]
	if !connSnap.HasV6 || connSnap.DNS != "192.168.1.1" || connSnap.DNSV6 != "fe80::1" {
		t.Fatalf("unexpected NM connection snapshot: %+v", connSnap)
	}

	recorded = nil
	if err := lb.ApplyDNS("tetherx0", []netip.Addr{
		netip.MustParseAddr("10.214.0.1"),
		netip.MustParseAddr("fd7e:7e40::1"),
	}); err != nil {
		t.Fatalf("ApplyDNS dual-stack failed: %v", err)
	}

	var modifyArgs []string
	for _, cmd := range recorded {
		if len(cmd) >= 4 && cmd[0] == "nmcli" && cmd[1] == "connection" && cmd[2] == "modify" {
			modifyArgs = cmd[4:]
			break
		}
	}
	if len(modifyArgs) == 0 {
		t.Fatalf("expected nmcli connection modify call, recorded=%v", recorded)
	}
	kv := make(map[string]string)
	for i := 0; i+1 < len(modifyArgs); i += 2 {
		kv[modifyArgs[i]] = modifyArgs[i+1]
	}
	if kv["ipv4.dns"] != "10.214.0.1" {
		t.Fatalf("expected ipv4.dns to contain only IPv4 address, got %q", kv["ipv4.dns"])
	}
	if kv["ipv6.dns"] != "fd7e:7e40::1" {
		t.Fatalf("expected ipv6.dns to contain only IPv6 address, got %q", kv["ipv6.dns"])
	}
	if kv["ipv4.ignore-auto-dns"] != "yes" || kv["ipv6.ignore-auto-dns"] != "yes" {
		t.Fatalf("expected ignore-auto-dns=yes for both families, got %+v", kv)
	}

	recorded = nil
	if err := lb.RestoreDNS(snap); err != nil {
		t.Fatalf("RestoreDNS failed: %v", err)
	}
	var restoreArgs []string
	for _, cmd := range recorded {
		if len(cmd) >= 4 && cmd[0] == "nmcli" && cmd[1] == "connection" && cmd[2] == "modify" {
			restoreArgs = cmd[4:]
			break
		}
	}
	rkv := make(map[string]string)
	for i := 0; i+1 < len(restoreArgs); i += 2 {
		rkv[restoreArgs[i]] = restoreArgs[i+1]
	}
	if rkv["ipv4.dns"] != "192.168.1.1" || rkv["ipv6.dns"] != "fe80::1" || rkv["ipv4.dns-priority"] != "100" || rkv["ipv6.dns-priority"] != "100" {
		t.Fatalf("expected restored IPv4 and IPv6 NM settings, got %+v", rkv)
	}

	// Verify IPv4-only ApplyDNS does not send ipv6.dns arguments.
	recorded = nil
	if err := lb.ApplyDNS("tetherx0", []netip.Addr{netip.MustParseAddr("10.214.0.1")}); err != nil {
		t.Fatalf("ApplyDNS IPv4-only failed: %v", err)
	}
	for _, cmd := range recorded {
		if len(cmd) >= 4 && cmd[0] == "nmcli" && cmd[1] == "connection" && cmd[2] == "modify" {
			joined := strings.Join(cmd, " ")
			if strings.Contains(joined, "ipv6.") {
				t.Fatalf("expected no ipv6.* settings for IPv4-only ApplyDNS, got %s", joined)
			}
		}
	}
}

func TestNetMgrRecoverLockedTransientAndFatalErrors(t *testing.T) {
	origV4 := RouteSpec{Family: 4, Dst: "0.0.0.0/0", Gateway: "192.168.1.1", LinkName: "wlan0"}
	origV6 := RouteSpec{Family: 6, Dst: "::/0", Gateway: "fe80::1", LinkName: "wlan0"}

	transientErrs := []struct {
		name string
		err  error
	}{
		{name: "LinkNotFoundError", err: netlink.LinkNotFoundError{}},
		{name: "ENODEV", err: unix.ENODEV},
		{name: "ENETUNREACH", err: unix.ENETUNREACH},
	}

	for _, tc := range transientErrs {
		t.Run("transient_"+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			statePath := filepath.Join(dir, "netstate.json")

			mb := &mockBackend{
				defaultV4:  &origV4,
				defaultV6:  &origV6,
				dnsBackend: "systemd-resolved",
				dnsSnap:    DNSSnapshot{Backend: "systemd-resolved", Interface: "tetherx0"},
			}
			mgr := New(statePath, mb)
			if err := mgr.EnableGateway("tetherx0", []netip.Addr{netip.MustParseAddr("10.214.0.1")}); err != nil {
				t.Fatalf("EnableGateway failed: %v", err)
			}

			// Simulate vanished interface / unreachable gateway on route restore.
			mb.failSetRoute = tc.err
			recovered, err := mgr.RecoverIfStale()
			if err != nil {
				t.Fatalf("expected transient route restore error %v to be ignored, got err=%v", tc.err, err)
			}
			if !recovered {
				t.Fatal("expected recovered=true")
			}
			if _, statErr := os.Stat(statePath); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("expected netstate.json removed on transient restore error, stat err=%v", statErr)
			}
			if mb.dnsActive {
				t.Fatal("expected DNS to be restored even when route restore returned transient error")
			}
		})
	}

	fatalErrs := []struct {
		name string
		err  error
	}{
		{name: "ErrPermission", err: os.ErrPermission},
		{name: "EPERM", err: unix.EPERM},
	}

	for _, tc := range fatalErrs {
		t.Run("fatal_"+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			statePath := filepath.Join(dir, "netstate.json")

			mb := &mockBackend{
				defaultV4:  &origV4,
				dnsBackend: "systemd-resolved",
				dnsSnap:    DNSSnapshot{Backend: "systemd-resolved", Interface: "tetherx0"},
			}
			mgr := New(statePath, mb)
			if err := mgr.EnableGateway("tetherx0", []netip.Addr{netip.MustParseAddr("10.214.0.1")}); err != nil {
				t.Fatalf("EnableGateway failed: %v", err)
			}

			mb.failSetRoute = tc.err
			recovered, err := mgr.RecoverIfStale()
			if err == nil {
				t.Fatalf("expected RecoverIfStale to fail on %v", tc.err)
			}
			if recovered {
				t.Fatal("expected recovered=false on fatal error")
			}
			if _, statErr := os.Stat(statePath); statErr != nil {
				t.Fatalf("expected netstate.json preserved on fatal error, stat err=%v", statErr)
			}
		})
	}
}

func TestLinuxBackendNetworkManagerSkipsDisabledIPv6VirtualIfsAndMissingConnRestore(t *testing.T) {
	var recorded [][]string
	lb := &LinuxBackend{
		resolvConfPath: filepath.Join(t.TempDir(), "resolv.conf"),
		lookPath: func(file string) (string, error) {
			if file == "nmcli" {
				return "/usr/bin/nmcli", nil
			}
			return "", errors.New("not found")
		},
		runCmd: func(_ context.Context, _ string, name string, args ...string) (string, error) {
			recorded = append(recorded, append([]string{name}, args...))
			if name != "nmcli" {
				return "", errors.New("unexpected binary")
			}
			if len(args) >= 3 && args[0] == "-t" && args[1] == "-f" && args[2] == "RUNNING" {
				return "running\n", nil
			}
			if len(args) >= 4 && args[0] == "-t" && args[2] == "UUID,DEVICE" {
				return "uuid-wlan0:wlan0\nuuid-docker0:docker0\nuuid-virbr0:virbr0\nuuid-tetherx:tetherx0\n", nil
			}
			if len(args) >= 4 && args[0] == "-g" && args[2] == "connection" && args[3] == "show" {
				switch args[1] {
				case "ipv6.method":
					return "disabled\n", nil
				case "ipv4.dns":
					return "192.168.1.1\n", nil
				case "ipv4.ignore-auto-dns":
					return "no\n", nil
				case "ipv4.dns-priority":
					return "100\n", nil
				case "ipv6.dns", "ipv6.ignore-auto-dns", "ipv6.dns-priority":
					return "", errors.New("should not query ipv6 DNS fields when ipv6.method=disabled")
				}
			}
			if len(args) >= 4 && args[0] == "connection" && args[1] == "modify" && args[2] == "uuid-vanished" {
				return "", errors.New("nmcli connection modify uuid-vanished: exit status 10 (Error: Unknown connection 'uuid-vanished'.)")
			}
			return "", nil
		},
	}

	snap, err := lb.SnapshotDNS("tetherx0")
	if err != nil {
		t.Fatalf("SnapshotDNS failed: %v", err)
	}
	if len(snap.NMConnections) != 1 || snap.NMConnections[0].Device != "wlan0" {
		t.Fatalf("expected only physical wlan0 (skipping docker0, virbr0, tetherx0), got %+v", snap.NMConnections)
	}
	if snap.NMConnections[0].HasV6 {
		t.Fatalf("expected HasV6=false when ipv6.method=disabled, got %+v", snap.NMConnections[0])
	}

	recorded = nil
	if err := lb.ApplyDNS("tetherx0", []netip.Addr{
		netip.MustParseAddr("10.214.0.1"),
		netip.MustParseAddr("fd7e:7e40::1"),
	}); err != nil {
		t.Fatalf("ApplyDNS failed: %v", err)
	}

	var modCmds [][]string
	for _, cmd := range recorded {
		if len(cmd) >= 4 && cmd[0] == "nmcli" && cmd[1] == "connection" && cmd[2] == "modify" {
			modCmds = append(modCmds, cmd)
		}
	}
	if len(modCmds) != 1 || modCmds[0][3] != "uuid-wlan0" {
		t.Fatalf("expected exactly one modify for uuid-wlan0, got %v", modCmds)
	}
	joined := strings.Join(modCmds[0], " ")
	if strings.Contains(joined, "ipv6.") {
		t.Fatalf("expected no ipv6.* settings when ipv6.method=disabled, got %s", joined)
	}

	// RestoreDNS must ignore missing/unknown NM connections so stale recovery succeeds.
	err = lb.RestoreDNS(DNSSnapshot{
		Backend: "networkmanager",
		NMConnections: []NMConnSnapshot{
			{UUID: "uuid-vanished", Device: "wlan0"},
		},
	})
	if err != nil {
		t.Fatalf("expected RestoreDNS to ignore unknown NM connection, got %v", err)
	}
}

func TestDisableGatewayIgnoresIPv6EACCESRestoreAndAllowsReconnect(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "netstate.json")

	origV4 := RouteSpec{
		Family:   4,
		Dst:      "0.0.0.0/0",
		Gateway:  "10.139.255.166",
		LinkName: "wlan0",
	}
	origV6 := RouteSpec{
		Family:   6,
		Dst:      "::/0",
		Gateway:  "fe80::1",
		LinkName: "wlan0",
		Protocol: int(unix.RTPROT_RA),
	}
	mb := &mockBackend{
		defaultV4:  &origV4,
		defaultV6:  &origV6,
		dnsBackend: "resolv.conf",
		dnsSnap: DNSSnapshot{
			Backend:       "resolv.conf",
			ResolvConfRaw: "nameserver 127.0.0.53\n",
		},
		failSetRouteFn: func(r RouteSpec) error {
			if r.Family == 6 && r.LinkName == "wlan0" {
				return unix.EACCES
			}
			return nil
		},
	}

	mgr := New(statePath, mb)
	dnsServers := []netip.Addr{
		netip.MustParseAddr("10.214.0.2"),
		netip.MustParseAddr("fd7e:7e40::2"),
	}
	if err := mgr.EnableGateway("tetherx0", dnsServers); err != nil {
		t.Fatalf("EnableGateway failed: %v", err)
	}
	if err := mgr.DisableGateway(); err != nil {
		t.Fatalf("expected DisableGateway to ignore transient IPv6 EACCES restore error, got: %v", err)
	}
	if mgr.Active() {
		t.Fatal("expected mgr.Active() == false after DisableGateway")
	}
	if _, err := os.Stat(statePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected netstate.json removed after DisableGateway, got %v", err)
	}
	if err := mgr.EnableGateway("tetherx0", dnsServers); err != nil {
		t.Fatalf("expected subsequent EnableGateway after Hotspot switch to succeed, got: %v", err)
	}
	if !mgr.Active() {
		t.Fatal("expected mgr.Active() == true after reconnect")
	}
}


