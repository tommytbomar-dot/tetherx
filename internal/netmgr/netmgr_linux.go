//go:build linux

// Package netmgr manages crash-safe host default route and DNS switching for TetherX.
package netmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const (
	snapshotVersion  = 1
	defaultResolvCfg = "/etc/resolv.conf"
	cmdTimeout       = 5 * time.Second
)

// RouteSpec represents a serializable IPv4/IPv6 kernel route entry.
type RouteSpec struct {
	Family    int    `json:"family"`
	Dst       string `json:"dst,omitempty"`
	Gateway   string `json:"gateway,omitempty"`
	LinkName  string `json:"link_name,omitempty"`
	LinkIndex int    `json:"link_index,omitempty"`
	Table     int    `json:"table,omitempty"`
	Metric    int    `json:"metric,omitempty"`
	Scope     int    `json:"scope,omitempty"`
	Protocol  int    `json:"protocol,omitempty"`
}

// NMConnSnapshot stores prior NetworkManager per-connection DNS settings.
type NMConnSnapshot struct {
	UUID            string `json:"uuid"`
	Device          string `json:"device"`
	DNS             string `json:"dns,omitempty"`
	IgnoreAutoDNS   string `json:"ignore_auto_dns,omitempty"`
	DNSPriority     string `json:"dns_priority,omitempty"`
	DNSV6           string `json:"dns_v6,omitempty"`
	IgnoreAutoDNSV6 string `json:"ignore_auto_dns_v6,omitempty"`
	DNSPriorityV6   string `json:"dns_priority_v6,omitempty"`
	HasV6           bool   `json:"has_v6,omitempty"`
}

// DNSSnapshot captures pre-existing host DNS configuration for restoration.
type DNSSnapshot struct {
	Backend       string           `json:"backend"`
	Interface     string           `json:"interface,omitempty"`
	PrevServers   []string         `json:"prev_servers,omitempty"`
	PrevDomains   []string         `json:"prev_domains,omitempty"`
	NMConnections []NMConnSnapshot `json:"nm_connections,omitempty"`
	ResolvConfRaw string           `json:"resolv_conf_raw,omitempty"`
	ResolvConfSym string           `json:"resolv_conf_sym,omitempty"`
}

// StateSnapshot is persisted atomically to netstate.json before any host route or DNS mutation.
type StateSnapshot struct {
	Version    int         `json:"version"`
	CreatedAt  time.Time   `json:"created_at"`
	Interface  string      `json:"interface"`
	DNSServers []string    `json:"dns_servers,omitempty"`
	DefaultV4  *RouteSpec  `json:"default_v4,omitempty"`
	DefaultV6  *RouteSpec  `json:"default_v6,omitempty"`
	AppliedV4  []RouteSpec `json:"applied_v4,omitempty"`
	AppliedV6  []RouteSpec `json:"applied_v6,omitempty"`
	DNS        DNSSnapshot `json:"dns"`
}

// Backend abstracts OS route and DNS operations for crash-safe gateway management.
type Backend interface {
	GetDefaultRoute(family int) (*RouteSpec, error)
	SetDefaultRoute(route RouteSpec) error
	DeleteRoute(route RouteSpec) error

	DetectDNSBackend() string
	SnapshotDNS(ifName string) (DNSSnapshot, error)
	ApplyDNS(ifName string, servers []netip.Addr) error
	RestoreDNS(snap DNSSnapshot) error
}

// Manager coordinates atomic host route/DNS snapshots, gateway activation, and crash recovery.
type Manager struct {
	statePath string
	backend   Backend

	mu     sync.Mutex
	active bool
}

// New creates a Manager persisting snapshots to statePath and using backend (or LinuxBackend if nil).
func New(statePath string, backend Backend) *Manager {
	if backend == nil {
		backend = NewLinuxBackend()
	}
	return &Manager{
		statePath: statePath,
		backend:   backend,
	}
}

