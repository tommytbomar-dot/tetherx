package session

// Session wiring of session resume (design: docs/session-resume.md): parking streams
// on link loss, claiming/adopting them in a new Session's handshake, and the RESUME /
// TCP_ACK exchange. Everything here is inert unless resume was negotiated.

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tetherx/tetherx/internal/proto"
)

const (
	// resumeAckEvery is how many received stream bytes trigger a TCP_ACK.
	resumeAckEvery = 64 << 10
	// resumePeerTimeout bounds how long adopted streams wait for the peer's RESUME FINAL.
	resumePeerTimeout = 10 * time.Second
	// resumeClientBind is the vault binding a resume client (phone role) uses.
	resumeClientBind = "daemon"
)

// advertiseResume gates whether the daemon echoes "resume" in HELLO_ACK (and so
// whether resume can ever be negotiated with a phone).
var advertiseResume = true

// sessionResume is the per-Session resume state.
type sessionResume struct {
	mu      sync.Mutex
	active  bool   // negotiated for this session
	resumed bool   // this session resumed a parked one (RESUME exchange runs)
	token   string // this session's token (parks under it)
	bind    string // vault binding (phone device id, or resumeClientBind)
	pending map[uint16]*tcpStream
	plans   map[uint16]resumePlan
	timer   *time.Timer
	early   []proto.Frame // RESUME frames that arrived during the handshake
}

// resumeStats are daemon-wide counters kept next to the vault.
type resumeStats struct {
	resumed atomic.Uint64
	expired atomic.Uint64
}

func (s *Session) resumeActive() bool {
	s.res.mu.Lock()
	defer s.res.mu.Unlock()
	return s.res.active
}

func (s *Session) resumeVault() *resumeVault {
	if s.opts.ResumeVault == nil {
		return nil
	}
	return s.opts.ResumeVault.v
}

func (s *Session) resumeWindowMS() int {
	return int(s.opts.Resume.window() / time.Millisecond)
}

// resumeHelloFrame builds this side's HELLO; a resume client adds its token.
func (s *Session) resumeHelloFrame(hello proto.HelloPayload) (proto.Frame, error) {
	if s.opts.resumeClient && s.opts.Resume.Enabled && s.resumeVault() != nil {
		return proto.EncodeHelloWithResume(proto.TypeHello, hello, proto.ResumeHello{
			Token: s.opts.resumeClientToken, WindowMS: s.resumeWindowMS(),
		})
	}
	return proto.EncodeHello(proto.TypeHello, hello)
}

// resumeOnPeerHello runs on the daemon (authority) when the peer's HELLO arrives:
// it negotiates, claims a presented token bound to the phone's identity, and adopts
// its parked streams. It returns the resume fields for HELLO_ACK (ok=false: none).
func (s *Session) resumeOnPeerHello(peer proto.HelloPayload, payload []byte) (proto.ResumeHello, bool) {
	v := s.resumeVault()
	if s.opts.resumeClient || !advertiseResume || v == nil ||
		!NegotiateResume(s.opts.Resume, []string{proto.CapResume}, peer.Capabilities) {
		return proto.ResumeHello{}, false
	}
	bind := peer.DeviceID
	if bind == "" {
		bind = s.serial
	}
	rh, _ := proto.DecodeResumeHello(payload)
	var streams map[uint16]*resumeStream
	resumed := false
	token := rh.Token
	if streams, resumed = v.claim(rh.Token, bind); !resumed {
		var err error
		if token, err = NewResumeToken(); err != nil {
			return proto.ResumeHello{}, false
		}
		v.dropBound(bind, ErrResumeExpired)
	}
	s.res.mu.Lock()
	s.res.active, s.res.resumed, s.res.token, s.res.bind = true, resumed, token, bind
	s.res.mu.Unlock()
	if resumed {
		s.opts.ResumeVault.stats.resumed.Add(1)
		s.adoptParked(streams)
	}
	return proto.ResumeHello{Token: token, Resumed: resumed, WindowMS: s.resumeWindowMS()}, true
}

