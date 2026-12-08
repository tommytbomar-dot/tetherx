//go:build !linux

// Package tun provides non-Linux stubs; system-wide TUN is Linux-only while Windows/macOS use native Desktop Auto-Proxy + SOCKS5/HTTP.
package tun

import (
	"errors"
	"net/netip"
)

var errUnsupportedOS = errors.New("system TUN interface is Linux-only; using native Auto-Proxy + SOCKS5/HTTP")

// Device represents an L3 TUN interface handle.
type Device struct {
	name string
}

// Open returns an unsupported-OS error on Windows and macOS so the daemon gracefully uses Desktop Auto-Proxy + SOCKS5/HTTP.
func Open(name string, mtu int) (*Device, error) {
	return nil, errUnsupportedOS
}

// Name returns the TUN interface name.
func (d *Device) Name() string {
	if d == nil {
		return ""
	}
	return d.name
}

// MTU returns the configured MTU for the interface.
func (d *Device) MTU() int {
	if d == nil {
		return 0
	}
	return 1500
}

// Configure returns an unsupported-OS error on non-Linux hosts.
func (d *Device) Configure(v4, v6 netip.Prefix) error {
	return errUnsupportedOS
}

// Read returns an unsupported-OS error on non-Linux hosts.
func (d *Device) Read(_ []byte) (int, error) {
	return 0, errUnsupportedOS
}

// Write returns an unsupported-OS error on non-Linux hosts.
func (d *Device) Write(_ []byte) (int, error) {
	return 0, errUnsupportedOS
}

// Close closes the device handle.
func (d *Device) Close() error {
	return nil
}
