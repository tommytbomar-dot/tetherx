package session

import (
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/proto"
)

// Adaptive per-stream receive credit (what this side grants the peer per TCP
// stream). A fixed 2 MiB window let the phone put up to 2 MiB of one download
// into the shared link per stream (~3.6 s at 4.7 Mbit/s) ahead of every other
// flow. The window is now sized from the measured per-link receive rate:
//
//	W = clamp(rate x (2 x minRTT + recvQueueTarget), minRecvWindow, maxRecvWindow)
//
// 2 x minRTT keeps a single stream at >= 2 x BDP (full throughput); the extra
// recvQueueTarget bounds the standing queue the peer may build for one stream.
// If the window limits throughput, the measured rate is ~W/RTT and the next W is
// >= 2W, so the window doubles per sample period until the link (not the window)
// is the bottleneck. A shrinking target withholds credit until the reader
// catches up (credit already granted is never revoked).
const (
	minRecvWindow     = 64 * 1024
	maxRecvWindow     = proto.DefaultStreamWindow
	initialRecvWindow = 256 * 1024 // before any rate sample
	recvQueueTarget   = 50 * time.Millisecond
	defaultCreditRTT  = 20 * time.Millisecond // before the first PONG

	rateSamplePeriod = 50 * time.Millisecond
	rateIdleGap      = 250 * time.Millisecond
	rateSamples      = 20 // max-filter over ~1 s of busy sample periods
)

// rxRateEstimator tracks the peak recent TCP_DATA receive rate of a link.
type rxRateEstimator struct {
	mu       sync.Mutex
	winStart time.Time
	last     time.Time
	winBytes int64
	samples  [rateSamples]float64 // bytes/s
	next     int
	n        int
}

func (e *rxRateEstimator) add(now time.Time, n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.winStart.IsZero() || now.Sub(e.last) > rateIdleGap {
		// Idle gap: start a fresh period so silence is not averaged in.
		e.winStart, e.last, e.winBytes = now, now, int64(n)
		return
	}
	e.last = now
	e.winBytes += int64(n)
	if el := now.Sub(e.winStart); el >= rateSamplePeriod {
		e.samples[e.next] = float64(e.winBytes) / el.Seconds()
		e.next = (e.next + 1) % rateSamples
		if e.n < rateSamples {
			e.n++
		}
		e.winStart, e.winBytes = now, 0
	}
}

// rate returns the peak sampled rate in bytes/s (0 = unknown).
func (e *rxRateEstimator) rate() float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	var m float64
	for i := 0; i < e.n; i++ {
		m = max(m, e.samples[i])
	}
	return m
}

// recvWindowFor computes the credit window for a given rate (bytes/s) and RTT.
func recvWindowFor(rate float64, rtt time.Duration) uint32 {
	if rate <= 0 {
		return initialRecvWindow
	}
	if rtt <= 0 {
		rtt = defaultCreditRTT
	}
	w := rate * (2*rtt + recvQueueTarget).Seconds()
	switch {
	case w < minRecvWindow:
		return minRecvWindow
	case w > float64(maxRecvWindow):
		return maxRecvWindow
	}
	return uint32(w)
}

// recvWindow is the current per-stream credit window this session grants.
func (s *Session) recvWindow() uint32 {
	s.mu.RLock()
	rtt := s.minRTT
	s.mu.RUnlock()
	return recvWindowFor(s.rxRate.rate(), rtt)
}

// openRecvWindow is the window to advertise in TCP_OPEN / TCP_OPEN_ACK.
//
// With session resume, cumulative TCP_WINDOW credit doubles as the peer's
// acknowledgement (the replay buffer is trimmed by it), so credit may never run
// ahead of consumed bytes: the window can shrink below the advertised initial
// window but not grow past it. Those streams advertise the maximum and adapt
// downwards only; all others start at the measured size and adapt both ways.
func (s *Session) openRecvWindow() uint32 {
	if s.resumeActive() {
		return maxRecvWindow
	}
	return s.recvWindow()
}

// setRecvWindow records the initial window advertised for st.
func (st *tcpStream) setRecvWindow(w uint32) {
	st.rxGranted = uint64(w)
	st.rxWinCap = maxRecvWindow
	if st.rs != nil {
		st.rxWinCap = w
	}
}

// noteRTT records a PONG round trip (caller holds s.mu).
func (s *Session) noteRTTLocked(d time.Duration) {
	if d > 0 && (s.minRTT == 0 || d < s.minRTT) {
		s.minRTT = d
	}
}

// creditOwed returns the TCP_WINDOW delta to send after the reader consumed
// bytes, or 0 to wait. Caller holds st.rxMu.
func (st *tcpStream) creditOwedLocked(drained bool) uint32 {
	w := uint64(st.sess().recvWindow())
	if st.rxWinCap > 0 {
		w = min(w, uint64(st.rxWinCap))
	}
	target := st.rxConsumed + w
	if target <= st.rxGranted {
		return 0
	}
	owed := target - st.rxGranted
	thresh := min(uint64(ackThreshold), w/4)
	if owed >= thresh || (drained && owed >= min(uint64(minDrainAck), w/4)) {
		st.rxGranted += owed
		return uint32(owed)
	}
	return 0
}
