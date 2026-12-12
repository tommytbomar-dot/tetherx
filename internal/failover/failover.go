// Package failover keeps the laptop online when TetherX itself cannot: after the
// gateway hold-down runs out with no phone session (app crashed, protocol
// mismatch, cable trouble...), it brings up a backup uplink — the phone's own
// native USB tethering, an uplink NetworkManager already has, or a user-named NM
// connection — verifies it with an HTTP 204 probe, and switches back (tears the
// backup down again) once a TetherX phone session has been healthy for a while.
//
// Everything that touches the system is behind small interfaces (Backend,
// Prober, ADB, Cmd, RouteSource) so the state machine is tested without exec.
package failover

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/health"
)

// State is the failover state machine's state.
type State string

const (
	StateIdle      State = "idle"      // TetherX is (or may become) the uplink; no backup up
	StateProbing   State = "probing"   // bringing a backup up and probing it
	StateActive    State = "active"    // a backup carries the laptop's traffic
	StateRestoring State = "restoring" // TetherX is healthy again; tearing the backup down
)

// HealthID is the internal/health warning id owned by this package.
const HealthID = "failover"

// DefaultProbeURL answers 204 with an empty body on a working, portal-free link.
const DefaultProbeURL = "http://connectivitycheck.gstatic.com/generate_204"

// Backend is one way to get the laptop online without TetherX.
type Backend interface {
	// Name is the config name ("usb-tether", "existing", "nm:<conn>").
	Name() string
	// Plan describes what Up/Down would do, without doing it. An error means the
	// backend cannot be used right now (no phone, no route, unsafe channel...).
	Plan(ctx context.Context) ([]string, error)
	// Up brings the backup path up and returns the interface it uses ("" = any).
	Up(ctx context.Context) (iface string, err error)
	// Down undoes Up (restores the phone's USB functions, deactivates the NM
	// connection...). It must be safe to call after a failed Up.
	Down(ctx context.Context) error
}

// USBBound is implemented by a backup whose Down re-enumerates a phone's USB
// gadget (usb-tether restoring the phone's USB mode), which drops every USB
// link to that phone, adb included, for a few seconds. If the TetherX session
// that just recovered runs over that link, undoing the backup would kill it
// and fail over again, forever. So the Manager keeps such a backup up (phone
// stays in its tether function; Android re-adds adb) while TetherX's route
// outranks it, and undoes it once that is no longer so.
type USBBound interface {
	// DownDropsUSB is that phone's serial ("" = Down leaves its USB alone).
	DownDropsUSB() string
	// Shadowed reports that TetherX's own default route outranks the backup's,
	// so leaving the backup up carries no laptop traffic.
	Shadowed() bool
}

// restoreSettle: after a restore that cut the TetherX session's USB link,
// failover waits at least this long for the session to come back.
const restoreSettle = 60 * time.Second

// Prober checks real internet reachability over iface ("" = default route).
type Prober interface {
	Probe(ctx context.Context, iface string) error
}

// Settings are read on every step so config changes apply live.
type Settings struct {
	Enabled bool
	// Grace: TetherX must have been down this long (and the gateway released)
	// before failing over. Usually the hold-down duration.
	Grace time.Duration
	// RecoverAfter: a TetherX session must be healthy this long before the backup
	// is torn down (doubled per recent flap, up to 8x).
	RecoverAfter time.Duration
	// ProbeInterval between health probes while a backup is active.
	ProbeInterval time.Duration
	// ProbeTries when bringing a backend up: up if any succeeds.
	ProbeTries int
	ProbeGap   time.Duration
	// DownAfter consecutive failed probes while active mark the backend dead.
	DownAfter int
	// Backoff after every backend failed; doubles up to MaxBackoff.
	Backoff    time.Duration
	MaxBackoff time.Duration
	// FlapWindow: restores/TetherX drops within this window count as flaps.
	FlapWindow time.Duration
}