// resumeOnHelloAck runs on a resume client (phone role, used by tests) when the
// daemon's HELLO_ACK arrives.
func (s *Session) resumeOnHelloAck(ack proto.HelloPayload, payload []byte) {
	v := s.resumeVault()
	if !s.opts.resumeClient || v == nil || !NegotiateResume(s.opts.Resume, []string{proto.CapResume}, ack.Capabilities) {
		return
	}
	rh, _ := proto.DecodeResumeHello(payload)
	if !ValidResumeToken(rh.Token) {
		return
	}
	var streams map[uint16]*resumeStream
	resumed := false
	if rh.Resumed && rh.Token == s.opts.resumeClientToken {
		streams, resumed = v.claim(rh.Token, resumeClientBind)
	}
	if !resumed {
		v.dropBound(resumeClientBind, ErrResumeExpired)
	}
	s.res.mu.Lock()
	s.res.active, s.res.resumed, s.res.token, s.res.bind = true, rh.Resumed, rh.Token, resumeClientBind
	s.res.mu.Unlock()
	if resumed {
		s.adoptParked(streams)
	}
}

// adoptParked moves claimed streams onto this Session under their stream IDs. They
// stay parked until the peer's RESUME entry is applied.
func (s *Session) adoptParked(streams map[uint16]*resumeStream) {
	s.res.mu.Lock()
	if s.res.pending == nil {
		s.res.pending = make(map[uint16]*tcpStream)
	}
	s.res.mu.Unlock()
	for id, rs := range streams {
		st := rs.owner
		if st == nil {
			continue
		}
		if st.closed.Load() || st.isReadClosed() {
			st.forceClose(ErrResumeExpired)
			continue
		}
		st.sendMu.Lock()
		st.sessp.Store(s)
		st.sendMu.Unlock()
		s.streamsMu.Lock()
		s.streams[id] = st
		s.streamsMu.Unlock()
		s.res.mu.Lock()
		s.res.pending[id] = st
		s.res.mu.Unlock()
	}
}

// startResumeExchange sends this side's RESUME after a resumed handshake and arms the
// timeout that resets adopted streams if the peer's RESUME FINAL never arrives.
func (s *Session) startResumeExchange(ctx context.Context) {
	s.res.mu.Lock()
	if !s.res.active || !s.res.resumed {
		s.res.mu.Unlock()
		return
	}
	states := make([]proto.ResumeStreamState, 0, len(s.res.pending))
	for _, st := range s.res.pending {
		states = append(states, st.rs.state())
	}
	early := s.res.early
	s.res.early = nil
	s.res.timer = time.AfterFunc(resumePeerTimeout, func() { s.resetPendingResume(ErrResumeExpired) })
	s.res.mu.Unlock()
	for _, f := range proto.EncodeResume(states) {
		if err := s.enqueueCtrl(ctx, f); err != nil {
			return
		}
	}
	for _, f := range early {
		s.handleResumeFrame(f)
	}
}

// resetPendingResume resets adopted streams still waiting for the peer's RESUME.
func (s *Session) resetPendingResume(err error) {
	s.res.mu.Lock()
	pending := s.res.pending
	s.res.pending = nil
	s.res.plans = nil
	s.res.mu.Unlock()
	for id, st := range pending {
		s.resetStream(id, st, err)
	}
}

func (s *Session) resetStream(id uint16, st *tcpStream, err error) {
	s.streamsMu.Lock()
	if s.streams[id] == st {
		delete(s.streams, id)
	}
	s.streamsMu.Unlock()
	_ = s.enqueueCtrlNonBlock(proto.EncodeTCPClose(id, proto.TCPCloseRST))
	st.forceClose(err)
}

