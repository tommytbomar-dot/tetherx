package dns

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	mdns "github.com/miekg/dns"
)

// dotIdleTimeout closes a warm DoT connection with no queries for this long.
const dotIdleTimeout = 30 * time.Second

var errDoTClosed = errors.New("dns: dot connection closed")

// dotConn is one warm DoT connection with RFC 7766 pipelining: queries are written
// with a connection-unique message ID and a single reader goroutine matches
// responses (in any order) back to waiters.
type dotConn struct {
	conn net.Conn
	addr string
	wmu  sync.Mutex // serializes frame writes

	mu      sync.Mutex
	pending map[uint16]chan *mdns.Msg
	nextID  uint16
	closed  bool
	idle    *time.Timer
}

func newDoTConn(conn net.Conn, addr string) *dotConn {
	c := &dotConn{conn: conn, addr: addr, pending: make(map[uint16]chan *mdns.Msg)}
	c.idle = time.AfterFunc(dotIdleTimeout, c.closeIfIdle)
	go c.readLoop()
	return c
}

func (c *dotConn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *dotConn) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()
	c.idle.Stop()
	_ = c.conn.Close()
	for _, ch := range pending {
		close(ch)
	}
}

func (c *dotConn) closeIfIdle() {
	c.mu.Lock()
	busy := len(c.pending) > 0 && !c.closed
	if busy {
		c.idle.Reset(dotIdleTimeout)
	}
	c.mu.Unlock()
	if !busy {
		c.close()
	}
}

func (c *dotConn) readLoop() {
	defer c.close()
	var lenBuf [2]byte
	for {
		if _, err := io.ReadFull(c.conn, lenBuf[:]); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(lenBuf[:]))
		if n == 0 {
			return
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(c.conn, payload); err != nil {
			return
		}
		resp := new(mdns.Msg)
		if err := resp.Unpack(payload); err != nil {
			return // framing is unreliable from here on
		}
		c.mu.Lock()
		ch, ok := c.pending[resp.Id]
		if ok {
			delete(c.pending, resp.Id)
		}
		c.mu.Unlock()
		if ok {
			ch <- resp // buffered (1)
		}
	}
}

// roundTrip sends req and waits for its answer. q is private to the caller.
func (c *dotConn) roundTrip(ctx context.Context, q *mdns.Msg) (*mdns.Msg, error) {
	origID := q.Id
	ch := make(chan *mdns.Msg, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errDoTClosed
	}
	id := c.nextID
	for i := 0; i < 1<<16; i++ {
		if _, busy := c.pending[id]; !busy {
			break
		}
		id++
	}
	c.nextID = id + 1
	c.pending[id] = ch
	c.idle.Reset(dotIdleTimeout)
	c.mu.Unlock()
	unregister := func() {
		c.mu.Lock()
		if c.pending != nil {
			delete(c.pending, id)
		}
		c.mu.Unlock()
	}

	q.Id = id
	wire, err := q.Pack()
	q.Id = origID
	if err != nil {
		unregister()
		return nil, fmt.Errorf("dns: pack dot query: %w", err)
	}
	frame := make([]byte, 2+len(wire))
	binary.BigEndian.PutUint16(frame[:2], uint16(len(wire)))
	copy(frame[2:], wire)

	c.wmu.Lock()
	wd := time.Now().Add(dialTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(wd) {
		wd = dl
	}
	_ = c.conn.SetWriteDeadline(wd)
	_, err = c.conn.Write(frame)
	c.wmu.Unlock()
	if err != nil {
		unregister()
		c.close()
		return nil, fmt.Errorf("dns: write dot %s: %w", c.addr, err)
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("dns: dot %s: %w", c.addr, errDoTClosed)
		}
		resp.Id = origID
		return resp, nil
	case <-ctx.Done():
		unregister()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			// No answer in the whole attempt budget: the link may be dead (phone
			// dropped); don't let later queries queue behind it.
			c.close()
		}
		return nil, ctx.Err()
	}
}

// getDoT returns the warm connection, dialing one if needed. fresh reports a new dial.
func (u *upstreamClient) getDoT(ctx context.Context) (*dotConn, bool, error) {
	u.mu.Lock()
	if c := u.dot; c != nil && !c.isClosed() {
		u.mu.Unlock()
		return c, false, nil
	}
	u.mu.Unlock()

	select { // one dial at a time; waiters respect their own deadline
	case u.dotDial <- struct{}{}:
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	defer func() { <-u.dotDial }()
	u.mu.Lock()
	if c := u.dot; c != nil && !c.isClosed() {
		u.mu.Unlock()
		return c, false, nil
	}
	u.mu.Unlock()

	rawConn, err := u.dial(ctx, "tcp", u.addr)
	if err != nil {
		return nil, false, fmt.Errorf("dns: dial dot %s: %w", u.addr, err)
	}
	tlsConn := tls.Client(rawConn, &tls.Config{
		ServerName: u.serverName,
		RootCAs:    u.getRootCAs(),
		MinVersion: tls.VersionTLS13,
	})
	hsCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	err = tlsConn.HandshakeContext(hsCtx)
	cancel()
	if err != nil {
		_ = rawConn.Close()
		return nil, false, fmt.Errorf("dns: dot handshake %s: %w", u.addr, err)
	}
	c := newDoTConn(tlsConn, u.addr)
	u.mu.Lock()
	old := u.dot
	u.dot = c
	u.mu.Unlock()
	if old != nil {
		old.close()
	}
	return c, true, nil
}

// dropDoT closes the warm DoT connection (session change, new root CAs, shutdown).
func (u *upstreamClient) dropDoT() {
	u.mu.Lock()
	c := u.dot
	u.dot = nil
	u.mu.Unlock()
	if c != nil {
		c.close()
	}
}

func (u *upstreamClient) exchangeDoT(ctx context.Context, req *mdns.Msg) (*mdns.Msg, error) {
	q := req.Copy()
	for attempt := 0; ; attempt++ {
		c, fresh, err := u.getDoT(ctx)
		if err != nil {
			return nil, err
		}
		resp, err := c.roundTrip(ctx, q)
		if err == nil {
			return resp, nil
		}
		// A reused connection may have been closed by the server while idle; retry
		// once on a fresh one.
		if fresh || attempt > 0 || ctx.Err() != nil {
			return nil, err
		}
	}
}