func (s Settings) withDefaults() Settings {
	if s.RecoverAfter <= 0 {
		s.RecoverAfter = 15 * time.Second
	}
	if s.ProbeInterval <= 0 {
		s.ProbeInterval = 10 * time.Second
	}
	if s.ProbeTries <= 0 {
		s.ProbeTries = 3
	}
	if s.ProbeGap <= 0 {
		s.ProbeGap = 2 * time.Second
	}
	if s.DownAfter <= 0 {
		s.DownAfter = 3
	}
	if s.Backoff <= 0 {
		s.Backoff = 30 * time.Second
	}
	if s.MaxBackoff <= 0 {
		s.MaxBackoff = 10 * time.Minute
	}
	if s.FlapWindow <= 0 {
		s.FlapWindow = 10 * time.Minute
	}
	return s
}

// Options wires a Manager.
type Options struct {
	Settings func() Settings
	// Backends returns the configured backends in failover order.
	Backends func() []Backend
	Prober   Prober
	// TetherXUp reports whether a TetherX Forward phone session is healthy.
	TetherXUp func() bool
	// TetherXUSBSerial is the phone whose USB link (adb/AOA) carries that
	// session ("" = none, or not over USB). Nil = never over USB.
	TetherXUSBSerial func() string
	// Offline reports whether the TetherX gateway is released (hold-down expired
	// or never up), i.e. host routes are in charge. Nil = always true.
	Offline func() bool
	Logf    func(level, format string, args ...any)
	Now     func() time.Time
	Sleep   func(ctx context.Context, d time.Duration) error
}

// Status is the "failover" object of /api/status.
type Status struct {
	Enabled     bool      `json:"enabled"`
	State       State     `json:"state"`
	Backend     string    `json:"backend,omitempty"`
	Iface       string    `json:"iface,omitempty"`
	Since       time.Time `json:"since"`
	LastError   string    `json:"last_error,omitempty"`
	LastProbe   time.Time `json:"last_probe,omitempty"`
	LastProbeOK bool      `json:"last_probe_ok,omitempty"`
	NextTry     time.Time `json:"next_try,omitempty"`
	Failovers   int       `json:"failovers"`
	Flaps       int       `json:"flaps,omitempty"`
	Order       []string  `json:"order,omitempty"`
	// Kept: a backup left up after switching back because undoing it would cut
	// the TetherX session (usb-tether on the phone TetherX runs over).
	Kept string `json:"kept,omitempty"`
}

