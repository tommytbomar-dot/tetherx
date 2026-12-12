//go:build linux

package failover

import (
	"syscall"
)

// bindControl binds the probe socket to iface. Since Linux 5.7 this needs no
// CAP_NET_RAW for a socket not yet bound to a device (socket(7)).
func bindControl(iface string) func(network, address string, c syscall.RawConn) error {
	if iface == "" {
		return nil
	}
	return func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, iface)
		}); err != nil {
			return err
		}
		return serr
	}
}
