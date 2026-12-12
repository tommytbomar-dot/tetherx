package session

import (
	"context"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/tetherx/tetherx/internal/health"
)

// BondMode selects how new outbound connections are placed across phones.
//
//   - BondOff: every connection uses the primary phone.
//   - BondAuto: primary only, until the primary is unhealthy (silent, flapping, failing
//     dials) or saturated by sustained bulk traffic; then new connections to sites not
//     already in use spill to the healthiest other phone, weighted by spare capacity.
//     Each destination site sticks to one phone for the sticky TTL so its public IP
//     stays the same. A spill that does not raise total speed (phones sharing one
//     tower) is backed off.
//   - BondSpread: every new connection is spread by speed-weighted round-robin (the
//     original bonding behavior; the public IP may change per connection).
type BondMode string

const (
	BondOff    BondMode = "off"
	BondAuto   BondMode = "auto"
	BondSpread BondMode = "spread"
)

// ParseBondMode parses "off", "auto" or "spread" (case-insensitive).
func ParseBondMode(s string) (BondMode, error) {
	switch m := BondMode(strings.ToLower(strings.TrimSpace(s))); m {
	case BondOff, BondAuto, BondSpread:
		return m, nil
	}
	return "", fmt.Errorf("invalid bonding mode %q (want auto, spread or off)", s)
}

const (
	// DefaultBondSticky is how long a destination site keeps using the same phone
	// after its last connection (mwan3's sticky timeout default is also 600 s).
	DefaultBondSticky = 10 * time.Minute
	// bondSustainTau is the time constant of a phone's sustained-rate average.
	bondSustainTau = 5 * time.Second
	// spillSatEnter / spillSatExit: the primary counts as saturated when its sustained
	// rate is at least this share of its learned peak (and stops below the exit share).
	spillSatEnter = 0.80
	spillSatExit  = 0.60
	// spillHold: saturation must last this long (bulk, long-lived traffic, not a page
	// load burst) before new connections spill; spillExitHold likewise for stopping.
	spillHold     = 5 * time.Second
	spillExitHold = 10 * time.Second
	// spillTrial: after this long spilling, check that the total speed went up.
	spillTrial = 20 * time.Second
	// spillJudgeMax: judge by then even if little traffic went to the other phones.
	spillJudgeMax = time.Minute
	// spillMinGain: a spill must raise total speed by this much, else it is backed off
	// (both phones on one tower share its capacity: spilling only adds tail latency).
	spillMinGain = 0.20
	// spillBackoff / spillBackoffMax: pause after a no-gain spill, doubling per failure.
	spillBackoff    = 5 * time.Minute
	spillBackoffMax = time.Hour
	// spillPrimaryFloor keeps the saturated primary's weight for new sites at least
	// this share of its peak, so it still takes some of them.
	spillPrimaryFloor = 0.15
	// spillMinSpare: a measured secondary needs a peak of at least this share of the
	// primary's to receive spilled connections (a much slower phone would not help).
	spillMinSpare = 0.10
	// autoHealthyMin: below this health a phone is skipped by auto (and by stickiness).
	autoHealthyMin = 0.5
	// bondStickyMax caps the number of remembered destination sites.
	bondStickyMax = 8192
)

// bondPolicy is the Manager's adaptive-bonding state (guarded by Manager.mu).
type bondPolicy struct {
	mode      BondMode // meaningful while Manager.bonding is true ("" = spread)
	stickyTTL time.Duration
	sticky    map[string]*stickyEntry
	spill     spillState
	noGainSet bool // health warning "bond.no_gain" is set
	spreadSet bool // health warning "bond.spread_ip" is set
}

type stickyEntry struct {
	serial string
	last   time.Time
}