// EnableGateway atomically snapshots current default routes and DNS state to netstate.json,
// then routes host traffic and DNS queries through ifName.
func (m *Manager) EnableGateway(ifName string, dnsServers []netip.Addr) error {
	if strings.TrimSpace(ifName) == "" {
		return errors.New("netmgr: interface name is required")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Never overwrite an unrecovered snapshot from a prior crash.
	if _, err := os.Stat(m.statePath); err == nil {
		if _, rerr := m.recoverLocked(); rerr != nil {
			return fmt.Errorf("recover pre-existing snapshot before enabling gateway: %w", rerr)
		}
	}

	defV4, err := m.backend.GetDefaultRoute(4)
	if err != nil {
		return fmt.Errorf("snapshot default IPv4 route: %w", err)
	}
	defV6, err := m.backend.GetDefaultRoute(6)
	if err != nil {
		return fmt.Errorf("snapshot default IPv6 route: %w", err)
	}
	dnsSnap, err := m.backend.SnapshotDNS(ifName)
	if err != nil {
		return fmt.Errorf("snapshot DNS state: %w", err)
	}

	enableV6 := slices.ContainsFunc(dnsServers, func(a netip.Addr) bool {
		return a.IsValid() && a.Is6()
	})

	appliedV4 := []RouteSpec{{
		Family:   4,
		Dst:      "0.0.0.0/0",
		LinkName: ifName,
		Table:    unix.RT_TABLE_MAIN,
	}}
	var appliedV6 []RouteSpec
	if enableV6 {
		appliedV6 = []RouteSpec{{
			Family:   6,
			Dst:      "::/0",
			LinkName: ifName,
			Table:    unix.RT_TABLE_MAIN,
		}}
	}

	dnsStrings := make([]string, 0, len(dnsServers))
	for _, s := range dnsServers {
		if s.IsValid() {
			dnsStrings = append(dnsStrings, s.Unmap().String())
		}
	}

	snap := StateSnapshot{
		Version:    snapshotVersion,
		CreatedAt:  time.Now().UTC(),
		Interface:  ifName,
		DNSServers: dnsStrings,
		DefaultV4:  defV4,
		DefaultV6:  defV6,
		AppliedV4:  appliedV4,
		AppliedV6:  appliedV6,
		DNS:        dnsSnap,
	}

	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal netstate snapshot: %w", err)
	}
	if err := writeFileAtomic(m.statePath, raw, 0o600); err != nil {
		return fmt.Errorf("persist netstate snapshot %q: %w", m.statePath, err)
	}

	rollback := func(cause error) error {
		if _, rerr := m.recoverLocked(); rerr != nil {
			return fmt.Errorf("%w (rollback failed: %v)", cause, rerr)
		}
		return cause
	}

	if defV4 != nil && defV4.LinkName != ifName {
		if err := m.backend.DeleteRoute(*defV4); err != nil {
			return rollback(fmt.Errorf("remove prior IPv4 default route: %w", err))
		}
	}
	for _, r := range appliedV4 {
		if err := m.backend.SetDefaultRoute(r); err != nil {
			return rollback(fmt.Errorf("apply IPv4 default route on %s: %w", ifName, err))
		}
	}

	if enableV6 {
		if defV6 != nil && defV6.LinkName != ifName {
			if err := m.backend.DeleteRoute(*defV6); err != nil {
				return rollback(fmt.Errorf("remove prior IPv6 default route: %w", err))
			}
		}
		for _, r := range appliedV6 {
			if err := m.backend.SetDefaultRoute(r); err != nil {
				return rollback(fmt.Errorf("apply IPv6 default route on %s: %w", ifName, err))
			}
		}
	}

	if len(dnsServers) > 0 {
		if err := m.backend.ApplyDNS(ifName, dnsServers); err != nil {
			return rollback(fmt.Errorf("apply DNS on %s: %w", ifName, err))
		}
	}

	m.active = true
	return nil
}

// DisableGateway removes TetherX routes/DNS overrides and restores the snapshot from netstate.json.
func (m *Manager) DisableGateway() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, err := m.recoverLocked()
	return err
}