// handleResumeFrame applies the peer's RESUME entries. Accounting runs inline (in
// frame order, so later TCP_WINDOW credit is not double counted); retransmits run in
// a goroutine so the read loop never blocks on the data queue.
func (s *Session) handleResumeFrame(f proto.Frame) {
	states, final, err := proto.DecodeResume(f.Payload)
	if err != nil {
		return
	}
	s.res.mu.Lock()
	if !s.res.active {
		s.res.mu.Unlock()
		return
	}
	if s.res.timer == nil && s.res.resumed {
		// Still in the handshake: apply after our own RESUME is queued.
		s.res.early = append(s.res.early, f)
		s.res.mu.Unlock()
		return
	}
	if s.res.plans == nil {
		s.res.plans = make(map[uint16]resumePlan)
	}
	var resets []uint16
	type bad struct {
		id uint16
		st *tcpStream
	}
	var failed []bad
	for _, e := range states {
		st := s.res.pending[e.StreamID]
		if st == nil {
			resets = append(resets, e.StreamID)
			continue
		}
		plan, err := st.rs.resume(e)
		if err != nil {
			delete(s.res.pending, e.StreamID)
			failed = append(failed, bad{e.StreamID, st})
			continue
		}
		if plan.creditAdd > 0 {
			st.sendWin.Add(plan.creditAdd)
		}
		s.res.plans[e.StreamID] = plan
	}
	var run map[uint16]resumePlan
	var pending map[uint16]*tcpStream
	if final {
		if s.res.timer != nil {
			s.res.timer.Stop()
		}
		run, pending = s.res.plans, s.res.pending
		s.res.plans, s.res.pending = nil, nil
	}
	s.res.mu.Unlock()

	for _, id := range resets {
		s.streamsMu.Lock()
		_, known := s.streams[id]
		s.streamsMu.Unlock()
		if !known {
			_ = s.enqueueCtrlNonBlock(proto.EncodeTCPClose(id, proto.TCPCloseRST))
		}
	}
	for _, b := range failed {
		s.resetStream(b.id, b.st, ErrReplayGap)
	}
	if !final {
		return
	}
	for id, st := range pending {
		if _, ok := run[id]; !ok {
			s.resetStream(id, st, ErrResumeExpired) // listed by only one side
		}
	}
	if len(run) > 0 {
		go s.runResumePlans(pending, run)
	}
}

// runResumePlans resends unacknowledged bytes (and FIN) ahead of any new data, then
// unparks the streams.
func (s *Session) runResumePlans(streams map[uint16]*tcpStream, plans map[uint16]resumePlan) {
	for id, plan := range plans {
		st := streams[id]
		if st == nil {
			continue
		}
		st.sendMu.Lock()
		pc := st.parkChan()
		ok := st.sess() == s
		for data := plan.retransmit; ok && len(data) > 0; {
			n := min(len(data), maxTCPChunk)
			payload := make([]byte, n)
			copy(payload, data[:n])
			ok = s.enqueueStream(context.Background, proto.Frame{Type: proto.TypeTCPData, StreamID: id, Payload: payload}) == nil
			data = data[n:]
		}
		if ok && plan.resendFIN {
			ok = s.enqueueStream(context.Background, proto.EncodeTCPClose(id, proto.TCPCloseFIN)) == nil
		}
		if ok && !s.IsClosed() {
			st.unparkIf(pc)
		}
		st.sendMu.Unlock()
		if ok {
			s.queueOwedWindow(st)
		}
	}
}

// queueOwedWindow schedules a TCP_WINDOW for credit already owed in st.pendingAck:
// reads done while parked (queued on the dead session) or credit put back by
// flushPendingWindows because the stream moved. queueWindowAck(st, 0) would skip it,
// and without that credit the peer never sends again.
func (s *Session) queueOwedWindow(st *tcpStream) {
	if st.pendingAck.Load() == 0 {
		return
	}
	s.winMu.Lock()
	if s.winPending == nil {
		s.winPending = make(map[uint16]*tcpStream)
	}
	s.winPending[st.id] = st
	s.winMu.Unlock()
	select {
	case s.winNotify <- struct{}{}:
	default:
	}
}