// spillState tracks the auto policy's overflow from a saturated primary.
type spillState struct {
	primary      string    // primary the state belongs to
	satSince     time.Time // primary saturated since (zero = not)
	lowSince     time.Time // while active: below the exit share since
	active       bool
	since        time.Time
	baseline     float64 // primary sustained bytes/s when the spill began
	judged       bool
	lastGain     float64
	backoffUntil time.Time
	backoffN     int
	satRatio     float64 // primary sustained/peak at the last sample
}

type destHostKey struct{}

// WithDestHost tells DialForward the hostname being dialed (e.g. from a proxy
// request), so auto bonding keeps that site on one phone by name, not only by IP.
func WithDestHost(ctx context.Context, host string) context.Context {
	if host == "" {
		return ctx
	}
	return context.WithValue(ctx, destHostKey{}, host)
}

// bondKey returns the stickiness key for a destination: the registrable domain
// (eTLD+1) when the hostname is known, else the IPv4 /24 or IPv6 /48.
func bondKey(host string, dst netip.AddrPort) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host != "" {
		if _, err := netip.ParseAddr(host); err != nil {
			if d, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
				return "host:" + d
			}
			return "host:" + host
		}
	}
	a := dst.Addr().Unmap()
	if !a.IsValid() {
		return ""
	}
	bits := 48
	if a.Is4() {
		bits = 24
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return ""
	}
	return "net:" + p.String()
}

// SetBondMode sets how new connections are placed (see BondMode).
func (m *Manager) SetBondMode(mode BondMode) {
	m.mu.Lock()
	old := m.bondModeLocked()
	m.bonding = mode == BondAuto || mode == BondSpread
	m.bp.mode = mode
	if mode != BondAuto {
		m.bp.spill = spillState{}
	}
	m.updateBondWarningsLocked()
	onChange := m.onChange
	m.mu.Unlock()
	if old != mode && onChange != nil {
		onChange()
	}
}

// BondMode reports the current bonding mode.
func (m *Manager) BondMode() BondMode {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.bondModeLocked()
}

func (m *Manager) bondModeLocked() BondMode {
	if !m.bonding {
		return BondOff
	}
	if m.bp.mode == BondAuto {
		return BondAuto
	}
	return BondSpread
}

// SetBondSticky sets how long a destination site sticks to its phone in auto mode
// (0 or less turns stickiness off).
func (m *Manager) SetBondSticky(ttl time.Duration) {
	m.mu.Lock()
	m.bp.stickyTTL = ttl
	if ttl <= 0 {
		m.bp.sticky = nil
	}
	m.mu.Unlock()
}

// AcquireForwardTo is AcquireForward for a connection to dst, so auto bonding can
// keep each destination on one phone.
func (m *Manager) AcquireForwardTo(dst netip.AddrPort, skip ...string) (*Session, func()) {
	return m.acquireForward(bondKey("", dst), skip)
}

// acquireForward picks a phone for one new connection (key: stickiness key, may be "").
func (m *Manager) acquireForward(key string, skip []string) (*Session, func()) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var pick *Session
	switch m.bondModeLocked() {
	case BondOff:
		if sw := m.maintainPrimaryLocked(m.now()); sw != nil {
			go announceSwitch(sw, m.onChange, m.logf) // off the dial path
		}
		if m.primary != "" && !slices.Contains(skip, m.primary) {
			pick = m.sessions[m.primary]
		}
	case BondSpread:
		pick = m.pickWeightedLocked(m.forwardCandsLocked(skip))
	case BondAuto:
		if sw := m.maintainPrimaryLocked(m.now()); sw != nil {
			go announceSwitch(sw, m.onChange, m.logf)
		}
		pick = m.pickAutoLocked(m.forwardCandsLocked(skip), key)
	}
	if pick == nil {
		return nil, func() {}
	}
	m.load[pick]++
	var once sync.Once
	return pick, func() {
		once.Do(func() {
			m.mu.Lock()
			if m.load[pick] <= 1 {
				delete(m.load, pick)
			} else {
				m.load[pick]--
			}
			// The site stays on this phone for the sticky TTL after its last connection.
			if e := m.bp.sticky[key]; key != "" && e != nil && e.serial == pick.Serial() {
				e.last = m.now()
			}
			m.mu.Unlock()
		})
	}
}

