package session

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/signal"
)

// Manager tracks active multi-device TX sessions, selects the primary Forward Tether
// uplink with automatic failover, and routes Virtual LAN peer-to-peer packets.
type Manager struct {
	leases *config.LeaseStore

	mu          sync.RWMutex
	sessions    map[string]*Session
	order       []string
	byIP        map[netip.Addr]*Session
	primary     string
	inboundIPFn func(serial string, pkt []byte)
	onChange    func()
	logf        func(level, format string, args ...any)

	// pinned is the phone the user chose as primary (SetPrimary). It keeps the role
	// while healthy and gets it back once it has been healthy for primaryRecoverAfter.
	pinned string
	// primarySince is when the current primary took the role (rate-limits speed moves).
	primarySince time.Time

	// bonding spreads new outbound connections across every Forward-ready phone
	// instead of sending them all to the primary. load counts the connections each
	// session is carrying because AcquireForward handed it out (shown in status).
	bonding bool
	load    map[*Session]int
	// speed holds each phone's measured throughput (see SampleRates), which sets its
	// share of new connections while bonding.
	speed map[*Session]*linkSpeed
	// health tracks each phone's link stability by serial (it survives reconnects),
	// so a flaky phone (weak Wi-Fi) gets few new connections until it proves stable.
	health map[string]*linkHealth
	// bp is the bonding policy state (mode, destination stickiness, spill-over).
	bp  bondPolicy
	now func() time.Time
	// openTCP opens a forwarded TCP stream over a session; tests replace it.
	openTCP func(ctx context.Context, s *Session, dst netip.AddrPort) (net.Conn, error)

	// coach tracks each phone's radio quality and heat (signal_coach.go).
	coach signalCoach
}

// linkHealth is one phone's recent stability record.
type linkHealth struct {
	connectedAt time.Time
	drops       []time.Time // link drops within bondFlapWindow
	dialFails   int         // consecutive dials that timed out or hit a dead session
	lastFailAt  time.Time   // when the last of those happened
	// badAt is the last time a primary check saw this phone below full health (silent,
	// on probation, failing dials).
	badAt time.Time
}

// PhoneHealth is one phone's link health as shown in status.
type PhoneHealth struct {
	Health float64 `json:"health"` // 0..1: share of its speed-based weight it gets right now
	Drops  int     `json:"drops"`  // link drops within the last bondFlapWindow (10 min)
}

// linkSpeed tracks one phone's throughput for speed-weighted bonding.
type linkSpeed struct {
	lastBytes uint64
	lastAt    time.Time
	rate      float64 // bytes/s over the last sample
	peak      float64 // best recent bytes/s; decays slowly so it follows the phone's current signal
	avg       float64 // sustained bytes/s (moving average over ~bondSustainTau)
	credit    float64 // smooth weighted round-robin state
}

