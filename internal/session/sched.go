package session

import (
	"context"
	"sync"

	"github.com/tetherx/tetherx/internal/proto"
)

// Per-link fair scheduler for TCP stream frames (TCP_DATA and the FIN that
// follows them). Before it, every stream shared one FIFO of up to 1024 x 64 KiB
// chunks, so one bulk transfer put seconds of queue in front of every other
// flow on the phone link. The scheduler keeps one FIFO per stream (per-stream
// byte order, which session resume relies on, is unchanged) and serves them by
// deficit round-robin with an FQ-CoDel-style "new flow" lane:
//
//   - a stream that becomes active (empty -> non-empty) is served first, for up
//     to drrQuantum bytes (newFlowBurst for a stream's first bytes), so DNS,
//     TLS handshakes and request/response traffic skip the bulk queue;
//   - a new-lane stream that runs dry moves to the old lane instead of leaving,
//     so a bulk stream cannot regain priority by draining briefly;
//   - under contention (> 1 stream queued, or other frames waiting) TCP_DATA
//     payloads are cut to contendedChunk bytes at dequeue, bounding how long
//     the link is busy with one bulk frame. Frame format is unchanged; the peer
//     just sees smaller TCP_DATA frames with the same bytes in the same order.
//
// The queue is bounded in bytes (sendQueueBytes) rather than frames: enqueue
// blocks once it is full, which blocks tcpStream.Write, the netstack forwarder,
// and finally shrinks the TCP window the host sees. A stream with less than
// flowFloorBytes queued may always enqueue, so a full queue never blocks a new
// small flow behind a bulk one.
const (
	sendQueueBytes = 256 * 1024
	flowFloorBytes = 64 * 1024
	drrQuantum     = 16 * 1024
	newFlowBurst   = 64 * 1024
	contendedChunk = 16 * 1024
	soloChunk      = 32 * 1024
	// writerFlushBytes is how much the writer buffers before flushing to the link.
	// Small, so a priority frame never waits behind a large buffered write.
	writerFlushBytes = 32 * 1024
)

const (
	laneNone = iota
	laneNew
	laneOld
)

type flowQ struct {
	id      uint16
	frames  []proto.Frame
	head    int
	bytes   int    // queued payload bytes
	sent    uint64 // payload bytes dequeued over the flow's lifetime
	deficit int
	lane    int
	gone    bool // stream removed; drop the entry once drained
}

func (q *flowQ) empty() bool { return q.head == len(q.frames) }

type streamSched struct {
	mu       sync.Mutex
	flows    map[uint16]*flowQ
	newL     []*flowQ
	oldL     []*flowQ
	total    int // queued payload bytes, all flows
	queued   int // flows with at least one frame queued
	capBytes int
	waiters  int
	space    chan struct{} // closed (and replaced) when bytes leave the queue
	ready    chan struct{} // cap 1: wakes the writer
}

func newStreamSched(capBytes int) *streamSched {
	return &streamSched{
		flows:    make(map[uint16]*flowQ),
		capBytes: capBytes,
		space:    make(chan struct{}),
		ready:    make(chan struct{}, 1),
	}
}

// enqueue appends f to its stream's FIFO, blocking while the queue is full.
// ctxFn is called only if the enqueue has to wait.
func (q *streamSched) enqueue(ctxFn func() context.Context, done <-chan struct{}, f proto.Frame) error {
	n := len(f.Payload)
	var ctx context.Context
	for {
		q.mu.Lock()
		fq := q.flows[f.StreamID]
		if fq == nil {
			fq = &flowQ{id: f.StreamID}
			q.flows[f.StreamID] = fq
		}
		if q.total == 0 || q.total+n <= q.capBytes || fq.bytes < flowFloorBytes {
			if fq.empty() {
				q.queued++
			}
			fq.frames = append(fq.frames, f)
			fq.bytes += n
			q.total += n
			fq.gone = false
			if fq.lane == laneNone {
				fq.deficit = drrQuantum
				if fq.sent < newFlowBurst {
					fq.deficit = newFlowBurst - int(fq.sent)
				}
				fq.lane = laneNew
				q.newL = append(q.newL, fq)
			}
			q.mu.Unlock()
			select {
			case q.ready <- struct{}{}:
			default:
			}
			return nil
		}
		ch := q.space
		q.waiters++
		q.mu.Unlock()
		if ctx == nil {
			ctx = ctxFn()
		}
		var err error
		select {
		case <-ch:
		case <-ctx.Done():
			err = ctx.Err()
		case <-done:
			err = ErrSessionClosed
		}
		q.mu.Lock()
		q.waiters--
		q.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

// hasPriority reports whether a new-lane (latency-sensitive) flow has data.
func (q *streamSched) hasPriority() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, fq := range q.newL {
		if !fq.empty() {
			return true
		}
	}
	return false
}

// contended reports whether more than one stream has frames queued.
func (q *streamSched) contended() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.queued > 1
}

// dequeue returns the next frame by DRR (new lane first). busy says other
// traffic is waiting, which also caps the payload at contendedChunk. priority
// reports that the frame came from the new-flow lane.
func (q *streamSched) dequeue(busy bool) (f proto.Frame, priority, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for {
		var fq *flowQ
		fromNew := len(q.newL) > 0
		if fromNew {
			fq = q.newL[0]
		} else if len(q.oldL) > 0 {
			fq = q.oldL[0]
		} else {
			return proto.Frame{}, false, false
		}
		if fq.empty() {
			if fromNew {
				q.newL = q.newL[1:]
				fq.lane = laneOld
				q.oldL = append(q.oldL, fq)
			} else {
				q.oldL = q.oldL[1:]
				fq.lane = laneNone
				fq.frames, fq.head = fq.frames[:0], 0
				if fq.gone {
					delete(q.flows, fq.id)
				}
			}
			continue
		}
		if fq.deficit <= 0 {
			if fromNew {
				q.newL = q.newL[1:]
			} else {
				q.oldL = q.oldL[1:]
			}
			fq.deficit += drrQuantum
			fq.lane = laneOld
			q.oldL = append(q.oldL, fq)
			continue
		}

		limit := soloChunk
		if busy || q.queued > 1 {
			limit = contendedChunk
		}
		head := &fq.frames[fq.head]
		if head.Type == proto.TypeTCPData && len(head.Payload) > limit {
			f = *head
			f.Payload = head.Payload[:limit:limit]
			head.Payload = head.Payload[limit:]
		} else {
			f = *head
			*head = proto.Frame{}
			fq.head++
			if fq.empty() {
				q.queued--
				fq.frames, fq.head = fq.frames[:0], 0
			}
		}
		n := len(f.Payload)
		fq.bytes -= n
		fq.sent += uint64(n)
		fq.deficit -= n + proto.HeaderSize
		q.total -= n
		if q.waiters > 0 && n > 0 {
			close(q.space)
			q.space = make(chan struct{})
		}
		return f, fromNew, true
	}
}

// forget drops the per-stream state once the stream's queued frames are sent.
func (q *streamSched) forget(id uint16) {
	q.mu.Lock()
	defer q.mu.Unlock()
	fq := q.flows[id]
	if fq == nil {
		return
	}
	if fq.lane == laneNone && fq.empty() {
		delete(q.flows, id)
		return
	}
	fq.gone = true
}