func (m *Manager) forwardCandsLocked(skip []string) []*Session {
	var cands []*Session
	for _, serial := range m.order {
		if !slices.Contains(skip, serial) && m.isForwardReadyLocked(serial) {
			cands = append(cands, m.sessions[serial])
		}
	}
	return cands
}

// pickAutoLocked is the auto policy: sticky site, else the primary unless it is
// unhealthy (failover) or saturated (spill by spare capacity).
func (m *Manager) pickAutoLocked(cands []*Session, key string) *Session {
	if len(cands) == 0 {
		return nil
	}
	now := m.now()
	healthy := func(s *Session) bool { return m.healthFactorLocked(s, now) >= autoHealthyMin }
	var prim *Session
	for _, c := range cands {
		if c.Serial() == m.primary {
			prim = c
		}
	}
	var pick *Session
	if e := m.stickyLocked(key, now); e != nil {
		for _, c := range cands {
			if c.Serial() == e.serial && healthy(c) {
				pick = c
			}
		}
	}
	if pick == nil {
		switch {
		case prim == nil || !healthy(prim):
			pick = m.pickWeightedLocked(m.failoverCandsLocked(cands, prim, now))
		case m.bp.spill.active && m.bp.spill.primary == prim.Serial():
			elig, w := m.spillWeightsLocked(cands, prim, now)
			pick = m.pickByWeightsLocked(elig, w)
		default:
			pick = prim
		}
	}
	if pick != nil {
		m.stickLocked(key, pick.Serial(), now)
	}
	return pick
}