const (
	// bondPeakHalfLife is how fast a phone's remembered best speed fades.
	bondPeakHalfLife = 5 * time.Minute
	// bondMinMeasured: below this peak (bytes/s, ~2 Mbit/s) speeds count as unmeasured
	// and all phones get equal shares.
	bondMinMeasured = 256 * 1024
	// bondMinShare keeps every healthy phone's weight at least this fraction of the
	// fastest phone's, so a slow or busy phone still gets traffic and gets re-measured.
	bondMinShare = 0.25
	// bondStaleAfter: a phone that has sent nothing (not even a keepalive reply) for
	// this long gets no new connections and loses the primary role; Wi-Fi keepalives
	// run every 2 s. This is deliberately far below the Wi-Fi dead-link timeout, which
	// lets a weak link ride out a blip without new connections stalling on it.
	bondStaleAfter = 5 * time.Second
	// bondFlapWindow and bondFlapProbation: each link drop in the window makes a
	// phone earn its full share back over this much stable uptime.
	bondFlapWindow    = 10 * time.Minute
	bondFlapProbation = 45 * time.Second
	// bondFirstTryTimeout caps a dial attempt when another phone could take over,
	// so a stalled weak link costs a few seconds instead of the full dial timeout.
	bondFirstTryTimeout = 4 * time.Second
	// bondMinHealth: below this health factor a phone gets no new connections.
	bondMinHealth = 0.05
	// bondDialForgive: failed-dial penalties lapse after this long without a new
	// failure. A sidelined phone gets no dials, so it could never clear the penalty
	// by succeeding; this gives it a fresh chance.
	bondDialForgive = 30 * time.Second

	// Automatic primary (see maintainPrimaryLocked).
	// primaryWeakHealth: below this the primary hands over to a stably healthy phone.
	primaryWeakHealth = 0.5
	// primaryGoodHealth: at or above this a phone counts as fully healthy.
	primaryGoodHealth = 0.99
	// primaryRecoverAfter: how long a phone must stay fully healthy before it can take
	// the role back (pinned phone) or take it for being faster.
	primaryRecoverAfter = 30 * time.Second
	// primarySpeedMargin and primarySpeedDwell: with bonding on, a stably healthy phone
	// whose recent best speed is this many times the primary's takes over, at most
	// once per dwell.
	primarySpeedMargin = 2.0
	primarySpeedDwell  = time.Minute
)

// NewManager creates a multi-device Session Manager backed by an optional LeaseStore.
func NewManager(leases *config.LeaseStore) *Manager {
	return &Manager{
		leases:   leases,
		sessions: make(map[string]*Session),
		byIP:     make(map[netip.Addr]*Session),
		load:     make(map[*Session]int),
		speed:    make(map[*Session]*linkSpeed),
		health:   make(map[string]*linkHealth),
		bp:       bondPolicy{stickyTTL: DefaultBondSticky},
		now:      time.Now,
	}
}

func (m *Manager) healthLocked(serial string) *linkHealth {
	h := m.health[serial]
	if h == nil {
		h = &linkHealth{}
		m.health[serial] = h
	}
	return h
}

// healthFactorLocked returns 0..1: how much of its speed-based share a phone gets
// right now. 0 when it has gone silent; reduced after recent drops (until it has
// been up long enough) and after consecutive failed dials.
func (m *Manager) healthFactorLocked(s *Session, now time.Time) float64 {
	if last := s.lastActivityUnixNano.Load(); last > 0 && now.Sub(time.Unix(0, last)) > bondStaleAfter {
		return 0
	}
	h := m.health[s.Serial()]
	if h == nil {
		return 1
	}
	f := 1.0
	drops := recentDrops(h, now)
	if drops > 0 && !h.connectedAt.IsZero() {
		up := now.Sub(h.connectedAt)
		f = min(1, up.Seconds()/(bondFlapProbation.Seconds()*float64(drops)))
	}
	if h.dialFails > 0 && now.Sub(h.lastFailAt) < bondDialForgive {
		f *= math.Pow(0.5, float64(min(h.dialFails, 6)))
	}
	if f < bondMinHealth {
		return 0
	}
	return f
}

// noteDial records whether a dial over serial worked; only link-type failures
// (timeouts, dead session) count against the phone, not refused destinations.
func (m *Manager) noteDial(sess *Session, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.healthLocked(sess.Serial())
	switch {
	case err == nil:
		h.dialFails = 0
	case errors.Is(err, context.DeadlineExceeded) || sess.IsClosed():
		if m.now().Sub(h.lastFailAt) >= bondDialForgive {
			h.dialFails = 0 // old streak already forgiven: start over
		}
		h.dialFails++
		h.lastFailAt = m.now()
	}
}

// forwardReadyOthersLocked counts Forward-ready phones not in skip.
func (m *Manager) forwardReadyOthersLocked(skip []string) int {
	n := 0
	for _, serial := range m.order {
		if !slices.Contains(skip, serial) && m.isForwardReadyLocked(serial) {
			n++
		}
	}
	return n
}