// RecoverIfStale checks for an unrecovered netstate.json snapshot, restores host routes and DNS,
// and deletes netstate.json. Returns true if a stale snapshot was found and cleaned up.
func (m *Manager) RecoverIfStale() (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.recoverLocked()
}

// Active reports whether EnableGateway is currently active on this Manager instance.
func (m *Manager) Active() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

func (m *Manager) recoverLocked() (bool, error) {
	raw, err := os.ReadFile(m.statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			m.active = false
			return false, nil
		}
		return false, fmt.Errorf("read netstate %q: %w", m.statePath, err)
	}

	var snap StateSnapshot
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &snap); err != nil {
			return false, fmt.Errorf("parse netstate %q: %w", m.statePath, err)
		}
	}

	var errs []error
	for _, r := range snap.AppliedV4 {
		if err := m.backend.DeleteRoute(r); err != nil {
			errs = append(errs, fmt.Errorf("delete applied IPv4 route: %w", err))
		}
	}
	for _, r := range snap.AppliedV6 {
		if err := m.backend.DeleteRoute(r); err != nil {
			errs = append(errs, fmt.Errorf("delete applied IPv6 route: %w", err))
		}
	}
	if len(errs) == 0 {
		m.active = false
	}
	if snap.DNS.Backend != "" {
		if err := m.backend.RestoreDNS(snap.DNS); err != nil {
			errs = append(errs, fmt.Errorf("restore DNS (%s): %w", snap.DNS.Backend, err))
		}
	}
	if snap.DefaultV4 != nil {
		if err := m.backend.SetDefaultRoute(*snap.DefaultV4); err != nil && !isTransientRouteRestoreErr(err) {
			errs = append(errs, fmt.Errorf("restore IPv4 default route: %w", err))
		}
	}
	if snap.DefaultV6 != nil {
		if err := m.backend.SetDefaultRoute(*snap.DefaultV6); err != nil && !isTransientV6RouteRestoreErr(err) {
			errs = append(errs, fmt.Errorf("restore IPv6 default route: %w", err))
		}
	}

	if err := errors.Join(errs...); err != nil {
		return false, err
	}
	if err := os.Remove(m.statePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("remove netstate %q: %w", m.statePath, err)
	}
	m.active = false
	return true, nil
}

// LinuxBackend implements Backend using Linux netlink and auto-detected DNS resolvers.
type LinuxBackend struct {
	resolvConfPath string
	lookPath       func(file string) (string, error)
	runCmd         func(ctx context.Context, stdin, name string, args ...string) (string, error)
}

// NewLinuxBackend constructs a production Linux Backend.
func NewLinuxBackend() *LinuxBackend {
	return &LinuxBackend{
		resolvConfPath: defaultResolvCfg,
		lookPath:       exec.LookPath,
		runCmd: func(ctx context.Context, stdin, name string, args ...string) (string, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			if stdin != "" {
				cmd.Stdin = strings.NewReader(stdin)
			}
			out, err := cmd.CombinedOutput()
			if err != nil {
				return string(out), fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
			}
			return string(out), nil
		},
	}
}

// GetDefaultRoute returns the highest-priority main-table default route for family (4 or 6), or nil if none exists.
func (b *LinuxBackend) GetDefaultRoute(family int) (*RouteSpec, error) {
	nlFamily := netlink.FAMILY_V4
	if family == 6 {
		nlFamily = netlink.FAMILY_V6
	}
	routes, err := netlink.RouteList(nil, nlFamily)
	if err != nil {
		return nil, err
	}

	var best *netlink.Route
	for i := range routes {
		r := &routes[i]
		if r.Table != 0 && r.Table != unix.RT_TABLE_MAIN {
			continue
		}
		if r.Type != 0 && r.Type != unix.RTN_UNICAST {
			continue
		}
		if !isDefaultDst(r.Dst) {
			continue
		}
		if best == nil || r.Priority < best.Priority {
			best = r
		}
	}
	if best == nil {
		return nil, nil
	}

	spec := &RouteSpec{
		Family:    family,
		LinkIndex: best.LinkIndex,
		Table:     best.Table,
		Metric:    best.Priority,
		Scope:     int(best.Scope),
		Protocol:  int(best.Protocol),
	}
	if spec.Table == 0 {
		spec.Table = unix.RT_TABLE_MAIN
	}
	if family == 6 {
		spec.Dst = "::/0"
	} else {
		spec.Dst = "0.0.0.0/0"
	}
	if best.Gw != nil {
		spec.Gateway = best.Gw.String()
	}
	if link, err := netlink.LinkByIndex(best.LinkIndex); err == nil {
		spec.LinkName = link.Attrs().Name
	}
	return spec, nil
}

