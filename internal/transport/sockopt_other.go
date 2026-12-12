//go:build !linux

package transport

import "net"

// LimitUnsent is a no-op outside Linux.
func LimitUnsent(c *net.TCPConn, bytes int) {}
