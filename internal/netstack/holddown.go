package netstack

import (
	"errors"
	"io"
	"net"
	"net/netip"

	"gvisor.dev/gvisor/pkg/tcpip"

	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/uplink"
)

// SetUplinkGate installs the hold-down waiting room: while it is open and no phone
// is connected, new forwarded TCP connections wait for a phone (their SYN-ACK is
// delayed) instead of being reset at once. nil restores fail-fast behavior.
func (s *Stack) SetUplinkGate(g *uplink.Gate) {
	s.uplinkGate.Store(g)
}

func (s *Stack) hasForwardUplink() bool {
	return s.mgr != nil && s.mgr.PrimaryForward() != nil
}

// dialForwardHeld is DialForward plus the hold-down: with no phone it waits (bounded,
// capped) for one, and retries once if the phone vanished during the dial.
func (s *Stack) dialForwardHeld(dst netip.AddrPort) (net.Conn, *session.Session, error) {
	gate := s.uplinkGate.Load()
	for attempt := 0; ; attempt++ {
		if gate != nil && !s.hasForwardUplink() {
			if err := gate.Wait(s.ctx, s.hasForwardUplink); err != nil {
				return nil, nil, err
			}
		}
		conn, sess, err := s.mgr.DialForward(s.ctx, dst, defaultDialTimeout)
		if err == nil {
			return conn, sess, nil
		}
		if attempt > 0 || gate == nil || !gate.Open() || s.ctx.Err() != nil || s.hasForwardUplink() {
			return nil, nil, err
		}
	}
}

// rstOnErrorConn wraps a phone stream: when a read fails abnormally (phone link died,
// remote reset) it aborts the host-side endpoint with RST before the relay sees the
// error, so host apps retry at once instead of seeing a clean FIN or hanging.
type rstOnErrorConn struct {
	net.Conn
	abort func()
}

func (c *rstOnErrorConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		c.abort()
	}
	return n, err
}

func (c *rstOnErrorConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Conn.Close()
}

func abortWithRST(ep tcpip.Endpoint) func() {
	return func() { ep.Abort() }
}
