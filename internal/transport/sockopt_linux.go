//go:build linux

package transport

import (
	"net"

	"golang.org/x/sys/unix"
)

// LimitUnsent caps how much not-yet-sent data the kernel keeps queued on a phone
// link socket (TCP_NOTSENT_LOWAT). The session's fair scheduler decides what goes
// next; a large unsent kernel buffer behind it would be a FIFO again and add
// queueing delay for every stream. Best effort: errors are ignored.
func LimitUnsent(c *net.TCPConn, bytes int) {
	if c == nil || bytes <= 0 {
		return
	}
	rc, err := c.SyscallConn()
	if err != nil {
		return
	}
	_ = rc.Control(func(fd uintptr) {
		_ = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_NOTSENT_LOWAT, bytes)
	})
}