// failoverCandsLocked: healthy phones other than the (unhealthy or skipped) primary;
// all candidates when none is healthy (pickWeighted then still prefers the best).
func (m *Manager) failoverCandsLocked(cands []*Session, prim *Session, now time.Time) []*Session {
	var out []*Session
	for _, c := range cands {
		if c != prim && m.healthFactorLocked(c, now) >= autoHealthyMin {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return cands
	}
	return out
}

// spillWeightsLocked returns the phones that take new sites while the primary is
// saturated (the primary plus healthy secondaries with real spare capacity) and their
// weights: spare speed x health. An unmeasured secondary gets the primary's weight
// (a probe), so it gets measured; the gain check backs off if it does not help.
func (m *Manager) spillWeightsLocked(cands []*Session, prim *Session, now time.Time) ([]*Session, []float64) {
	pls := m.speed[prim]
	pPeak := 0.0
	if pls != nil {
		pPeak = pls.peak
	}
	pW := pPeak * spillPrimaryFloor
	if pls != nil {
		pW = max(pls.peak-pls.avg, pW)
	}
	elig := []*Session{prim}
	w := []float64{pW * m.healthFactorLocked(prim, now)}
	for _, c := range cands {
		if c == prim {
			continue
		}
		h := m.healthFactorLocked(c, now)
		if h < autoHealthyMin {
			continue
		}
		ls := m.speed[c]
		var cw float64
		if ls == nil || ls.peak < bondMinMeasured {
			cw = pW
		} else {
			if ls.peak < spillMinSpare*pPeak {
				continue // far too slow to help
			}
			cw = max(ls.peak-ls.avg, spillPrimaryFloor*ls.peak)
		}
		elig = append(elig, c)
		w = append(w, cw*h)
	}
	return elig, w
}

// pickByWeightsLocked runs one step of smooth weighted round-robin (as in nginx).
func (m *Manager) pickByWeightsLocked(cands []*Session, weights []float64) *Session {
	if len(cands) == 0 {
		return nil
	}
	total := 0.0
	var best *linkSpeed
	var pick *Session
	for i, c := range cands {
		ls := m.speed[c]
		if ls == nil {
			ls = &linkSpeed{}
			m.speed[c] = ls
		}
		if weights[i] <= 0 {
			ls.credit = 0 // sidelined (unhealthy): no picks, no saved-up credit
			continue
		}
		ls.credit += weights[i]
		total += weights[i]
		if best == nil || ls.credit > best.credit {
			best, pick = ls, c
		}
	}
	if best == nil {
		return cands[0]
	}
	best.credit -= total
	return pick
}

func (m *Manager) stickyLocked(key string, now time.Time) *stickyEntry {
	if key == "" || m.bp.stickyTTL <= 0 {
		return nil
	}
	e := m.bp.sticky[key]
	if e == nil || now.Sub(e.last) > m.bp.stickyTTL {
		return nil
	}
	return e
}

func (m *Manager) stickLocked(key, serial string, now time.Time) {
	if key == "" || m.bp.stickyTTL <= 0 {
		return
	}
	if m.bp.sticky == nil {
		m.bp.sticky = make(map[string]*stickyEntry)
	}
	if e := m.bp.sticky[key]; e != nil {
		e.serial, e.last = serial, now
		return
	}
	if len(m.bp.sticky) >= bondStickyMax {
		m.pruneStickyLocked(now)
		for k := range m.bp.sticky { // still full: drop an arbitrary entry
			if len(m.bp.sticky) < bondStickyMax {
				break
			}
			delete(m.bp.sticky, k)
		}
	}
	m.bp.sticky[key] = &stickyEntry{serial: serial, last: now}
}

func (m *Manager) pruneStickyLocked(now time.Time) {
	for k, e := range m.bp.sticky {
		if now.Sub(e.last) > m.bp.stickyTTL {
			delete(m.bp.sticky, k)
		}
	}
}

// updateBondPolicyLocked runs once per SampleRates: it detects primary saturation
// and drives the spill state (hold, trial, gain check, backoff). Returns log lines.
func (m *Manager) updateBondPolicyLocked(now time.Time) []string {
	m.pruneStickyLocked(m.now())
	m.updateBondWarningsLocked()
	sp := &m.bp.spill
	if m.bondModeLocked() != BondAuto || m.primary == "" {
		*sp = spillState{backoffUntil: sp.backoffUntil, backoffN: sp.backoffN}
		return nil
	}
	prim := m.sessions[m.primary]
	if sp.primary != m.primary {
		*sp = spillState{primary: m.primary, backoffUntil: sp.backoffUntil, backoffN: sp.backoffN}
	}
	ls := m.speed[prim]
	ratio := 0.0
	if ls != nil && ls.peak >= bondMinMeasured {
		ratio = ls.avg / ls.peak
	}
	sp.satRatio = ratio
	busy := m.load[prim] > 0 // carrying connections (bulk flows), not just a burst

	if !sp.active {
		if ratio < spillSatEnter || !busy {
			sp.satSince = time.Time{}
			return nil
		}
		if sp.satSince.IsZero() {
			sp.satSince = now
		}
		if now.Sub(sp.satSince) < spillHold || now.Before(sp.backoffUntil) {
			return nil
		}
		elig, _ := m.spillWeightsLocked(m.forwardCandsLocked(nil), prim, m.now())
		if len(elig) < 2 {
			return nil
		}
		sp.active, sp.since, sp.baseline, sp.judged, sp.lowSince = true, now, ls.avg, false, time.Time{}
		return []string{fmt.Sprintf("bonding auto: primary %s saturated (%.0f%% of %.1f Mbit/s peak), spilling new sites to other phones",
			prim.Serial(), ratio*100, ls.peak*8/1e6)}
	}

	if ratio < spillSatExit {
		if sp.lowSince.IsZero() {
			sp.lowSince = now
		}
		if now.Sub(sp.lowSince) >= spillExitHold {
			sp.active, sp.satSince = false, time.Time{}
			return []string{fmt.Sprintf("bonding auto: primary %s no longer saturated, new sites use it again", prim.Serial())}
		}
	} else {
		sp.lowSince = time.Time{}
	}
	if sp.judged || now.Sub(sp.since) < spillTrial {
		return nil
	}
	total, others := 0.0, 0.0
	for _, c := range m.forwardCandsLocked(nil) {
		if cl := m.speed[c]; cl != nil {
			total += cl.avg
			if c != prim {
				others += cl.avg
			}
		}
	}
	if others < spillMinGain*sp.baseline && now.Sub(sp.since) < spillJudgeMax {
		return nil // little has moved to the other phones yet: wait for real traffic
	}
	sp.lastGain = 0
	if sp.baseline > 0 {
		sp.lastGain = total/sp.baseline - 1
	}
	if sp.lastGain >= spillMinGain {
		sp.judged, sp.backoffN = true, 0
		if m.bp.noGainSet {
			health.Clear("bond.no_gain")
			m.bp.noGainSet = false
		}
		return []string{fmt.Sprintf("bonding auto: spilling raised total speed by %.0f%%", sp.lastGain*100)}
	}
	sp.backoffN++
	pause := min(spillBackoff<<(sp.backoffN-1), spillBackoffMax)
	sp.active, sp.satSince, sp.backoffUntil = false, time.Time{}, now.Add(pause)
	health.Set("bond.no_gain", health.Info, "Phone bonding found no speed gain",
		fmt.Sprintf("Spilling to another phone changed total speed by %+.0f%%; the phones likely share one cell tower. Using the primary only for %s.", sp.lastGain*100, pause),
		"Normal with phones on the same carrier and tower; bonding helps with different carriers or towers.")
	m.bp.noGainSet = true
	return []string{fmt.Sprintf("bonding auto: spilling gave %+.0f%% total speed (phones likely share a tower), primary only for %s", sp.lastGain*100, pause)}
}

func (m *Manager) updateBondWarningsLocked() {
	mode := m.bondModeLocked()
	if mode != BondAuto && m.bp.noGainSet {
		health.Clear("bond.no_gain")
		m.bp.noGainSet = false
	}
	spread := mode == BondSpread && len(m.forwardCandsLocked(nil)) > 1
	if spread != m.bp.spreadSet {
		if spread {
			health.Set("bond.spread_ip", health.Info, "Spread bonding changes your public IP per connection",
				"Each new connection may leave through a different phone, so sites see several IPs; banks, streaming and captchas may log you out.",
				"tetherx bond auto")
		} else {
			health.Clear("bond.spread_ip")
		}
		m.bp.spreadSet = spread
	}
}

// ewmaRate folds a new rate sample into avg with time constant bondSustainTau.
func ewmaRate(avg, rate float64, dt time.Duration) float64 {
	a := 1 - math.Exp(-dt.Seconds()/bondSustainTau.Seconds())
	return avg + a*(rate-avg)
}

// BondStatus explains the bonding policy: mode, whether the primary is spilling,
// and why each Forward-ready phone does or does not get new connections (by serial).
type BondStatus struct {
	Mode     BondMode          `json:"mode"`
	Spilling bool              `json:"spilling"`
	Why      map[string]string `json:"why,omitempty"`
	Sticky   map[string]int    `json:"sticky_sites,omitempty"`
}

// BondStatus returns the current policy state for status/telemetry.
func (m *Manager) BondStatus() BondStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := m.now()
	mode := m.bondModeLocked()
	st := BondStatus{Mode: mode, Why: map[string]string{}, Sticky: map[string]int{}}
	for _, e := range m.bp.sticky {
		if now.Sub(e.last) <= m.bp.stickyTTL {
			st.Sticky[e.serial]++
		}
	}
	cands := m.forwardCandsLocked(nil)
	shares := m.bondSharesLocked(cands)
	sp := m.bp.spill
	prim := m.sessions[m.primary]
	primHealthy := prim != nil && m.healthFactorLocked(prim, now) >= autoHealthyMin
	st.Spilling = mode == BondAuto && primHealthy && sp.active
	for _, c := range cands {
		serial, h := c.Serial(), m.healthFactorLocked(c, now)
		isPrim := c == prim
		var why string
		switch {
		case mode == BondOff && isPrim:
			why = "primary: bonding off, carries every connection"
		case mode == BondOff:
			why = "idle: bonding off"
		case h == 0:
			why = "sidelined: silent or failing, no new connections"
		case mode == BondSpread:
			why = fmt.Sprintf("spread: %.0f%% of new connections", shares[serial]*100)
		case !primHealthy && isPrim:
			why = fmt.Sprintf("failover: primary unhealthy (health %.0f%%), new sites go to other phones", h*100)
		case !primHealthy:
			why = fmt.Sprintf("failover: %.0f%% of new sites while the primary is unhealthy", shares[serial]*100)
		case st.Spilling && isPrim:
			why = fmt.Sprintf("primary: saturated %.0f%%, keeps its sites, %.0f%% of new sites", sp.satRatio*100, shares[serial]*100)
		case st.Spilling && shares[serial] > 0:
			why = fmt.Sprintf("spill: primary saturated %.0f%%, %.0f%% of new sites", sp.satRatio*100, shares[serial]*100)
		case st.Spilling:
			why = "standby: too slow to help the saturated primary"
		case isPrim:
			why = fmt.Sprintf("primary: all new sites (load %.0f%% of peak)", sp.satRatio*100)
		case h < autoHealthyMin:
			why = fmt.Sprintf("standby: unhealthy (health %.0f%%)", h*100)
		case now.Before(sp.backoffUntil):
			why = fmt.Sprintf("standby: spilling paused %s, last spill gave %+.0f%% (phones likely share a tower)",
				sp.backoffUntil.Sub(now).Round(time.Second), sp.lastGain*100)
		case !sp.satSince.IsZero():
			why = fmt.Sprintf("standby: primary at %.0f%% for %s (spills after %s)", sp.satRatio*100, now.Sub(sp.satSince).Round(time.Second), spillHold)
		default:
			why = fmt.Sprintf("standby: primary not saturated (%.0f%%)", sp.satRatio*100)
		}
		if n := st.Sticky[serial]; n > 0 && mode == BondAuto {
			why += fmt.Sprintf("; %d sticky sites", n)
		}
		st.Why[serial] = why
	}
	return st
}

// bondSharesLocked returns each candidate's share of new (non-sticky) connections
// under the current mode, by serial; nil with bonding off.
func (m *Manager) bondSharesLocked(cands []*Session) map[string]float64 {
	now := m.now()
	var set []*Session
	var w []float64
	switch m.bondModeLocked() {
	case BondOff:
		return nil
	case BondSpread:
		set, w = cands, m.bondWeightsLocked(cands)
	case BondAuto:
		var prim *Session
		for _, c := range cands {
			if c.Serial() == m.primary {
				prim = c
			}
		}
		switch {
		case prim == nil || m.healthFactorLocked(prim, now) < autoHealthyMin:
			set = m.failoverCandsLocked(cands, prim, now)
			w = m.bondWeightsLocked(set)
		case m.bp.spill.active:
			set, w = m.spillWeightsLocked(cands, prim, now)
		default:
			set, w = []*Session{prim}, []float64{1}
		}
	}
	total := 0.0
	for _, x := range w {
		total += x
	}
	out := make(map[string]float64, len(cands))
	for _, c := range cands {
		out[c.Serial()] = 0
	}
	for i, c := range set {
		if total > 0 {
			out[c.Serial()] = w[i] / total
		}
	}
	return out
}