// SetDefaultRoute installs or replaces a route described by spec via netlink.
func (b *LinuxBackend) SetDefaultRoute(spec RouteSpec) error {
	route, err := b.toNetlinkRoute(spec, true)
	if err != nil {
		return err
	}
	return netlink.RouteReplace(&route)
}

// DeleteRoute removes a route described by spec via netlink, ignoring missing links/routes.
func (b *LinuxBackend) DeleteRoute(spec RouteSpec) error {
	route, err := b.toNetlinkRoute(spec, false)
	if err != nil {
		var notFound netlink.LinkNotFoundError
		if errors.As(err, &notFound) {
			return nil
		}
		return err
	}
	if err := netlink.RouteDel(&route); err != nil {
		if errors.Is(err, unix.ESRCH) || errors.Is(err, unix.ENODEV) || errors.Is(err, unix.ENOENT) {
			return nil
		}
		var notFound netlink.LinkNotFoundError
		if errors.As(err, &notFound) {
			return nil
		}
		return err
	}
	return nil
}

func (b *LinuxBackend) toNetlinkRoute(spec RouteSpec, requireLink bool) (netlink.Route, error) {
	linkIdx := spec.LinkIndex
	if spec.LinkName != "" {
		link, err := netlink.LinkByName(spec.LinkName)
		if err != nil {
			if requireLink || linkIdx == 0 {
				return netlink.Route{}, err
			}
		} else {
			linkIdx = link.Attrs().Index
		}
	}

	var dstNet *net.IPNet
	dstStr := spec.Dst
	if dstStr == "" {
		if spec.Family == 6 {
			dstStr = "::/0"
		} else {
			dstStr = "0.0.0.0/0"
		}
	}
	_, dstNet, err := net.ParseCIDR(dstStr)
	if err != nil {
		return netlink.Route{}, fmt.Errorf("invalid route dst %q: %w", dstStr, err)
	}

	var gwIP net.IP
	if spec.Gateway != "" {
		gwIP = net.ParseIP(spec.Gateway)
		if gwIP == nil {
			return netlink.Route{}, fmt.Errorf("invalid route gateway %q", spec.Gateway)
		}
	}

	table := spec.Table
	if table == 0 {
		table = unix.RT_TABLE_MAIN
	}
	proto := netlink.RouteProtocol(spec.Protocol)
	if requireLink && (spec.Protocol == int(unix.RTPROT_KERNEL) || spec.Protocol == int(unix.RTPROT_RA)) {
		proto = unix.RTPROT_STATIC
	}
	nlFamily := netlink.FAMILY_V4
	if spec.Family == 6 {
		nlFamily = netlink.FAMILY_V6
	}
	return netlink.Route{
		LinkIndex: linkIdx,
		Dst:       dstNet,
		Gw:        gwIP,
		Table:     table,
		Priority:  spec.Metric,
		Scope:     netlink.Scope(spec.Scope),
		Protocol:  proto,
		Family:    nlFamily,
	}, nil
}

func isDefaultDst(dst *net.IPNet) bool {
	if dst == nil {
		return true
	}
	ones, _ := dst.Mask.Size()
	return ones == 0
}

