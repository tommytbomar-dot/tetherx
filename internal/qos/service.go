package qos

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/health"
)

// Modes accepted by SetMode and [qos] mode.
const (
	ModeOff  = "off"
	ModeAuto = "auto"
)

// WarningID is the health warning raised when shaping failed and was removed.
const WarningID = "qos.smooth"

// StateOff, StateError and StateUnavailable complete the controller states.
const (
	StateOff         = "off"
	StateError       = "error"       // tc failed: shaping removed (fail-open), retried later
	StateUnavailable = "unavailable" // no TUN (proxy-only mode): nothing to shape
)

// retryAfter is how long a failed setup waits before it is tried again.
const retryAfter = 5 * time.Minute

// ParseMode normalizes a mode; "on"/"smooth" mean auto.
func ParseMode(m string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case "", "off", "false", "0":
		return ModeOff, nil
	case "auto", "on", "true", "1", "smooth":
		return ModeAuto, nil
	}
	return "", fmt.Errorf("invalid qos mode %q (want off or auto)", m)
}

// Status is the "qos" object in /api/status and GET /api/qos.
type Status struct {
	Mode          string  `json:"mode"`
	State         string  `json:"state"`
	DownKbit      int     `json:"down_kbit"`
	UpKbit        int     `json:"up_kbit"`
	RTTBaselineMs float64 `json:"rtt_baseline_ms"`
	RTTNowMs      float64 `json:"rtt_now_ms"`
	LoadDownKbit  int     `json:"load_down_kbit"`
	LoadUpKbit    int     `json:"load_up_kbit"`
	Device        string  `json:"device,omitempty"`
	Error         string  `json:"error,omitempty"`
}

// Options configures a Service.
type Options struct {
	Params Params
	Runner Runner // nil = ExecRunner
	Logf   func(level, format string, args ...any)
}

// Service runs Smooth mode: it owns the Shaper and Controller, turns byte counters
// into rates and fails open (removes shaping, raises a warning) on any tc error.
type Service struct {
	mu     sync.Mutex
	opts   Options
	mode   string
	dev    string
	shaper *Shaper
	ctrl   *Controller

	lastAt         time.Time
	lastRx, lastTx uint64
	loadD, loadU   float64
	reflector      string
	errMsg         string
	failedAt       time.Time
	state          string
}

// NewService returns a Service in mode off.
func NewService(opts Options) *Service {
	if opts.Runner == nil {
		opts.Runner = ExecRunner{}
	}
	return &Service{opts: opts, mode: ModeOff, state: StateOff}
}

func (s *Service) logf(level, format string, args ...any) {
	if s.opts.Logf != nil {
		s.opts.Logf(level, format, args...)
	}
}

// SetParams replaces the controller tuning. A change takes effect at once: the
// controller is rebuilt with its rates clamped into the new limits, and running
// shaping is moved to those rates (fail-open on a tc error).
func (s *Service) SetParams(p Params) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p == s.opts.Params {
		return
	}
	s.opts.Params = p
	if s.ctrl == nil {
		return // built from opts.Params at the next start
	}
	s.ctrl = s.ctrl.Retune(p)
	if s.mode != ModeAuto || s.shaper == nil || !s.shaper.Installed() {
		return
	}
	d, u := s.ctrl.Rates()
	if err := s.shaper.SetRates(context.Background(), d, u); err != nil {
		s.failLocked(err)
		return
	}
	s.state = s.ctrl.State()
	s.logf("info", "smooth mode: new limits applied (down %d kbit/s, up %d kbit/s)", d, u)
}

// SetDevice sets the TUN to shape ("" = none). A change re-installs shaping.
func (s *Service) SetDevice(ctx context.Context, dev string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if dev == s.dev {
		return
	}
	s.stopLocked(ctx)
	s.dev = dev
	s.failedAt = time.Time{}
	if s.mode == ModeAuto {
		s.startLocked(ctx)
	}
}

// SetMode switches Smooth mode on ("auto") or off.
func (s *Service) SetMode(ctx context.Context, mode string) error {
	m, err := ParseMode(mode)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m == s.mode && (m == ModeOff || s.shaper != nil && s.shaper.Installed()) {
		return nil
	}
	s.mode = m
	s.failedAt = time.Time{}
	if m == ModeOff {
		s.stopLocked(ctx)
		s.state = StateOff
		s.errMsg = ""
		health.Clear(WarningID)
		s.logf("info", "smooth mode OFF: shaping removed")
		return nil
	}
	s.startLocked(ctx)
	return nil
}

