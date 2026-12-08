//go:build linux

// Package tun implements Linux /dev/net/tun device creation and netlink interface configuration.
package tun

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const (
	defaultTUNPath = "/dev/net/tun"
	defaultMTU     = 1500
	minMTU         = 576
	maxMTU         = 65535
)

// Device wraps an open Linux TUN network interface implementing io.ReadWriteCloser.
type Device struct {
	name      string
	mtu       int
	file      *os.File
	closeOnce sync.Once
	closeErr  error
}

// Open opens and attaches to a Linux L3 TUN interface named name with the given MTU.
// Call Configure afterwards to assign IPv4/IPv6 addresses and bring the interface up.
func Open(name string, mtu int) (*Device, error) {
	return openAt(defaultTUNPath, name, mtu)
}

func openAt(devPath, name string, mtu int) (*Device, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	if mtu == 0 {
		mtu = defaultMTU
	}
	if mtu < minMTU || mtu > maxMTU {
		return nil, fmt.Errorf("tun: invalid MTU %d (expected %d..%d)", mtu, minMTU, maxMTU)
	}

	fd, err := unix.Open(devPath, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("tun: open %s: %w", devPath, err)
	}

	ifr, err := unix.NewIfreq(name)
	if err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("tun: prepare ifreq %q: %w", name, err)
	}
	ifr.SetUint16(unix.IFF_TUN | unix.IFF_NO_PI)

	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("tun: TUNSETIFF %q: %w", name, err)
	}

	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("tun: set nonblock on %q: %w", name, err)
	}

	file := os.NewFile(uintptr(fd), ifr.Name())
	if file == nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("tun: wrap fd for %q", name)
	}

	return &Device{
		name: ifr.Name(),
		mtu:  mtu,
		file: file,
	}, nil
}

// Name returns the kernel-assigned interface name.
func (d *Device) Name() string {
	return d.name
}

// MTU returns the configured MTU for the interface.
func (d *Device) MTU() int {
	return d.mtu
}

// Read reads a single L3 IP packet from the TUN device.
func (d *Device) Read(p []byte) (int, error) {
	if d == nil || d.file == nil {
		return 0, os.ErrClosed
	}
	return d.file.Read(p)
}

// Write writes a single L3 IP packet to the TUN device.
func (d *Device) Write(p []byte) (int, error) {
	if d == nil || d.file == nil {
		return 0, os.ErrClosed
	}
	return d.file.Write(p)
}

// Close closes the TUN file descriptor, tearing down ephemeral TUN interfaces and unblocking Read.
func (d *Device) Close() error {
	if d == nil || d.file == nil {
		return nil
	}
	d.closeOnce.Do(func() {
		d.closeErr = d.file.Close()
	})
	return d.closeErr
}

// Configure assigns IPv4 and/or IPv6 interface prefixes, applies the MTU, and brings the TUN link UP.
func (d *Device) Configure(v4, v6 netip.Prefix) error {
	if d == nil || d.file == nil {
		return errors.New("tun: device is closed")
	}
	if err := validateConfigurePrefixes(v4, v6); err != nil {
		return err
	}

	link, err := netlink.LinkByName(d.name)
	if err != nil {
		return fmt.Errorf("tun: lookup link %q: %w", d.name, err)
	}
	if err := netlink.LinkSetMTU(link, d.mtu); err != nil {
		return fmt.Errorf("tun: set MTU %d on %q: %w", d.mtu, d.name, err)
	}
	if v4.IsValid() {
		if err := netlink.AddrReplace(link, prefixToNetlinkAddr(v4)); err != nil {
			return fmt.Errorf("tun: assign IPv4 %s to %q: %w", v4, d.name, err)
		}
	}
	if v6.IsValid() {
		if err := netlink.AddrReplace(link, prefixToNetlinkAddr(v6)); err != nil {
			return fmt.Errorf("tun: assign IPv6 %s to %q: %w", v6, d.name, err)
		}
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("tun: bring up %q: %w", d.name, err)
	}
	// Best-effort enable forwarding on the TUN interface so Wi-Fi hotspot or LAN
	// clients forwarding packets through the TUN gateway work cleanly.
	if v4.IsValid() {
		_ = os.WriteFile("/proc/sys/net/ipv4/conf/"+d.name+"/forwarding", []byte("1\n"), 0)
	}
	if v6.IsValid() {
		_ = os.WriteFile("/proc/sys/net/ipv6/conf/"+d.name+"/forwarding", []byte("1\n"), 0)
	}
	return nil
}

func validateName(name string) error {
	if name == "" {
		return errors.New("tun: interface name must not be empty")
	}
	if len(name) >= unix.IFNAMSIZ {
		return fmt.Errorf("tun: interface name %q exceeds %d bytes", name, unix.IFNAMSIZ-1)
	}
	if strings.ContainsAny(name, "/\x00 \t\n\r") {
		return fmt.Errorf("tun: interface name %q contains invalid characters", name)
	}
	return nil
}

func validateConfigurePrefixes(v4, v6 netip.Prefix) error {
	if !v4.IsValid() && !v6.IsValid() {
		return errors.New("tun: at least one valid IPv4 or IPv6 prefix is required")
	}
	if v4.IsValid() && !v4.Addr().Is4() {
		return fmt.Errorf("tun: expected IPv4 prefix, got %s", v4)
	}
	if v6.IsValid() && !v6.Addr().Is6() {
		return fmt.Errorf("tun: expected IPv6 prefix, got %s", v6)
	}
	return nil
}

func prefixToNetlinkAddr(p netip.Prefix) *netlink.Addr {
	addr := p.Addr().Unmap()
	ip := net.IP(addr.AsSlice())
	mask := net.CIDRMask(p.Bits(), addr.BitLen())
	return &netlink.Addr{
		IPNet: &net.IPNet{
			IP:   ip,
			Mask: mask,
		},
	}
}