// SetBonding is the legacy on/off switch: on = SetBondMode(BondSpread) (spread every
// new connection, the original bonding), off = SetBondMode(BondOff). The daemon uses
// SetBondMode with the configured mode instead.
func (m *Manager) SetBonding(on bool) {
	if on {
		m.SetBondMode(BondSpread)
	} else {
		m.SetBondMode(BondOff)
	}
}

// Bonding reports whether phone bonding is on (mode auto or spread).
func (m *Manager) Bonding() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.bonding
}

// AcquireForward picks the phone that should carry one new outbound connection and
// returns a release func that the caller must call once when the connection ends.
// Sessions listed in skip (by serial) are not picked, so a caller can retry on a
// different phone after a failed dial.
//
// Bonding off: the primary (skip honored, no fallback). Spread: a smooth weighted
// round-robin over the Forward-ready phones, each weighted by its spare speed (recent
// best minus what it is carrying now), so a phone twice as fast gets twice the new
// connections and a busy phone gets fewer. Unmeasured phones share equally. Auto: see
// BondAuto (AcquireForwardTo adds destination stickiness). Returns nil when no phone
// qualifies; release is then a no-op.
func (m *Manager) AcquireForward(skip ...string) (*Session, func()) {
	return m.acquireForward("", skip)
}

// maxBondDialTries caps how many phones DialForward tries for one connection.
const maxBondDialTries = 3

// DialForward opens a Forward Tether TCP stream to dst over the phone AcquireForward
// picks. With bonding on, a failed dial is retried on the next phone; with bonding
// off only the primary is tried, as before. The returned conn gives its slot back
// when closed. Each try gets its own timeout.
func (m *Manager) DialForward(ctx context.Context, dst netip.AddrPort, timeout time.Duration) (net.Conn, *Session, error) {
	var (
		tried    []string
		timedOut []*Session // live phones whose try timed out, judged at the end
		lastErr  error
	)
	open := m.openTCP
	if open == nil {
		open = func(ctx context.Context, s *Session, dst netip.AddrPort) (net.Conn, error) {
			return s.OpenTCP(ctx, dst)
		}
	}
	host, _ := ctx.Value(destHostKey{}).(string)
	key := bondKey(host, dst) // auto bonding keeps each site on one phone
	for range maxBondDialTries {
		sess, release := m.acquireForward(key, tried)
		if sess == nil {
			break
		}
		tryTimeout := timeout
		m.mu.RLock()
		if m.bonding && m.forwardReadyOthersLocked(append(tried, sess.Serial())) > 0 {
			tryTimeout = min(timeout, bondFirstTryTimeout) // another phone can take over
		}
		m.mu.RUnlock()
		dialCtx, cancel := context.WithTimeout(ctx, tryTimeout)
		conn, err := open(dialCtx, sess, dst)
		cancel()
		if err == nil {
			m.noteDial(sess, nil)
			// A timeout counts against a phone only when another phone then reached
			// the same destination: the link was at fault, not the destination.
			for _, t := range timedOut {
				m.noteDial(t, context.DeadlineExceeded)
			}
			return &releaseConn{Conn: conn, release: release}, sess, nil
		}
		switch {
		case sess.IsClosed():
			m.noteDial(sess, err) // the link died under the dial: always its fault
		case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
			timedOut = append(timedOut, sess)
		}
		release()
		lastErr = err
		tried = append(tried, sess.Serial())
		if ctx.Err() != nil {
			break
		}
	}
	if lastErr == nil {
		lastErr = errors.New("session manager: no phone connected in forward mode")
	}
	return nil, nil, lastErr
}

// releaseConn calls release once when the connection is closed.
type releaseConn struct {
	net.Conn
	release func()
}

func (c *releaseConn) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}

// CloseWrite half-closes when the wrapped conn supports it, else closes it fully.
func (c *releaseConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}