// startLocked installs shaping at the controller's current (initially ceiling) rates.
func (s *Service) startLocked(ctx context.Context) {
	if s.dev == "" {
		s.state = StateUnavailable
		return
	}
	if s.ctrl == nil {
		s.ctrl = NewController(s.opts.Params)
	}
	s.shaper = &Shaper{R: s.opts.Runner, Dev: s.dev, UploadOnly: s.opts.Params.UploadOnly}
	d, u := s.ctrl.Rates()
	if err := s.shaper.Setup(ctx, d, u); err != nil {
		s.failLocked(err)
		return
	}
	s.state = s.ctrl.State()
	s.errMsg = ""
	health.Clear(WarningID)
	s.logf("info", "smooth mode ON: CAKE on %s (up %d kbit/s) and %s (down %d kbit/s)", s.dev, u, IFBName, d)
}

func (s *Service) stopLocked(ctx context.Context) {
	if s.shaper == nil {
		return
	}
	if err := s.shaper.Teardown(ctx); err != nil {
		s.logf("warn", "smooth mode teardown: %v", err)
	}
	s.shaper = nil
}

// failLocked removes shaping (fail-open) and raises a health warning.
func (s *Service) failLocked(err error) {
	if s.shaper != nil {
		_ = s.shaper.Teardown(context.Background())
		s.shaper = nil
	}
	s.state = StateError
	s.errMsg = err.Error()
	s.failedAt = time.Now()
	s.logf("warn", "smooth mode disabled itself (traffic unshaped): %v", err)
	health.Set(WarningID, health.Warn, "Smooth mode is not shaping",
		"Smooth mode could not set up traffic shaping, so it removed it; traffic flows normally. Error: "+err.Error(),
		"Check that tc (iproute2) is installed, the daemon has CAP_NET_ADMIN and the sch_cake/ifb kernel modules exist, or run: tetherx smooth off")
}

// Tick feeds one measurement. rxBytes/txBytes are cumulative phone-link counters
// (rx = download); rtt is one probe result (0 = none). Called about once a second.
func (s *Service) Tick(ctx context.Context, now time.Time, rxBytes, txBytes uint64, rtt time.Duration, reflector string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.lastAt.IsZero() && now.After(s.lastAt) && rxBytes >= s.lastRx && txBytes >= s.lastTx {
		dt := now.Sub(s.lastAt).Seconds()
		// Smooth the 1 s rates (EWMA): a single burst into the daemon's buffers is
		// not the link's capacity and must not drive peaks, floors or cuts.
		instD := float64(rxBytes-s.lastRx) * 8 / 1000 / dt
		instU := float64(txBytes-s.lastTx) * 8 / 1000 / dt
		s.loadD = 0.5*s.loadD + 0.5*instD
		s.loadU = 0.5*s.loadU + 0.5*instU
	}
	s.lastAt, s.lastRx, s.lastTx = now, rxBytes, txBytes
	if s.mode != ModeAuto {
		return
	}
	if s.shaper == nil || !s.shaper.Installed() {
		if s.state == StateError && now.Sub(s.failedAt) >= retryAfter {
			s.startLocked(ctx)
		}
		return
	}
	if reflector != "" {
		s.reflector = reflector
	}
	d, u := s.ctrl.Step(Sample{At: now, DownKbit: s.loadD, UpKbit: s.loadU, RTT: rtt, Reflector: reflector})
	s.state = s.ctrl.State()
	if err := s.shaper.SetRates(ctx, d, u); err != nil {
		s.failLocked(err)
	}
}

// Busy reports whether the link carried real traffic in the last tick, so the
// caller can probe RTT every tick under load and rarely when idle.
func (s *Service) Busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadD >= 1000 || s.loadU >= 500
}

// Mode returns the current mode.
func (s *Service) Mode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}

// Status returns a snapshot for the API.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{Mode: s.mode, State: s.state, Device: s.dev, Error: s.errMsg,
		LoadDownKbit: int(s.loadD), LoadUpKbit: int(s.loadU)}
	if s.mode == ModeAuto && s.ctrl != nil && s.shaper != nil && s.shaper.Installed() {
		st.DownKbit, st.UpKbit = s.ctrl.Rates()
		st.RTTBaselineMs, st.RTTNowMs = s.ctrl.RTT(s.reflector)
	}
	return st
}

// Close removes shaping (daemon exit). Mode is kept for the next start.
func (s *Service) Close(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked(ctx)
	health.Clear(WarningID)
}