// PlanStep is one backend's dry-run plan.
type PlanStep struct {
	Backend string   `json:"backend"`
	Usable  bool     `json:"usable"`
	Steps   []string `json:"steps,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// Manager runs the failover state machine. Step is driven by Run (or tests).
type Manager struct {
	opts   Options
	wake   chan struct{}
	stepMu sync.Mutex // serializes Step

	mu         sync.Mutex
	st         Status
	active     Backend
	activeIdx  int
	kept       Backend   // see USBBound
	settleTill time.Time // no failover before this (our restore cut TetherX)
	lastUp     time.Time // last time TetherX was seen healthy (or start)
	upSince    time.Time // TetherX healthy since (while active)
	probeFails int
	backoff    time.Duration
	nextTry    time.Time
	flaps      []time.Time
}

// New returns a Manager in the idle state.
func New(opts Options) *Manager {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Sleep == nil {
		opts.Sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
	}
	if opts.Logf == nil {
		opts.Logf = func(string, string, ...any) {}
	}
	if opts.Offline == nil {
		opts.Offline = func() bool { return true }
	}
	now := opts.Now()
	return &Manager{opts: opts, wake: make(chan struct{}, 1), lastUp: now,
		st: Status{State: StateIdle, Since: now}}
}

// Notify wakes Run for an immediate step (hold-down expired, phone came back).
func (m *Manager) Notify() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Run steps once a second (and on Notify) until ctx ends, then restores any
// active backup.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			m.Shutdown(context.Background())
			return
		case <-t.C:
		case <-m.wake:
		}
		m.Step(ctx)
	}
}

// Shutdown tears down an active backup (daemon exit).
func (m *Manager) Shutdown(ctx context.Context) {
	m.stepMu.Lock()
	defer m.stepMu.Unlock()
	m.mu.Lock()
	b, kept := m.active, m.kept
	m.kept, m.st.Kept = nil, ""
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if b != nil {
		m.restore(ctx, b, "daemon stopping")
	}
	if kept != nil {
		m.opts.Logf("info", "failover: daemon stopping; undoing kept backup %s", kept.Name())
		m.downBackend(ctx, kept)
	}
}

// Status returns a snapshot.
func (m *Manager) Status() Status {
	s := m.opts.Settings()
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.st
	st.Enabled = s.Enabled
	st.Flaps = len(m.flaps)
	if m.opts.Backends != nil {
		st.Order = nil
		for _, b := range m.opts.Backends() {
			st.Order = append(st.Order, b.Name())
		}
	}
	return st
}

// Engaged reports whether a backup is up (active or being torn down). The
// gateway hold-down is skipped while engaged: the backup already carries traffic.
func (m *Manager) Engaged() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st.State == StateActive || m.st.State == StateRestoring || m.st.State == StateProbing
}

// Plan is the dry run: every configured backend's steps, in order. Nothing runs.
func (m *Manager) Plan(ctx context.Context) []PlanStep {
	var out []PlanStep
	for _, b := range m.opts.Backends() {
		steps, err := b.Plan(ctx)
		p := PlanStep{Backend: b.Name(), Usable: err == nil, Steps: steps}
		if err != nil {
			p.Error = err.Error()
		}
		out = append(out, p)
	}
	return out
}

func (m *Manager) setState(s State, now time.Time) {
	if m.st.State != s {
		m.st.State = s
		m.st.Since = now
	}
}

func (m *Manager) pruneFlaps(now time.Time, window time.Duration) {
	keep := m.flaps[:0]
	for _, t := range m.flaps {
		if now.Sub(t) < window {
			keep = append(keep, t)
		}
	}
	m.flaps = keep
}

// recoverWindow is RecoverAfter doubled per recent flap (max 8x).
func (m *Manager) recoverWindow(s Settings) time.Duration {
	n := len(m.flaps)
	if n > 3 {
		n = 3
	}
	return s.RecoverAfter << n
}

// Step advances the state machine once.
func (m *Manager) Step(ctx context.Context) {
	m.stepMu.Lock()
	defer m.stepMu.Unlock()
	s := m.opts.Settings().withDefaults()
	now := m.opts.Now()
	up := m.opts.TetherXUp()

	m.mu.Lock()
	m.pruneFlaps(now, s.FlapWindow)
	state := m.st.State
	if up {
		m.lastUp = now
	}
	switch state {
	case StateIdle:
		kept := m.kept
		if !s.Enabled || up {
			m.backoff = 0
			m.nextTry = time.Time{}
			m.st.NextTry = time.Time{}
			gone := !up && now.Sub(m.lastUp) >= s.Grace
			m.mu.Unlock()
			if up {
				health.Clear(HealthID)
				if _, keep := m.cutsTetherX(kept); kept != nil && !keep {
					m.dropKept(ctx, kept, "TetherX no longer needs the backup kept up")
				}
			} else if kept != nil && gone && m.opts.Offline() {
				// Failover is off, so nothing will reuse it.
				m.dropKept(ctx, kept, "failover is off and TetherX has no session")
			}
			return
		}
		if now.Sub(m.lastUp) < s.Grace || now.Before(m.nextTry) || now.Before(m.settleTill) {
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
		if !m.opts.Offline() {
			return
		}
		m.tryFrom(ctx, s, 0, "TetherX has had no phone session for "+s.Grace.Round(time.Second).String())
		return
	case StateActive:
		b, idx := m.active, m.activeIdx
		if !s.Enabled {
			m.mu.Unlock()
			m.restoreOrKeep(ctx, b, "failover turned off")
			return
		}
		if up {
			if m.upSince.IsZero() {
				m.upSince = now
			}
			win := m.recoverWindow(s)
			ready := now.Sub(m.upSince) >= win
			m.mu.Unlock()
			if ready {
				m.restoreOrKeep(ctx, b, fmt.Sprintf("TetherX healthy for %s", win))
			}
			return
		}
		if !m.upSince.IsZero() {
			// TetherX came back then dropped again before we trusted it: flap.
			m.upSince = time.Time{}
			m.flaps = append(m.flaps, now)
		}
		if !m.st.LastProbe.IsZero() && now.Sub(m.st.LastProbe) < s.ProbeInterval {
			m.mu.Unlock()
			return
		}
		iface := m.st.Iface
		m.mu.Unlock()
		err := m.probe(ctx, iface)
		m.mu.Lock()
		m.st.LastProbe = m.opts.Now()
		m.st.LastProbeOK = err == nil
		if err == nil {
			m.probeFails = 0
			m.mu.Unlock()
			return
		}
		m.probeFails++
		fails := m.probeFails
		m.st.LastError = fmt.Sprintf("%s probe: %v", b.Name(), err)
		m.mu.Unlock()
		if fails < s.DownAfter {
			m.opts.Logf("warn", "failover: %s health probe failed (%d/%d): %v", b.Name(), fails, s.DownAfter, err)
			return
		}
		m.opts.Logf("warn", "failover: %s lost internet (%d failed probes); trying the next backup", b.Name(), fails)
		m.downBackend(ctx, b)
		m.tryFrom(ctx, s, idx+1, b.Name()+" stopped passing traffic")
		return
	default:
		m.mu.Unlock()
	}
}

func (m *Manager) probe(ctx context.Context, iface string) error {
	if m.opts.Prober == nil {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return m.opts.Prober.Probe(pctx, iface)
}

// tryFrom brings up backends[start:] in order until one passes the probe.
func (m *Manager) tryFrom(ctx context.Context, s Settings, start int, why string) {
	backends := m.opts.Backends()
	m.mu.Lock()
	m.setState(StateProbing, m.opts.Now())
	m.active = nil
	m.st.Backend, m.st.Iface = "", ""
	kept := m.kept
	m.kept, m.st.Kept = nil, ""
	m.mu.Unlock()
	if start == 0 {
		m.opts.Logf("warn", "failover: %s; bringing up a backup uplink", why)
	}
	// A kept backup is still up and knows the phone's original USB mode: use it
	// in place of a fresh one; undo it if it is not in the order or not reached.
	keptAt, tried := -1, start-1
	if kept != nil {
		backends = slices.Clone(backends)
		for i := start; i < len(backends); i++ {
			if backends[i].Name() == kept.Name() {
				backends[i], keptAt = kept, i
				break
			}
		}
		defer func() {
			if keptAt < 0 || keptAt > tried {
				m.downBackend(ctx, kept)
			}
		}()
	}
	var errs []string
	for i := start; i < len(backends); i++ {
		tried = i
		b := backends[i]
		if ctx.Err() != nil {
			break
		}
		m.mu.Lock()
		m.st.Backend = b.Name()
		m.mu.Unlock()
		iface, err := m.bringUp(ctx, s, b)
		if err != nil {
			m.opts.Logf("warn", "failover: backup %s failed: %v", b.Name(), err)
			errs = append(errs, b.Name()+": "+err.Error())
			continue
		}
		now := m.opts.Now()
		m.mu.Lock()
		m.active, m.activeIdx = b, i
		m.st.Backend, m.st.Iface = b.Name(), iface
		m.st.LastError = ""
		m.st.LastProbe, m.st.LastProbeOK = now, true
		m.st.Failovers++
		m.st.NextTry = time.Time{}
		m.probeFails = 0
		m.upSince = time.Time{}
		m.backoff = 0
		m.setState(StateActive, now)
		m.mu.Unlock()
		via := b.Name()
		if iface != "" {
			via += " on " + iface
		}
		m.opts.Logf("warn", "failover: internet now via backup %s", via)
		health.Set(HealthID, health.Warn,
			"Backup internet in use ("+b.Name()+")",
			"TetherX has no phone session, so traffic goes through the backup uplink "+via+". It switches back by itself once TetherX is healthy again.",
			"Open the TetherX app on the phone or reconnect it; run `tetherx failover status` for details.")
		return
	}
	now := m.opts.Now()
	m.mu.Lock()
	if m.backoff == 0 {
		m.backoff = s.Backoff
	} else if m.backoff *= 2; m.backoff > s.MaxBackoff {
		m.backoff = s.MaxBackoff
	}
	m.nextTry = now.Add(m.backoff)
	m.st.NextTry = m.nextTry
	m.st.Backend, m.st.Iface = "", ""
	msg := "no backup uplink configured"
	if len(errs) > 0 {
		msg = joinErrs(errs)
	}
	m.st.LastError = msg
	m.setState(StateIdle, now)
	backoff := m.backoff
	m.mu.Unlock()
	m.opts.Logf("warn", "failover: every backup failed (%s); retrying in %s", msg, backoff)
	health.Set(HealthID, health.Crit,
		"Backup internet failed",
		"No backup uplink worked: "+msg+". Retrying in "+backoff.String()+".",
		"Reconnect a phone, or check `tetherx failover test` for what each backup needs.")
}

func joinErrs(errs []string) string {
	out := ""
	for i, e := range errs {
		if i > 0 {
			out += "; "
		}
		out += e
	}
	return out
}

func (m *Manager) bringUp(ctx context.Context, s Settings, b Backend) (string, error) {
	uctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	iface, err := b.Up(uctx)
	cancel()
	if err != nil {
		m.downBackend(ctx, b)
		return "", err
	}
	var perr error
	for try := 0; try < s.ProbeTries; try++ {
		if try > 0 {
			if err := m.opts.Sleep(ctx, s.ProbeGap); err != nil {
				perr = err
				break
			}
		}
		if perr = m.probe(ctx, iface); perr == nil {
			return iface, nil
		}
	}
	m.downBackend(ctx, b)
	return "", fmt.Errorf("up but no internet: %w", perr)
}

func (m *Manager) downBackend(ctx context.Context, b Backend) {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := b.Down(dctx); err != nil {
		m.opts.Logf("warn", "failover: undo %s: %v", b.Name(), err)
	}
}

// cutsTetherX reports whether undoing b would drop the USB link the healthy
// TetherX session runs over, and if so whether b may stay up instead (keep):
// TetherX's route outranks it, so it carries no traffic.
func (m *Manager) cutsTetherX(b Backend) (cuts, keep bool) {
	ub, ok := b.(USBBound)
	if !ok || m.opts.TetherXUSBSerial == nil {
		return false, false
	}
	if s := ub.DownDropsUSB(); s == "" || s != m.opts.TetherXUSBSerial() {
		return false, false
	}
	return true, ub.Shadowed()
}

// restoreOrKeep switches back from the active backup: tears it down, or keeps
// it up when tearing it down would kill the TetherX session (see USBBound).
func (m *Manager) restoreOrKeep(ctx context.Context, b Backend, why string) {
	if _, keep := m.cutsTetherX(b); !keep {
		m.restore(ctx, b, why)
		return
	}
	now := m.opts.Now()
	m.mu.Lock()
	m.flaps = append(m.flaps, now)
	m.kept, m.active = b, nil
	m.upSince = time.Time{}
	m.st.Backend, m.st.Iface, m.st.Kept = "", "", b.Name()
	m.setState(StateIdle, now)
	m.mu.Unlock()
	health.Clear(HealthID)
	m.opts.Logf("info", "failover: %s; switching back from backup %s but leaving it up: undoing it would re-enumerate USB on the phone TetherX runs over and drop that session (TetherX's route outranks it, so it carries no traffic)", why, b.Name())
}

// dropKept undoes a kept backup.
func (m *Manager) dropKept(ctx context.Context, b Backend, why string) {
	cuts, _ := m.cutsTetherX(b)
	m.mu.Lock()
	m.kept, m.st.Kept = nil, ""
	m.mu.Unlock()
	m.opts.Logf("info", "failover: %s; undoing kept backup %s", why, b.Name())
	m.downBackend(ctx, b)
	if cuts {
		m.settle()
	}
}

// settle: our own teardown just cut the TetherX session's USB link; give it
// time to come back before the idle grace can fail over again.
func (m *Manager) settle() {
	now := m.opts.Now()
	m.mu.Lock()
	m.lastUp = now
	m.settleTill = now.Add(restoreSettle)
	m.mu.Unlock()
}

// restore tears the active backup down and returns to idle.
func (m *Manager) restore(ctx context.Context, b Backend, why string) {
	cuts, _ := m.cutsTetherX(b)
	now := m.opts.Now()
	m.mu.Lock()
	m.setState(StateRestoring, now)
	m.mu.Unlock()
	m.opts.Logf("info", "failover: %s; switching back from backup %s", why, b.Name())
	m.downBackend(ctx, b)
	if cuts {
		m.settle()
	}
	now = m.opts.Now()
	m.mu.Lock()
	m.flaps = append(m.flaps, now) // a restore that soon re-fails counts toward damping
	m.active = nil
	m.upSince = time.Time{}
	m.st.Backend, m.st.Iface = "", ""
	m.setState(StateIdle, now)
	m.mu.Unlock()
	health.Clear(HealthID)
}