// sendTCPAck tells the peer how many stream bytes arrived (trims its replay buffer).
func (st *tcpStream) sendTCPAck(total uint64) {
	st.ackSent.Store(total)
	_ = st.sess().enqueueCtrlNonBlock(proto.EncodeTCPAck(st.id, total))
}

// sendResumeAcks runs on the keepalive tick: ACK any stream with unacked receipts.
func (s *Session) sendResumeAcks() {
	if !s.resumeActive() {
		return
	}
	s.streamsMu.Lock()
	streams := make([]*tcpStream, 0, len(s.streams))
	for _, st := range s.streams {
		if st.rs != nil {
			streams = append(streams, st)
		}
	}
	s.streamsMu.Unlock()
	for _, st := range streams {
		st.rs.mu.Lock()
		total := st.rs.rxTotal
		st.rs.mu.Unlock()
		if total > st.ackSent.Load() {
			st.sendTCPAck(total)
		}
	}
}

// resumeParkable reports whether a session ending with err parks its streams.
func resumeParkable(err error) bool {
	return err != nil && !errors.Is(err, ErrSessionClosed) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// parkForResume (called before doneCh closes) marks resumable streams parked and
// removes them from the session, so failWaitersAndStreams leaves them alone.
func (s *Session) parkForResume(err error) map[uint16]*resumeStream {
	s.res.mu.Lock()
	active, token := s.res.active, s.res.token
	if s.res.timer != nil {
		s.res.timer.Stop()
	}
	s.res.pending, s.res.plans, s.res.early = nil, nil, nil
	s.res.mu.Unlock()
	if !active || token == "" || s.resumeVault() == nil || !resumeParkable(err) {
		return nil
	}
	parked := make(map[uint16]*resumeStream)
	s.streamsMu.Lock()
	for id, st := range s.streams {
		if st.rs == nil || st.closed.Load() || st.isReadClosed() {
			continue
		}
		st.park()
		parked[id] = st.rs
		delete(s.streams, id)
	}
	s.streamsMu.Unlock()
	if len(parked) == 0 {
		return nil
	}
	return parked
}

// vaultParked stores parked streams; expiry, eviction or refusal resets them.
func (s *Session) vaultParked(parked map[uint16]*resumeStream) {
	s.res.mu.Lock()
	token, bind := s.res.token, s.res.bind
	s.res.mu.Unlock()
	stats := &s.opts.ResumeVault.stats
	s.resumeVault().park(token, bind, parked, func(err error) {
		stats.expired.Add(1)
		for _, rs := range parked {
			if rs.owner != nil {
				rs.owner.forceClose(err)
			}
		}
	})
}

// unparkIf unparks only if the stream is still parked on ch (a newer park wins).
func (st *tcpStream) unparkIf(ch <-chan struct{}) {
	st.parkMu.Lock()
	if st.parkCh != nil && (<-chan struct{})(st.parkCh) == ch {
		close(st.parkCh)
		st.parkCh = nil
	}
	st.parkMu.Unlock()
}

// ResumeStatus is the telemetry view of the daemon-wide resume vault.
type ResumeStatus struct {
	Enabled        bool   `json:"enabled"`
	ParkedSessions int    `json:"parked_sessions"`
	ParkedStreams  int    `json:"parked_streams"`
	ResumedTotal   uint64 `json:"resumed_total"`
	ExpiredTotal   uint64 `json:"expired_total"`
}

// Status reports parked sessions/streams and lifetime resume/expiry counts.
func (v *ResumeVault) Status() ResumeStatus {
	if v == nil {
		return ResumeStatus{}
	}
	st := ResumeStatus{Enabled: true, ResumedTotal: v.stats.resumed.Load(), ExpiredTotal: v.stats.expired.Load()}
	v.v.mu.Lock()
	st.ParkedSessions = len(v.v.parked)
	for _, p := range v.v.parked {
		st.ParkedStreams += len(p.streams)
	}
	v.v.mu.Unlock()
	return st
}
