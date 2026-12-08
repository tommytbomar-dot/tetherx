//go:build !linux

// Package netmgr provides non-Linux gateway manager stubs; Windows and macOS use native Desktop Auto-Proxy + SOCKS5/HTTP.
package netmgr

import "net/netip"

// RouteSpec describes an OS route entry.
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

// DNSSnapshot preserves DNS settings before gateway activation.
type DNSSnapshot struct {
	Backend     string   `json:"backend"`
	Interface   string   `json:"interface,omitempty"`
	PrevServers []string `json:"prev_servers,omitempty"`
}

// Backend abstracts OS route and DNS operations.
type Backend interface {
	GetDefaultRoute(family int) (*RouteSpec, error)
	SetDefaultRoute(route RouteSpec) error
	DeleteRoute(route RouteSpec) error
	DetectDNSBackend() string
	SnapshotDNS(ifName string) (DNSSnapshot, error)
	ApplyDNS(ifName string, servers []netip.Addr) error
	RestoreDNS(snap DNSSnapshot) error
}

// Manager is a no-op gateway manager stub on non-Linux platforms.
type Manager struct{}

// New constructs a non-Linux Manager stub.
func New(_ string, _ Backend) *Manager {
	return &Manager{}
}

// Active reports false on non-Linux platforms.
func (m *Manager) Active() bool { return false }

// EnableGateway is a no-op on non-Linux platforms.
func (m *Manager) EnableGateway(_ string, _ []netip.Addr) error { return nil }

// DisableGateway is a no-op on non-Linux platforms.
func (m *Manager) DisableGateway() error { return nil }

// RecoverIfStale is a no-op on non-Linux platforms.
func (m *Manager) RecoverIfStale() (bool, error) { return false, nil }