// bondWeightsLocked returns each candidate's share weight: its spare speed, floored
// at bondMinShare of the fastest phone's best speed; all 1 when nothing is measured.
func (m *Manager) bondWeightsLocked(cands []*Session) []float64 {
	maxPeak := 0.0
	for _, c := range cands {
		if ls := m.speed[c]; ls != nil {
			maxPeak = max(maxPeak, ls.peak)
		}
	}
	now := m.now()
	w := make([]float64, len(cands))
	base := make([]float64, len(cands))
	total := 0.0
	for i, c := range cands {
		if maxPeak < bondMinMeasured {
			base[i] = 1
		} else {
			spare := 0.0
			if ls := m.speed[c]; ls != nil {
				spare = ls.peak - ls.rate
			}
			base[i] = max(spare, bondMinShare*maxPeak)
		}
		w[i] = base[i] * m.healthFactorLocked(c, now)
		total += w[i]
	}
	if total == 0 {
		return base // every phone looks unhealthy: still use them rather than none
	}
	return w
}

// pickWeightedLocked runs one step of smooth weighted round-robin (as in nginx):
// picks spread out evenly in proportion to the weights, with no bursts to one phone.
func (m *Manager) pickWeightedLocked(cands []*Session) *Session {
	if len(cands) == 0 {
		return nil
	}
	return m.pickByWeightsLocked(cands, m.bondWeightsLocked(cands))
}

// SampleRates measures each phone's throughput from its byte counters. The daemon
// calls it about once a second; bonding uses the result to size each phone's share.
func (m *Manager) SampleRates(now time.Time) {
	m.mu.Lock()
	m.sampleRatesLocked(now)
	// Re-check the primary every sample, so a silent primary is replaced within about
	// a second even when nothing asks for it, and short silences are noticed.
	sw := m.maintainPrimaryLocked(m.now())
	bondEvents := m.updateBondPolicyLocked(now)
	onChange, logf := m.onChange, m.logf
	m.mu.Unlock()
	announceSwitch(sw, onChange, logf)
	for _, ev := range bondEvents {
		if logf != nil {
			logf("info", "%s", ev)
		}
	}
}

func (m *Manager) sampleRatesLocked(now time.Time) {
	live := make(map[*Session]bool, len(m.sessions))
	for _, s := range m.sessions {
		live[s] = true
		bytes := s.rxBytes.Load() + s.txBytes.Load()
		ls := m.speed[s]
		if ls == nil {
			m.speed[s] = &linkSpeed{lastBytes: bytes, lastAt: now}
			continue
		}
		if ls.lastAt.IsZero() {
			ls.lastBytes, ls.lastAt = bytes, now
			continue
		}
		dt := now.Sub(ls.lastAt)
		if dt < 200*time.Millisecond {
			continue
		}
		ls.rate = float64(bytes-ls.lastBytes) / dt.Seconds()
		decay := math.Pow(0.5, dt.Seconds()/bondPeakHalfLife.Seconds())
		ls.peak = max(ls.rate, ls.peak*decay)
		ls.avg = ewmaRate(ls.avg, ls.rate, dt)
		ls.lastBytes, ls.lastAt = bytes, now
	}
	for s := range m.speed {
		if !live[s] {
			delete(m.speed, s)
		}
	}
}

// BondHealth returns each connected phone's health (0..1) and recent drop count, by serial.
func (m *Manager) BondHealth() map[string]PhoneHealth {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := m.now()
	out := make(map[string]PhoneHealth, len(m.sessions))
	for serial, s := range m.sessions {
		ph := PhoneHealth{Health: m.healthFactorLocked(s, now)}
		if h := m.health[serial]; h != nil {
			ph.Drops = recentDrops(h, now)
		}
		out[serial] = ph
	}
	return out
}

func recentDrops(h *linkHealth, now time.Time) int {
	n := 0
	for _, t := range h.drops {
		if now.Sub(t) <= bondFlapWindow {
			n++
		}
	}
	return n
}

