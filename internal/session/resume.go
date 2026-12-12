package session

// Session-resume core (design: docs/session-resume.md).
//
// This file holds the transport-independent pieces: negotiation, resume tokens, the
// per-stream replay buffer and byte accounting, and the vault that parks stream state
// while a link is down. resume_session.go wires it into Session; nothing changes on the
// wire unless both hellos advertise proto.CapResume (old peers never do).

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/proto"
)

const (
	// DefaultResumeWindow is how long parked streams wait for a resumed session.
	DefaultResumeWindow = 60 * time.Second
	// DefaultResumeBudget caps the replay bytes the vault keeps across parked sessions.
	DefaultResumeBudget = 16 << 20
)

var (
	// ErrReplayGap means the peer needs bytes the replay buffer no longer holds;
	// the stream must be reset, never patched.
	ErrReplayGap = errors.New("session: resume replay gap")
	// ErrReplayOverflow means the replay buffer would exceed its cap.
	ErrReplayOverflow = errors.New("session: resume replay buffer full")
	// ErrResumeExpired means parked stream state outlived the resume window.
	ErrResumeExpired = errors.New("session: resume window expired")
)

// ResumeConfig enables and sizes session resume. The zero value is disabled.
type ResumeConfig struct {
	Enabled bool
	Window  time.Duration // default DefaultResumeWindow
	Budget  int           // total parked replay bytes; default DefaultResumeBudget
}

func (c ResumeConfig) window() time.Duration {
	if c.Window <= 0 {
		return DefaultResumeWindow
	}
	return c.Window
}

func (c ResumeConfig) budget() int {
	if c.Budget <= 0 {
		return DefaultResumeBudget
	}
	return c.Budget
}

// NegotiateResume reports whether resume is active for a session: enabled locally and
// advertised by both hellos. An old peer never advertises it, so it is always false there.
func NegotiateResume(cfg ResumeConfig, local, peer []string) bool {
	return cfg.Enabled && proto.HasCapability(local, proto.CapResume) && proto.HasCapability(peer, proto.CapResume)
}