// DetectDNSBackend selects the active Linux DNS management mechanism.
func (b *LinuxBackend) DetectDNSBackend() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if _, err := b.lookPath("resolvectl"); err == nil {
		if _, err := b.runCmd(ctx, "", "resolvectl", "status"); err == nil {
			return "systemd-resolved"
		}
	}
	if _, err := b.lookPath("nmcli"); err == nil {
		if out, err := b.runCmd(ctx, "", "nmcli", "-t", "-f", "RUNNING", "general"); err == nil {
			if strings.EqualFold(strings.TrimSpace(out), "running") {
				return "networkmanager"
			}
		}
	}
	if _, err := b.lookPath("resolvconf"); err == nil {
		return "resolvconf"
	}
	return "resolv.conf"
}

// SnapshotDNS captures pre-existing DNS settings for the detected backend.
func (b *LinuxBackend) SnapshotDNS(ifName string) (DNSSnapshot, error) {
	backend := b.DetectDNSBackend()
	snap := DNSSnapshot{
		Backend:   backend,
		Interface: ifName,
	}

	ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout)
	defer cancel()

	switch backend {
	case "systemd-resolved":
		if out, err := b.runCmd(ctx, "", "resolvectl", "dns"); err == nil {
			for _, line := range strings.Split(out, "\n") {
				line = strings.TrimSpace(line)
				if line != "" {
					snap.PrevServers = append(snap.PrevServers, line)
				}
			}
		}
	case "networkmanager":
		conns, err := b.listPhysicalNMConnections(ctx, ifName)
		if err != nil {
			return snap, err
		}
		for _, conn := range conns {
			dnsVal, _ := b.runCmd(ctx, "", "nmcli", "-g", "ipv4.dns", "connection", "show", conn.uuid)
			ignVal, _ := b.runCmd(ctx, "", "nmcli", "-g", "ipv4.ignore-auto-dns", "connection", "show", conn.uuid)
			prioVal, _ := b.runCmd(ctx, "", "nmcli", "-g", "ipv4.dns-priority", "connection", "show", conn.uuid)

			var dns6Val, ign6Val, prio6Val string
			hasV6 := false
			if conn.hasV6 {
				var err6, ign6Err error
				dns6Val, err6 = b.runCmd(ctx, "", "nmcli", "-g", "ipv6.dns", "connection", "show", conn.uuid)
				ign6Val, ign6Err = b.runCmd(ctx, "", "nmcli", "-g", "ipv6.ignore-auto-dns", "connection", "show", conn.uuid)
				prio6Val, _ = b.runCmd(ctx, "", "nmcli", "-g", "ipv6.dns-priority", "connection", "show", conn.uuid)
				hasV6 = err6 == nil && ign6Err == nil
			}
			snap.NMConnections = append(snap.NMConnections, NMConnSnapshot{
				UUID:            conn.uuid,
				Device:          conn.device,
				DNS:             strings.TrimSpace(dnsVal),
				IgnoreAutoDNS:   strings.TrimSpace(ignVal),
				DNSPriority:     strings.TrimSpace(prioVal),
				DNSV6:           strings.TrimSpace(dns6Val),
				IgnoreAutoDNSV6: strings.TrimSpace(ign6Val),
				DNSPriorityV6:   strings.TrimSpace(prio6Val),
				HasV6:           hasV6,
			})
		}
	case "resolvconf":
		// Nothing to backup separately; resolvconf tracks records per interface tag.
	case "resolv.conf":
		if target, err := os.Readlink(b.resolvConfPath); err == nil {
			snap.ResolvConfSym = target
		} else if raw, rerr := os.ReadFile(b.resolvConfPath); rerr == nil {
			snap.ResolvConfRaw = string(raw)
		} else if !errors.Is(rerr, os.ErrNotExist) {
			return snap, rerr
		}
	}
	return snap, nil
}