// BondShares returns each Forward-ready phone's current share of new (non-sticky)
// connections under the bonding mode (0..1, by serial), or nil when bonding is off.
func (m *Manager) BondShares() map[string]float64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.bondSharesLocked(m.forwardCandsLocked(nil))
}

// BondLoad returns how many open connections AcquireForward has handed to each phone, by serial.
func (m *Manager) BondLoad() map[string]int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]int, len(m.load))
	for s, n := range m.load {
		out[s.Serial()] += n
	}
	return out
}

// Register adds or replaces an active session by serial, assigns persistent LAN IPs
// when a LeaseStore is configured, and wires automatic failover on close/dead-link.
func (m *Manager) Register(s *Session) error {
	if s == nil {
		return errors.New("session manager: nil session")
	}
	if s.IsClosed() {
		return ErrSessionClosed
	}
	serial := s.Serial()
	if serial == "" {
		return errors.New("session manager: session missing serial")
	}

	v4, v6 := s.IPv4(), s.IPv6()
	if (!v4.IsValid() || !v6.IsValid()) && m.leases != nil {
		leaseKey := s.DeviceID()
		if leaseKey == "" {
			leaseKey = serial
		}
		allocV4, allocV6, err := m.leases.Allocate(leaseKey)
		if err != nil {
			return fmt.Errorf("allocate lease for %q: %w", leaseKey, err)
		}
		if !v4.IsValid() {
			v4 = allocV4.Unmap()
		}
		if !v6.IsValid() {
			v6 = allocV6.Unmap()
		}
		s.setAssignedIPs(v4, v6)
	}

	m.mu.Lock()
	if old, exists := m.sessions[serial]; exists {
		m.removeIPRefsLocked(old)
	} else {
		m.order = append(m.order, serial)
	}
	m.sessions[serial] = s
	m.healthLocked(serial).connectedAt = m.now()
	if v4.IsValid() {
		m.byIP[v4.Unmap()] = s
	}
	if v6.IsValid() {
		m.byIP[v6.Unmap()] = s
	}
	inboundFn := m.inboundIPFn
	sw := m.maintainPrimaryLocked(m.now())
	onChange, logf := m.onChange, m.logf
	m.mu.Unlock()
	logSwitch(sw, logf) // onChange runs below

	if inboundFn != nil {
		s.SetInboundIPHandler(func(pkt []byte) {
			inboundFn(serial, pkt)
		})
	}
	s.setPeerStatsHook(func(name string, st proto.StatsPayload) {
		m.coach.observe(serial, name, st, m.now())
	})
	s.addOnClose(func() {
		m.handleSessionClosed(serial, s)
	})
	if onChange != nil {
		onChange()
	}
	return nil
}

// Unregister removes the session identified by serial and fails over the primary uplink if needed.
func (m *Manager) Unregister(serial string) {
	m.mu.Lock()
	s, ok := m.sessions[serial]
	if !ok {
		m.mu.Unlock()
		return
	}
	sw := m.removeSessionLocked(serial, s)
	onChange, logf := m.onChange, m.logf
	m.mu.Unlock()

	logSwitch(sw, logf)
	if onChange != nil {
		onChange()
	}
}

func (m *Manager) handleSessionClosed(serial string, closedSess *Session) {
	m.mu.Lock()
	cur, ok := m.sessions[serial]
	if !ok || cur != closedSess {
		m.mu.Unlock()
		return
	}
	h := m.healthLocked(serial)
	now := m.now()
	h.drops = append(slices.DeleteFunc(h.drops, func(t time.Time) bool { return now.Sub(t) > bondFlapWindow }), now)
	h.badAt = now
	sw := m.removeSessionLocked(serial, closedSess)
	onChange, logf := m.onChange, m.logf
	m.mu.Unlock()

	logSwitch(sw, logf)
	if onChange != nil {
		onChange()
	}
}