// NewResumeToken returns a random 128-bit token as 32 lowercase hex chars.
func NewResumeToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("session: resume token: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// ValidResumeToken reports whether t has the token format (32 lowercase hex chars).
func ValidResumeToken(t string) bool {
	if len(t) != 32 {
		return false
	}
	for _, c := range t {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// replayBuffer holds the sent bytes of one stream that the peer has not acknowledged.
// It covers absolute stream offsets [base, base+len(data)).
type replayBuffer struct {
	base uint64
	data []byte
	cap  int
}

func newReplayBuffer(capBytes int) *replayBuffer { return &replayBuffer{cap: capBytes} }

// next is the stream offset of the next byte to be sent.
func (r *replayBuffer) next() uint64 { return r.base + uint64(len(r.data)) }

// held is the number of unacknowledged bytes kept.
func (r *replayBuffer) held() int { return len(r.data) }

// append records p as sent and returns its starting offset.
func (r *replayBuffer) append(p []byte) (uint64, error) {
	if r.cap > 0 && len(r.data)+len(p) > r.cap {
		return 0, ErrReplayOverflow
	}
	seq := r.next()
	r.data = append(r.data, p...)
	return seq, nil
}

// ack drops bytes below upTo. Stale or future acks are clamped (an ack never moves
// past what was sent).
func (r *replayBuffer) ack(upTo uint64) {
	if upTo <= r.base {
		return
	}
	if upTo > r.next() {
		upTo = r.next()
	}
	n := int(upTo - r.base)
	r.data = append(r.data[:0:0], r.data[n:]...)
	r.base = upTo
}

// from returns a copy of the bytes the peer still needs when it has received rx bytes.
func (r *replayBuffer) from(rx uint64) ([]byte, error) {
	if rx < r.base || rx > r.next() {
		return nil, fmt.Errorf("%w: peer has %d, buffer holds [%d,%d)", ErrReplayGap, rx, r.base, r.next())
	}
	out := make([]byte, r.next()-rx)
	copy(out, r.data[rx-r.base:])
	return out, nil
}

// resumeStream is the per-stream byte accounting a resumable stream keeps:
// what it sent (replay), what it received, and the credit it issued and got.
type resumeStream struct {
	mu           sync.Mutex
	id           uint16
	replay       *replayBuffer
	rxTotal      uint64 // stream bytes received
	creditIssued uint64 // TCP_WINDOW credit issued to the peer
	creditGot    uint64 // TCP_WINDOW credit received from the peer
	finSent      bool
	finReceived  bool
	owner        *tcpStream // the Session stream this state belongs to (nil in unit tests)
}

func newResumeStream(id uint16, replayCap int) *resumeStream {
	return &resumeStream{id: id, replay: newReplayBuffer(replayCap)}
}

// onSend records outgoing data before it is queued; it returns the data's offset.
func (rs *resumeStream) onSend(p []byte) (uint64, error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.replay.append(p)
}

// onReceive counts incoming data; it returns the new cumulative total (for TCP_ACK).
func (rs *resumeStream) onReceive(n int) uint64 {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.rxTotal += uint64(n)
	return rs.rxTotal
}

// onCreditIssued records TCP_WINDOW credit sent to the peer.
func (rs *resumeStream) onCreditIssued(delta uint32) {
	rs.mu.Lock()
	rs.creditIssued += uint64(delta)
	rs.mu.Unlock()
}

// onCreditReceived records TCP_WINDOW credit from the peer. Credit is only issued for
// bytes the peer consumed, so the cumulative credit is also an acknowledgement.
func (rs *resumeStream) onCreditReceived(delta uint32) {
	rs.mu.Lock()
	rs.creditGot += uint64(delta)
	rs.replay.ack(rs.creditGot)
	rs.mu.Unlock()
}

// onAck applies a TCP_ACK (cumulative bytes received by the peer).
func (rs *resumeStream) onAck(rx uint64) {
	rs.mu.Lock()
	rs.replay.ack(rx)
	rs.mu.Unlock()
}

// state is this side's RESUME entry for the stream.
func (rs *resumeStream) state() proto.ResumeStreamState {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	var flags uint8
	if rs.finReceived {
		flags |= proto.ResumeStateFINReceived
	}
	if rs.finSent {
		flags |= proto.ResumeStateFINSent
	}
	return proto.ResumeStreamState{StreamID: rs.id, RxBytes: rs.rxTotal, CreditIssued: rs.creditIssued, Flags: flags}
}

// resumePlan is what a stream must do after reading the peer's RESUME entry.
type resumePlan struct {
	retransmit []byte // bytes to resend, in order, before any new data
	creditAdd  uint32 // credit the peer issued that never arrived
	resendFIN  bool   // FIN was sent but the peer never got it
}

// resume applies the peer's entry. It fails (stream must be reset) if the peer needs
// bytes no longer held or claims bytes never sent: data is never guessed.
func (rs *resumeStream) resume(peer proto.ResumeStreamState) (resumePlan, error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	data, err := rs.replay.from(peer.RxBytes)
	if err != nil {
		return resumePlan{}, err
	}
	rs.replay.ack(peer.RxBytes)
	var plan resumePlan
	plan.retransmit = data
	if peer.CreditIssued > rs.creditGot {
		missing := peer.CreditIssued - rs.creditGot
		if missing > uint64(^uint32(0)) {
			missing = uint64(^uint32(0))
		}
		plan.creditAdd = uint32(missing)
		rs.creditGot += missing
	}
	plan.resendFIN = rs.finSent && peer.Flags&proto.ResumeStateFINReceived == 0
	return plan, nil
}

// parkedSession is the stream state of a session whose link died, waiting for resume.
type parkedSession struct {
	token   string
	bind    string // device identity the token is bound to
	streams map[uint16]*resumeStream
	parked  time.Time
	timer   *time.Timer
	onDrop  func(error) // resets the parked streams (expiry, eviction, refusal)
}

func (p *parkedSession) bytes() int {
	n := 0
	for _, st := range p.streams {
		st.mu.Lock()
		n += st.replay.held()
		st.mu.Unlock()
	}
	return n
}

// resumeVault parks stream state by token for the resume window and enforces a total
// replay budget by evicting the oldest parked sessions first.
type resumeVault struct {
	cfg    ResumeConfig
	now    func() time.Time
	mu     sync.Mutex
	parked map[string]*parkedSession
}

func newResumeVault(cfg ResumeConfig) *resumeVault {
	return &resumeVault{cfg: cfg, now: time.Now, parked: make(map[string]*parkedSession)}
}

// park stores streams under token, bound to bind. onDrop runs (outside the lock) if the
// entry expires or is evicted. It returns false (and calls onDrop) if the entry alone
// exceeds the budget.
func (v *resumeVault) park(token, bind string, streams map[uint16]*resumeStream, onDrop func(error)) bool {
	p := &parkedSession{token: token, bind: bind, streams: streams, parked: v.now(), onDrop: onDrop}
	size := p.bytes()
	if size > v.cfg.budget() {
		if onDrop != nil {
			onDrop(ErrReplayOverflow)
		}
		return false
	}
	var evicted []*parkedSession
	v.mu.Lock()
	if old := v.parked[token]; old != nil {
		delete(v.parked, token)
		evicted = append(evicted, old)
	}
	total := size
	for _, q := range v.parked {
		total += q.bytes()
	}
	for total > v.cfg.budget() {
		var oldest *parkedSession
		for _, q := range v.parked {
			if oldest == nil || q.parked.Before(oldest.parked) {
				oldest = q
			}
		}
		if oldest == nil {
			break
		}
		delete(v.parked, oldest.token)
		total -= oldest.bytes()
		evicted = append(evicted, oldest)
	}
	v.parked[token] = p
	p.timer = time.AfterFunc(v.cfg.window(), func() { v.expire(token, p) })
	v.mu.Unlock()
	for _, q := range evicted {
		q.stop(ErrReplayOverflow)
	}
	return true
}

func (p *parkedSession) stop(err error) {
	if p.timer != nil {
		p.timer.Stop()
	}
	if p.onDrop != nil {
		p.onDrop(err)
	}
}

func (v *resumeVault) expire(token string, p *parkedSession) {
	v.mu.Lock()
	if v.parked[token] != p {
		v.mu.Unlock()
		return
	}
	delete(v.parked, token)
	v.mu.Unlock()
	if p.onDrop != nil {
		p.onDrop(ErrResumeExpired)
	}
}

// claim removes and returns the streams parked under token if bind matches. A token
// presented with the wrong identity drops nothing (it may be a guess).
func (v *resumeVault) claim(token, bind string) (map[uint16]*resumeStream, bool) {
	if !ValidResumeToken(token) {
		return nil, false
	}
	v.mu.Lock()
	p := v.parked[token]
	if p == nil || p.bind != bind {
		v.mu.Unlock()
		return nil, false
	}
	delete(v.parked, token)
	v.mu.Unlock()
	if p.timer != nil {
		p.timer.Stop()
	}
	return p.streams, true
}

// dropBound discards parked sessions bound to bind (a fresh, non-resumed session from
// that device means its old streams can never resume).
func (v *resumeVault) dropBound(bind string, err error) {
	var dropped []*parkedSession
	v.mu.Lock()
	for t, p := range v.parked {
		if p.bind == bind {
			delete(v.parked, t)
			dropped = append(dropped, p)
		}
	}
	v.mu.Unlock()
	for _, p := range dropped {
		p.stop(err)
	}
}

// ResumeVault is the daemon-wide store of parked stream state, shared by every Session
// (Options.ResumeVault) so a phone can resume on another transport.
type ResumeVault struct {
	v     *resumeVault
	stats resumeStats
}

// NewResumeVault returns a vault sized by cfg (window and budget defaults apply).
func NewResumeVault(cfg ResumeConfig) *ResumeVault {
	return &ResumeVault{v: newResumeVault(cfg)}
}

// Parked reports how many sessions currently have parked streams.
func (v *ResumeVault) Parked() int {
	if v == nil {
		return 0
	}
	return v.v.size()
}

// size reports the number of parked sessions.
func (v *resumeVault) size() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.parked)
}