// ApplyDNS configures host DNS resolution to point at TetherX's servers via the active backend.
func (b *LinuxBackend) ApplyDNS(ifName string, servers []netip.Addr) error {
	if len(servers) == 0 {
		return nil
	}
	serverStrs := make([]string, 0, len(servers))
	for _, s := range servers {
		if s.IsValid() {
			serverStrs = append(serverStrs, s.Unmap().String())
		}
	}
	if len(serverStrs) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout)
	defer cancel()

	switch b.DetectDNSBackend() {
	case "systemd-resolved":
		args := append([]string{"dns", ifName}, serverStrs...)
		if _, err := b.runCmd(ctx, "", "resolvectl", args...); err != nil {
			return err
		}
		if _, err := b.runCmd(ctx, "", "resolvectl", "domain", ifName, "~."); err != nil {
			return err
		}
		if _, err := b.runCmd(ctx, "", "resolvectl", "default-route", ifName, "true"); err != nil {
			return err
		}
		return nil

	case "networkmanager":
		conns, err := b.listPhysicalNMConnections(ctx, ifName)
		if err != nil {
			return err
		}
		var v4DNS, v6DNS []string
		for _, s := range servers {
			if !s.IsValid() {
				continue
			}
			addr := s.Unmap()
			if addr.Is4() {
				v4DNS = append(v4DNS, addr.String())
			} else if addr.Is6() {
				v6DNS = append(v6DNS, addr.String())
			}
		}
		if len(v4DNS) == 0 && len(v6DNS) == 0 {
			return nil
		}
		for _, conn := range conns {
			args := []string{"connection", "modify", conn.uuid}
			if len(v4DNS) > 0 {
				args = append(args,
					"ipv4.ignore-auto-dns", "yes",
					"ipv4.dns", strings.Join(v4DNS, " "),
					"ipv4.dns-priority", "5",
				)
			}
			if len(v6DNS) > 0 && conn.hasV6 {
				args = append(args,
					"ipv6.ignore-auto-dns", "yes",
					"ipv6.dns", strings.Join(v6DNS, " "),
					"ipv6.dns-priority", "5",
				)
			}
			if len(args) == 3 {
				continue
			}
			if _, err := b.runCmd(ctx, "", "nmcli", args...); err != nil {
				return err
			}
			_, _ = b.runCmd(ctx, "", "nmcli", "device", "reapply", conn.device)
		}
		return nil

	case "resolvconf":
		var buf strings.Builder
		for _, s := range serverStrs {
			fmt.Fprintf(&buf, "nameserver %s\n", s)
		}
		_, err := b.runCmd(ctx, buf.String(), "resolvconf", "-a", ifName+".tetherx")
		return err

	default:
		var buf strings.Builder
		buf.WriteString("# Managed by TetherX (restored automatically on exit/recovery)\n")
		for _, s := range serverStrs {
			fmt.Fprintf(&buf, "nameserver %s\n", s)
		}
		if _, err := os.Readlink(b.resolvConfPath); err == nil {
			if err := os.Remove(b.resolvConfPath); err != nil {
				return err
			}
		}
		return writeFileAtomic(b.resolvConfPath, []byte(buf.String()), 0o644)
	}
}