// removeSessionLocked drops serial and, if it was the primary, picks a new one.
func (m *Manager) removeSessionLocked(serial string, s *Session) *primarySwitch {
	delete(m.sessions, serial)
	m.order = slices.DeleteFunc(m.order, func(id string) bool {
		return id == serial
	})
	m.removeIPRefsLocked(s)
	return m.maintainPrimaryLocked(m.now())
}

func (m *Manager) removeIPRefsLocked(s *Session) {
	for ip, target := range m.byIP {
		if target == s {
			delete(m.byIP, ip)
		}
	}
}

func (m *Manager) isForwardReadyLocked(serial string) bool {
	s, ok := m.sessions[serial]
	if !ok || s == nil {
		return false
	}
	return s.CanForward()
}

// primarySwitch records an automatic change of primary phone, for the log.
type primarySwitch struct {
	from   string // previous primary's serial ("" when there was none)
	to     *Session
	reason string
}

// primaryCand is one Forward-ready phone as the primary check sees it.
type primaryCand struct {
	s      *Session
	health float64
	peak   float64
	sig    signal.Rank // radio quality / heat from the signal coach
}

// maintainPrimaryLocked keeps the primary (DNS-over-UDP, ping, self-test, and all
// traffic with bonding off) on a healthy phone:
//
//   - no usable primary: the pinned phone if fully healthy, else the healthiest
//     (with bonding on, also fastest) phone, else the first registered;
//   - primary silent for bondStaleAfter or sidelined (health 0): fail over at once to
//     any phone that is not;
//   - primary weak (health < primaryWeakHealth, e.g. dials timing out): move to a
//     phone that has been fully healthy for primaryRecoverAfter;
//   - a user-pinned phone keeps the role while healthy and gets it back once it has
//     been fully healthy for primaryRecoverAfter;
//   - with bonding on (where both phones carry traffic, so speeds compare), move to a
//     stably healthy phone at least primarySpeedMargin times faster, at most once per
//     primarySpeedDwell, unless the primary is pinned.
//
// Returns the switch made, or nil.
func (m *Manager) maintainPrimaryLocked(now time.Time) *primarySwitch {
	var buf [4]primaryCand
	cands := buf[:0]
	cur, pin := -1, -1
	maxPeak := 0.0
	for _, serial := range m.order {
		if !m.isForwardReadyLocked(serial) {
			continue
		}
		s := m.sessions[serial]
		c := primaryCand{s: s, health: m.healthFactorLocked(s, now), sig: m.coach.rank(serial, now)}
		if ls := m.speed[s]; ls != nil {
			c.peak = ls.peak
		}
		if c.health < primaryGoodHealth {
			m.healthLocked(serial).badAt = now
		}
		maxPeak = max(maxPeak, c.peak)
		if serial == m.primary {
			cur = len(cands)
		}
		if serial == m.pinned {
			pin = len(cands)
		}
		cands = append(cands, c)
	}
	if len(cands) == 0 {
		m.primary = ""
		return nil
	}

	score := func(i int) float64 {
		c := cands[i]
		if !m.bonding || maxPeak < bondMinMeasured {
			return c.health
		}
		return c.health * max(c.peak/maxPeak, bondMinShare)
	}
	stable := func(i int) bool {
		if cands[i].health < primaryGoodHealth {
			return false
		}
		h := m.healthLocked(cands[i].s.Serial())
		last := h.badAt
		if h.connectedAt.After(last) {
			last = h.connectedAt
		}
		return now.Sub(last) >= primaryRecoverAfter
	}
	// better reports whether i beats b. Health (and, bonding, speed) decides; only
	// between two fully healthy phones does the signal coach weigh in (a modest
	// radio-quality factor, then a tie-break toward the cooler / plugged-in phone).
	better := func(i, b int) bool {
		si, sb := score(i), score(b)
		if cands[i].health >= primaryGoodHealth && cands[b].health >= primaryGoodHealth {
			si *= signalFactor(cands[i].sig)
			sb *= signalFactor(cands[b].sig)
			if d := si - sb; d <= primaryTieMargin*max(si, sb) && -d <= primaryTieMargin*max(si, sb) {
				return coolerOrPlugged(cands[i].sig, cands[b].sig)
			}
		}
		return si > sb
	}
	// best returns the best phone other than skip that passes ok: the pinned phone
	// when it qualifies and is fully healthy, else the best by better (registration
	// order breaks ties).
	best := func(skip int, ok func(int) bool) int {
		if pin >= 0 && pin != skip && ok(pin) && cands[pin].health >= primaryGoodHealth {
			return pin
		}
		b := -1
		for i := range cands {
			if i != skip && ok(i) && (b < 0 || better(i, b)) {
				b = i
			}
		}
		return b
	}
	alive := func(i int) bool { return score(i) > 0 }
	switchTo := func(i int, reason string) *primarySwitch {
		sw := &primarySwitch{from: m.primary, to: cands[i].s, reason: reason}
		m.primary = cands[i].s.Serial()
		m.primarySince = now
		return sw
	}

	if cur < 0 {
		pick := 0 // nothing alive: first registered (or pinned) rather than none
		if b := best(-1, alive); b >= 0 {
			pick = b
		} else if pin >= 0 {
			pick = pin
		}
		reason := "previous primary disconnected"
		if m.primary == "" {
			reason = "first phone ready"
		}
		return switchTo(pick, reason)
	}
	if cands[cur].health == 0 {
		if b := best(cur, alive); b >= 0 {
			return switchTo(b, fmt.Sprintf("primary silent over %s or failing", bondStaleAfter))
		}
		return nil
	}
	if cands[cur].health < primaryWeakHealth {
		if b := best(cur, stable); b >= 0 {
			return switchTo(b, fmt.Sprintf("primary unhealthy (health %.0f%%)", cands[cur].health*100))
		}
		return nil
	}
	if pin >= 0 && pin != cur && stable(pin) {
		return switchTo(pin, "pinned phone healthy again")
	}
	if m.bonding && cur != pin && now.Sub(m.primarySince) >= primarySpeedDwell {
		if b := best(cur, stable); b >= 0 && cands[b].peak >= bondMinMeasured && cands[b].peak >= primarySpeedMargin*cands[cur].peak {
			return switchTo(b, fmt.Sprintf("%.1f Mbit/s vs %.1f Mbit/s", cands[b].peak*8/1e6, cands[cur].peak*8/1e6))
		}
	}
	// Signal coach: leave a healthy primary with very poor signal or overheating for a
	// stably healthy phone that is clearly better off (rate-limited, never when pinned).
	if cur != pin && now.Sub(m.primarySince) >= primarySignalDwell {
		if b := best(cur, stable); b >= 0 {
			if why := signalMoveReason(cands[cur].sig, cands[b].sig); why != "" {
				return switchTo(b, why)
			}
		}
	}
	return nil
}

