package netstack

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"

	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/session"
)

// UDP hold-down. A forwarded UDP flow (QUIC/443, games, VoIP; DNS has its own
// serve-stale path) is bound to one phone. With no phone (hold-down gate open) the
// flow waits at the same gate as TCP connects, buffering a bounded number of
// datagrams (drop-oldest), and is bound and flushed when a phone appears. When its
// phone's session ends the flow is unbound at once (not on the next failed send);
// the next datagram re-homes it on whichever phone is up, waiting again if none.
// The host-side 5-tuple never changes, so apps (QUIC connection migration/NAT
// rebinding) just carry on.

const (
	udpHoldMaxPackets = 64
	udpHoldMaxBytes   = 256 << 10
)

// udpHoldQueue is a bounded FIFO of datagrams that drops the oldest when full.
type udpHoldQueue struct {
	pkts    [][]byte
	bytes   int
	dropped uint64
}

func (q *udpHoldQueue) push(p []byte) {
	if len(p) > udpHoldMaxBytes {
		q.dropped++
		return
	}
	for len(q.pkts) > 0 && (len(q.pkts) >= udpHoldMaxPackets || q.bytes+len(p) > udpHoldMaxBytes) {
		q.bytes -= len(q.pkts[0])
		q.pkts[0] = nil
		q.pkts = q.pkts[1:]
		q.dropped++
	}
	q.pkts = append(q.pkts, p)
	q.bytes += len(p)
}

func (q *udpHoldQueue) take() [][]byte {
	out := q.pkts
	q.pkts, q.bytes = nil, 0
	return out
}

// fwdUDPFlow is one forwarded host UDP 5-tuple and its (re-homable) phone binding.
type fwdUDPFlow struct {
	s        *Stack
	conn     *gonet.UDPConn
	src, dst netip.AddrPort
	flow     *trackedFlow
	ctx      context.Context
	cancel   context.CancelFunc

	mu      sync.Mutex
	sess    *session.Session // nil while unbound
	flowID  uint16
	release func()
	binding bool // a bind goroutine is running
	q       udpHoldQueue
}

// serveForwardUDP relays a forwarded UDP flow with hold-down and re-homing. It
// returns at once; the relay runs on the stack's wait group.
func (s *Stack) serveForwardUDP(conn *gonet.UDPConn, src, dst netip.AddrPort) {
	f := &fwdUDPFlow{s: s, conn: conn, src: src, dst: dst}
	f.ctx, f.cancel = context.WithCancel(s.ctx)
	f.flow = s.addFlow("forward", "udp", "", src.String(), dst.String())
	// Fast path: bind now so the common case (phone up) has no extra hop.
	if sess, release := s.mgr.AcquireForwardTo(dst); sess != nil {
		if !f.bindTo(sess, release) {
			s.removeFlow(f.flow.info.ID)
			f.cancel()
			_ = conn.Close()
			return
		}
	} else if gate := s.uplinkGate.Load(); gate == nil || !gate.Open() {
		s.removeFlow(f.flow.info.ID)
		f.cancel()
		_ = conn.Close()
		return
	}

	cID := s.trackCloser(conn)
	if !s.enterWG(func() {
		defer s.removeFlow(f.flow.info.ID)
		defer s.untrackCloser(cID)
		defer f.shutdown()
		f.readLoop()
	}) {
		s.removeFlow(f.flow.info.ID)
		s.untrackCloser(cID)
		f.shutdown()
	}
}

// readLoop moves host datagrams to the bound phone, or into the hold queue.
func (f *fwdUDPFlow) readLoop() {
	buf := make([]byte, 64*1024)
	for {
		_ = f.conn.SetReadDeadline(time.Now().Add(defaultUDPIdle))
		n, err := f.conn.Read(buf)
		if err != nil {
			return
		}
		f.mu.Lock()
		if sess := f.sess; sess != nil {
			id := f.flowID
			f.mu.Unlock()
			if sess.SendUDPFlow(id, f.src.Port(), f.dst, buf[:n]) == nil {
				f.flow.tx.Add(uint64(n))
				continue
			}
			if !sess.IsClosed() {
				continue // phone busy (queue full): drop this datagram, keep the binding
			}
			// The phone went away under us: unbind and hold this datagram.
			f.unbind(sess)
			f.mu.Lock()
		}
		f.q.push(append([]byte(nil), buf[:n]...))
		if !f.binding {
			f.binding = true
			go f.bindLoop()
		}
		f.mu.Unlock()
	}
}

// bindLoop waits (bounded, at the hold-down gate) for a phone, binds the flow and
// flushes the held datagrams. With no phone and no hold, the flow is closed.
func (f *fwdUDPFlow) bindLoop() {
	ok := f.waitAndBind()
	f.mu.Lock()
	f.binding = false
	f.mu.Unlock()
	if !ok {
		_ = f.conn.Close() // ends readLoop; the next datagram starts a fresh flow
	}
}

func (f *fwdUDPFlow) waitAndBind() bool {
	s := f.s
	for attempt := 0; attempt < 3; attempt++ {
		if f.ctx.Err() != nil {
			return false
		}
		sess, release := s.mgr.AcquireForwardTo(f.dst)
		if sess == nil {
			gate := s.uplinkGate.Load()
			if gate == nil {
				return false
			}
			if err := gate.Wait(f.ctx, s.hasForwardUplink); err != nil {
				return false
			}
			continue
		}
		if f.bindTo(sess, release) {
			return true
		}
	}
	return false
}

// bindTo attaches the flow to sess and flushes held datagrams (in order, before any
// newer one: readLoop checks f.sess under f.mu). Takes ownership of release.
func (f *fwdUDPFlow) bindTo(sess *session.Session, release func()) bool {
	id, releaseFlow, err := sess.AllocUDPFlowHandler(func(_ uint16, pkt proto.UDPDatagramPayload) {
		if n, werr := f.conn.Write(pkt.Data); werr == nil {
			f.flow.rx.Add(uint64(n))
		}
	})
	if err != nil {
		release()
		return false
	}
	rel := func() {
		releaseFlow()
		release()
	}
	f.mu.Lock()
	if f.ctx.Err() != nil {
		f.mu.Unlock()
		rel()
		return false
	}
	f.sess, f.flowID, f.release = sess, id, rel
	for _, p := range f.q.take() {
		if sess.SendUDPFlow(id, f.src.Port(), f.dst, p) == nil {
			f.flow.tx.Add(uint64(len(p)))
		}
	}
	f.mu.Unlock()
	f.s.flowsMu.Lock()
	f.flow.info.Serial = sess.Serial()
	f.s.flowsMu.Unlock()
	// Unbind as soon as the phone's session ends, so nothing waits on a dead phone.
	go func() {
		select {
		case <-sess.Done():
			f.unbind(sess)
		case <-f.ctx.Done():
		}
	}()
	return true
}

// unbind detaches the flow from sess (no-op if already re-homed elsewhere).
func (f *fwdUDPFlow) unbind(sess *session.Session) {
	f.mu.Lock()
	if f.sess != sess {
		f.mu.Unlock()
		return
	}
	rel := f.release
	f.sess, f.release = nil, nil
	f.mu.Unlock()
	if rel != nil {
		rel()
	}
}

func (f *fwdUDPFlow) shutdown() {
	f.cancel()
	f.mu.Lock()
	rel := f.release
	f.sess, f.release = nil, nil
	f.q.take()
	f.mu.Unlock()
	if rel != nil {
		rel()
	}
	_ = f.conn.Close()
}