// RestoreDNS restores host DNS configuration from snap.
func (b *LinuxBackend) RestoreDNS(snap DNSSnapshot) error {
	ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout)
	defer cancel()

	switch snap.Backend {
	case "systemd-resolved":
		if snap.Interface == "" {
			return nil
		}
		_, err := b.runCmd(ctx, "", "resolvectl", "revert", snap.Interface)
		if err != nil && (strings.Contains(err.Error(), "No such device") || strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "Unknown interface")) {
			return nil
		}
		return err

	case "networkmanager":
		var errs []error
		for _, conn := range snap.NMConnections {
			ign := conn.IgnoreAutoDNS
			if ign == "" {
				ign = "no"
			}
			prio := conn.DNSPriority
			if prio == "" {
				prio = "0"
			}
			args := []string{"connection", "modify", conn.UUID,
				"ipv4.ignore-auto-dns", ign,
				"ipv4.dns", conn.DNS,
				"ipv4.dns-priority", prio}
			if conn.HasV6 {
				ign6 := conn.IgnoreAutoDNSV6
				if ign6 == "" {
					ign6 = "no"
				}
				prio6 := conn.DNSPriorityV6
				if prio6 == "" {
					prio6 = "0"
				}
				args = append(args,
					"ipv6.ignore-auto-dns", ign6,
					"ipv6.dns", conn.DNSV6,
					"ipv6.dns-priority", prio6,
				)
			}
			if _, err := b.runCmd(ctx, "", "nmcli", args...); err != nil {
				if isMissingNMConnectionErr(err) {
					continue
				}
				errs = append(errs, err)
				continue
			}
			_, _ = b.runCmd(ctx, "", "nmcli", "device", "reapply", conn.Device)
		}
		return errors.Join(errs...)

	case "resolvconf":
		if snap.Interface == "" {
			return nil
		}
		_, err := b.runCmd(ctx, "", "resolvconf", "-d", snap.Interface+".tetherx")
		if err != nil && strings.Contains(err.Error(), "not found") {
			return nil
		}
		return err

	case "resolv.conf":
		if snap.ResolvConfSym != "" {
			_ = os.Remove(b.resolvConfPath)
			return os.Symlink(snap.ResolvConfSym, b.resolvConfPath)
		}
		if snap.ResolvConfRaw != "" {
			return writeFileAtomic(b.resolvConfPath, []byte(snap.ResolvConfRaw), 0o644)
		}
		return nil

	default:
		return nil
	}
}

type nmConnInfo struct {
	uuid   string
	device string
	hasV6  bool
}

func (b *LinuxBackend) listPhysicalNMConnections(ctx context.Context, ifName string) ([]nmConnInfo, error) {
	out, err := b.runCmd(ctx, "", "nmcli", "-t", "-f", "UUID,DEVICE", "connection", "show", "--active")
	if err != nil {
		return nil, err
	}
	var conns []nmConnInfo
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		uuid := strings.TrimSpace(parts[0])
		dev := strings.TrimSpace(parts[1])
		if uuid == "" || dev == "" || dev == ifName || isVirtualNMDevice(dev) {
			continue
		}
		hasV6 := true
		if methodOut, merr := b.runCmd(ctx, "", "nmcli", "-g", "ipv6.method", "connection", "show", uuid); merr == nil {
			method := strings.ToLower(strings.TrimSpace(methodOut))
			if method == "disabled" || method == "ignore" {
				hasV6 = false
			}
		}
		conns = append(conns, nmConnInfo{
			uuid:   uuid,
			device: dev,
			hasV6:  hasV6,
		})
	}
	return conns, nil
}

func isVirtualNMDevice(dev string) bool {
	if dev == "lo" {
		return true
	}
	for _, prefix := range []string{"docker", "virbr", "br-", "veth", "tun", "tap", "tetherx", "wg", "tailscale"} {
		if strings.HasPrefix(dev, prefix) {
			return true
		}
	}
	return false
}

func isTransientV6RouteRestoreErr(err error) bool {
	if isTransientRouteRestoreErr(err) {
		return true
	}
	return errors.Is(err, unix.EACCES) ||
		errors.Is(err, unix.EAFNOSUPPORT) ||
		errors.Is(err, unix.EINVAL)
}

func isTransientRouteRestoreErr(err error) bool {
	if err == nil {
		return false
	}
	var notFound netlink.LinkNotFoundError
	if errors.As(err, &notFound) {
		return true
	}
	for _, target := range []error{
		unix.ENODEV,
		unix.ENETDOWN,
		unix.ENETUNREACH,
		unix.EHOSTUNREACH,
		unix.ENXIO,
		unix.ESRCH,
		unix.ENOENT,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func isMissingNMConnectionErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unknown connection") ||
		strings.Contains(msg, "not found") ||
		strings.Contains(msg, "not active")
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory %q: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %q: %w", dir, err)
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