// logSwitch logs an automatic change of primary (not the first pick). Call it without m.mu.
func logSwitch(sw *primarySwitch, logf func(level, format string, args ...any)) {
	if sw == nil || logf == nil || sw.from == "" || sw.from == sw.to.Serial() {
		return
	}
	name := sw.to.Stats().DeviceName
	if name == "" {
		name = sw.to.Serial()
	}
	logf("info", "primary uplink now %s (%s), was %s: %s", name, sw.to.Serial(), sw.from, sw.reason)
}

// announceSwitch logs a primary change made outside register/unregister and runs
// onChange so status, DNS and the gateway follow it. Call it without m.mu.
func announceSwitch(sw *primarySwitch, onChange func(), logf func(level, format string, args ...any)) {
	if sw == nil {
		return
	}
	logSwitch(sw, logf)
	if onChange != nil {
		onChange()
	}
}

// PrimaryForward returns the active primary Forward Tether session, failing over
// automatically when the primary is closed, no longer Forward-capable, silent, or
// unhealthy (see maintainPrimaryLocked).
func (m *Manager) PrimaryForward() *Session {
	m.mu.Lock()
	sw := m.maintainPrimaryLocked(m.now())
	var p *Session
	if m.primary != "" {
		p = m.sessions[m.primary]
	}
	onChange, logf := m.onChange, m.logf
	m.mu.Unlock()
	if sw != nil {
		go announceSwitch(sw, onChange, logf) // callers sit on packet and DNS paths
	}
	return p
}

// SetPrimary pins serial as the primary Forward Tether uplink. The pin holds while the
// phone is healthy; if it goes silent or fails another phone takes over, and the pinned
// phone gets the role back once it has been healthy for primaryRecoverAfter.
func (m *Manager) SetPrimary(serial string) error {
	m.mu.Lock()
	s, ok := m.sessions[serial]
	if !ok || s == nil || s.IsClosed() {
		m.mu.Unlock()
		return fmt.Errorf("session manager: device %q is not connected", serial)
	}
	if !s.CanForward() {
		m.mu.Unlock()
		return fmt.Errorf("session manager: device %q is not in forward mode", serial)
	}
	m.primary = serial
	m.pinned = serial
	m.primarySince = m.now()
	onChange := m.onChange
	m.mu.Unlock()

	if onChange != nil {
		onChange()
	}
	return nil
}

// BySerial returns the registered session for serial, or nil if absent.
func (m *Manager) BySerial(serial string) *Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessions[serial]
}

// ByIP returns the registered session owning virtual LAN IP ip, or nil if none matches.
func (m *Manager) ByIP(ip netip.Addr) *Session {
	if !ip.IsValid() {
		return nil
	}
	ip = ip.Unmap()
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.byIP[ip]
}

// RouteLAN delivers a raw L3 packet directly to the peer session owning dstIP if
// dstIP is an active peer device in the Virtual LAN (and not srcSerial itself).
// Returns true if the packet was matched and dispatched to a peer session.
func (m *Manager) RouteLAN(srcSerial string, dstIP netip.Addr, pkt []byte) bool {
	if !dstIP.IsValid() || len(pkt) == 0 {
		return false
	}
	dstIP = dstIP.Unmap()

	m.mu.RLock()
	target := m.byIP[dstIP]
	m.mu.RUnlock()

	if target == nil || target.IsClosed() || !target.CanLAN() {
		return false
	}
	if srcSerial != "" && target.Serial() == srcSerial {
		return false
	}
	if err := target.SendIP(pkt); err != nil {
		return false
	}
	return true
}

// All returns all currently registered sessions in deterministic registration order.
func (m *Manager) All() []*Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Session, 0, len(m.order))
	for _, serial := range m.order {
		if s, ok := m.sessions[serial]; ok {
			out = append(out, s)
		}
	}
	return out
}

// SetInboundIPHandler installs a shared L3 packet sink on all current and future
// sessions registered with this Manager.
func (m *Manager) SetInboundIPHandler(fn func(serial string, pkt []byte)) {
	m.mu.Lock()
	m.inboundIPFn = fn
	sessions := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()

	for _, s := range sessions {
		sessSerial := s.Serial()
		if fn == nil {
			s.SetInboundIPHandler(nil)
		} else {
			s.SetInboundIPHandler(func(pkt []byte) {
				fn(sessSerial, pkt)
			})
		}
	}
}

// SetLogf registers where automatic primary switches are logged.
func (m *Manager) SetLogf(fn func(level, format string, args ...any)) {
	m.mu.Lock()
	m.logf = fn
	m.mu.Unlock()
}

// SetOnChange registers a callback invoked when sessions register, unregister, or fail over.
func (m *Manager) SetOnChange(fn func()) {
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}
