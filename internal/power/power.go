// Package power keeps the laptop awake while phones share internet through it.
//
// While at least one tether session is active the Controller holds a logind
// "sleep:idle" block inhibitor (Linux), releasing it ~2 min after the last
// session ends, or at once when the battery reaches the configured floor so the
// laptop can still sleep safely. It also reports system resume (logind
// PrepareForSleep, with a wall-vs-monotonic clock-jump fallback) so the daemon
// can reconnect Wi-Fi phones immediately, and publishes battery/inhibitor
// warnings through internal/health.
//
// Lid-close and critical-battery actions are never blocked: logind ignores
// "sleep" inhibitors for the lid by default (LidSwitchIgnoreInhibited=yes) and
// UPower's critical action passes SD_LOGIND_SKIP_INHIBITORS as root.
package power

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/health"
)

// Health ids owned by this package.
const (
	HealthOnBattery   = "power.on_battery"
	HealthLowBattery  = "power.low_battery"
	HealthAutoSuspend = "power.autosuspend"
	HealthInhibit     = "power.inhibit"
)

// FixGnomeAutoSuspend is the user-facing fix for GNOME idle suspend on battery.
const FixGnomeAutoSuspend = "gsettings set org.gnome.settings-daemon.plugins.power sleep-inactive-battery-type 'nothing'"

// Battery is one reading of the host's power state.
type Battery struct {
	Present   bool          // a system battery exists
	OnBattery bool          // running from the battery (discharging, no charger)
	Charging  bool          // battery is charging
	Percent   float64       // 0..100, or -1 when unknown
	TimeLeft  time.Duration // estimated time to empty; 0 when unknown
}

// BatterySource reads the current battery state.
type BatterySource interface {
	Read(now time.Time) (Battery, error)
}

// Inhibitor takes a sleep/idle block lock; closing the returned Closer releases it.
type Inhibitor interface {
	Inhibit(ctx context.Context, what, who, why, mode string) (io.Closer, error)
}

// SleepWatcher blocks, calling fn(true) before the system sleeps and fn(false)
// after it resumes, until ctx ends or the watch fails.
type SleepWatcher interface {
	WatchSleep(ctx context.Context, fn func(sleeping bool)) error
}

// Settings are the live [power] config values.
type Settings struct {
	KeepAwake       bool
	BatteryFloorPct int // release at or below this % while discharging; 0 disables
}

// Options configures a Controller. Nil sources fall back to platform defaults.
type Options struct {
	Settings       func() Settings
	ActiveSessions func() int
	OnResume       func()
	Logf           func(level, format string, args ...any)

	Inhibitor Inhibitor
	Battery   BatterySource
	Sleep     SleepWatcher
	Now       func() time.Time

	Hysteresis   time.Duration // hold after the last session ends (default 2m)
	PollInterval time.Duration // default 15s
}

// Status is the "power" object in /api/status.
type Status struct {
	Supported    bool       `json:"supported"` // an inhibitor backend exists on this OS
	KeepAwake    bool       `json:"keep_awake"`
	HasBattery   bool       `json:"has_battery"`
	OnBattery    bool       `json:"on_battery"`
	Charging     bool       `json:"charging"`
	BatteryPct   int        `json:"battery_pct"` // -1 unknown
	TimeLeftSec  int64      `json:"time_left_s,omitempty"`
	Inhibiting   bool       `json:"inhibiting"`
	Reason       string     `json:"reason"`
	InhibitError string     `json:"inhibit_error,omitempty"`
	Sessions     int        `json:"sessions"`
	LastSleep    *time.Time `json:"last_sleep,omitempty"`
	LastResume   *time.Time `json:"last_resume,omitempty"`
	Resumes      int        `json:"resumes"`
}

const (
	inhibitWhat = "sleep:idle"
	inhibitWho  = "TetherX"
	inhibitWhy  = "Phones are sharing internet through this laptop"
	inhibitMode = "block"

	floorRearmPct   = 5 // re-take the lock once the battery is this far above the floor
	retryMin        = 30 * time.Second
	retryMax        = 5 * time.Minute
	resumeDebounce  = 30 * time.Second
	clockJumpMargin = 20 * time.Second
	defaultLowPct   = 15
)

// Controller is the keep-awake state machine. Create with New, then Run.
type Controller struct {
	opts   Options
	notify chan struct{}
	resume chan time.Time

	mu         sync.Mutex
	lock       io.Closer
	lastActive time.Time
	floorHit   bool
	nextTry    time.Time
	backoff    time.Duration
	lastErr    error
	lastResume time.Time
	lastSleep  time.Time
	resumes    int
	st         Status
}

// New returns a Controller; platform defaults fill nil Inhibitor/Battery/Sleep.
func New(opts Options) *Controller {
	if opts.Inhibitor == nil {
		opts.Inhibitor = defaultInhibitor()
	}
	if opts.Battery == nil {
		opts.Battery = defaultBattery()
	}
	if opts.Sleep == nil {
		opts.Sleep = defaultSleepWatcher()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Hysteresis <= 0 {
		opts.Hysteresis = 2 * time.Minute
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 15 * time.Second
	}
	if opts.Settings == nil {
		opts.Settings = func() Settings { return Settings{KeepAwake: true, BatteryFloorPct: defaultLowPct} }
	}
	if opts.ActiveSessions == nil {
		opts.ActiveSessions = func() int { return 0 }
	}
	if opts.Logf == nil {
		opts.Logf = func(string, string, ...any) {}
	}
	return &Controller{
		opts:   opts,
		notify: make(chan struct{}, 1),
		resume: make(chan time.Time, 1),
		st:     Status{BatteryPct: -1},
	}
}

// Notify asks the controller to re-evaluate soon (e.g. a session opened or closed).
func (c *Controller) Notify() {
	if c == nil {
		return
	}
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

// Status returns the latest power snapshot.
func (c *Controller) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st
}

// Run evaluates on every Notify, poll tick and resume until ctx ends, then
// releases the lock and clears this package's warnings.
func (c *Controller) Run(ctx context.Context) {
	if c.opts.Sleep != nil {
		go c.watchSleep(ctx)
	}
	t := time.NewTicker(c.opts.PollInterval)
	defer t.Stop()
	prevWall, prevMono := time.Now().Round(0), time.Now()
	c.Step(ctx)
	for {
		select {
		case <-ctx.Done():
			c.shutdown()
			return
		case <-c.notify:
		case at := <-c.resume:
			c.handleResume(at)
		case <-t.C:
			// Fallback resume detection: the monotonic clock stops during suspend.
			wall, mono := time.Now().Round(0), time.Now()
			if wall.Sub(prevWall)-mono.Sub(prevMono) > clockJumpMargin {
				c.handleResume(c.opts.Now())
			}
			prevWall, prevMono = wall, mono
		}
		c.Step(ctx)
	}
}

func (c *Controller) watchSleep(ctx context.Context) {
	for ctx.Err() == nil {
		err := c.opts.Sleep.WatchSleep(ctx, func(sleeping bool) {
			now := c.opts.Now()
			if sleeping {
				c.mu.Lock()
				c.lastSleep = now
				c.mu.Unlock()
				c.opts.Logf("info", "power: system is going to sleep")
				return
			}
			select {
			case c.resume <- now:
			default:
			}
		})
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.opts.Logf("debug", "power: sleep watch: %v (retrying in 30s)", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

// handleResume records a resume and calls OnResume, at most once per resumeDebounce
// (the logind signal and the clock-jump check can both see the same resume).
func (c *Controller) handleResume(at time.Time) {
	c.mu.Lock()
	// Wall clock (Round(0) strips the monotonic reading): the monotonic clock stops
	// during suspend, so a long sleep right after a resume would look "too soon".
	if d := at.Round(0).Sub(c.lastResume.Round(0)); !c.lastResume.IsZero() && d < resumeDebounce && d > -resumeDebounce {
		c.mu.Unlock()
		return
	}
	c.lastResume = at
	c.resumes++
	c.nextTry = time.Time{} // retry the inhibitor right away
	c.mu.Unlock()
	c.opts.Logf("info", "power: system resumed; reconnecting phones now")
	if c.opts.OnResume != nil {
		c.opts.OnResume()
	}
}

func (c *Controller) shutdown() {
	c.mu.Lock()
	lock := c.lock
	c.lock = nil
	c.mu.Unlock()
	if lock != nil {
		_ = lock.Close()
	}
	for _, id := range []string{HealthOnBattery, HealthLowBattery, HealthAutoSuspend, HealthInhibit} {
		health.Clear(id)
	}
}

// Step runs one evaluation: read inputs, take or release the lock, update
// status and warnings. Exported for tests and for callers that want a sync update.
func (c *Controller) Step(ctx context.Context) {
	now := c.opts.Now()
	set := c.opts.Settings()
	sessions := c.opts.ActiveSessions()
	bat, berr := Battery{Percent: -1}, error(nil)
	if c.opts.Battery != nil {
		bat, berr = c.opts.Battery.Read(now)
		if berr != nil {
			bat = Battery{Percent: -1}
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if sessions > 0 {
		c.lastActive = now
	}
	recent := !c.lastActive.IsZero() && now.Sub(c.lastActive) < c.opts.Hysteresis

	// Battery floor with re-arm hysteresis so the lock doesn't flap around the floor.
	floor := float64(set.BatteryFloorPct)
	known := bat.Present && bat.Percent >= 0
	switch {
	case set.BatteryFloorPct <= 0 || !bat.OnBattery || !known:
		c.floorHit = false
	case bat.Percent <= floor:
		c.floorHit = true
	case bat.Percent >= floor+floorRearmPct:
		c.floorHit = false
	}

	var reason string
	want := false
	switch {
	case c.opts.Inhibitor == nil:
		reason = "not supported on this system"
	case !set.KeepAwake:
		reason = "keep_awake is off"
	case c.floorHit:
		reason = fmt.Sprintf("battery at or below %d%%: letting the laptop sleep safely", set.BatteryFloorPct)
	case sessions > 0:
		want = true
		reason = fmt.Sprintf("%d phone session(s) active", sessions)
	case recent:
		want = true
		reason = "holding briefly after the last session ended"
	default:
		reason = "no active phone sessions"
	}

	if want && c.lock == nil && !now.Before(c.nextTry) {
		// Inhibit may wait on polkit for up to 30s: don't hold c.mu (Status) meanwhile.
		c.mu.Unlock()
		lock, err := c.opts.Inhibitor.Inhibit(ctx, inhibitWhat, inhibitWho, inhibitWhy, inhibitMode)
		c.mu.Lock()
		if err == nil && c.lock != nil { // a concurrent Step already took one
			_ = lock.Close()
			lock = c.lock
		}
		if err != nil {
			c.lastErr = err
			if c.backoff == 0 {
				c.backoff = retryMin
			} else {
				c.backoff = min(c.backoff*2, retryMax)
			}
			c.nextTry = now.Add(c.backoff)
			c.opts.Logf("warn", "power: could not keep the laptop awake: %v", err)
		} else {
			c.lock, c.lastErr, c.backoff, c.nextTry = lock, nil, 0, time.Time{}
			c.opts.Logf("info", "power: keeping the laptop awake (%s)", reason)
		}
	} else if !want && c.lock != nil {
		_ = c.lock.Close()
		c.lock = nil
		c.opts.Logf("info", "power: no longer keeping the laptop awake (%s)", reason)
	}
	if !want {
		c.lastErr, c.backoff, c.nextTry = nil, 0, time.Time{}
	}

	st := Status{
		Supported:  c.opts.Inhibitor != nil,
		KeepAwake:  set.KeepAwake,
		HasBattery: bat.Present,
		OnBattery:  bat.OnBattery,
		Charging:   bat.Charging,
		BatteryPct: -1,
		Inhibiting: c.lock != nil,
		Reason:     reason,
		Sessions:   sessions,
		Resumes:    c.resumes,
	}
	if known {
		st.BatteryPct = int(bat.Percent + 0.5)
	}
	if bat.TimeLeft > 0 {
		st.TimeLeftSec = int64(bat.TimeLeft / time.Second)
	}
	if c.lastErr != nil {
		st.InhibitError = c.lastErr.Error()
	}
	if !c.lastSleep.IsZero() {
		t := c.lastSleep
		st.LastSleep = &t
	}
	if !c.lastResume.IsZero() {
		t := c.lastResume
		st.LastResume = &t
	}
	c.st = st
	c.updateHealthLocked(set, bat, sessions)
}

func (c *Controller) updateHealthLocked(set Settings, bat Battery, sessions int) {
	low := float64(set.BatteryFloorPct)
	if low <= 0 {
		low = defaultLowPct
	}
	pct := ""
	if bat.Percent >= 0 {
		pct = fmt.Sprintf("%.0f%%", bat.Percent)
		if bat.TimeLeft > 0 {
			pct += ", about " + fmtDuration(bat.TimeLeft) + " left"
		}
	}
	onBat := bat.Present && bat.OnBattery
	isLow := onBat && bat.Percent >= 0 && bat.Percent <= low

	switch {
	case isLow:
		health.Clear(HealthOnBattery)
		health.Set(HealthLowBattery, health.Crit, "Battery low ("+pct+")",
			"The laptop will sleep or shut down soon and every phone, TV and device on it loses internet. TetherX no longer keeps it awake so it can sleep safely.",
			"Plug in the laptop charger now.")
	case onBat:
		health.Clear(HealthLowBattery)
		title := "Laptop is on battery"
		if pct != "" {
			title += " (" + pct + ")"
		}
		health.Set(HealthOnBattery, health.Warn, title,
			"Phones share internet through this laptop; when the battery runs out everyone goes offline.",
			"Plug in the laptop charger.")
	default:
		health.Clear(HealthLowBattery)
		health.Clear(HealthOnBattery)
	}

	if onBat && !isLow && sessions > 0 && c.lock == nil {
		why := "keep_awake is off in TetherX settings."
		if set.KeepAwake && c.lastErr != nil {
			why = "TetherX could not take the sleep inhibitor: " + c.lastErr.Error()
		} else if set.KeepAwake {
			why = "TetherX is not holding a sleep inhibitor."
		}
		health.Set(HealthAutoSuspend, health.Warn, "Laptop may auto-suspend on battery and cut everyone's internet",
			why+" If GNOME auto-suspend on battery is on, the laptop will sleep when idle.", FixGnomeAutoSuspend)
	} else {
		health.Clear(HealthAutoSuspend)
	}

	if c.lastErr != nil {
		lvl := health.Info
		if onBat {
			lvl = health.Warn
		}
		health.Set(HealthInhibit, lvl, "Can't keep the laptop awake while phones are sharing",
			c.lastErr.Error(),
			"Install the TetherX PolicyKit rule (sudo tetherx setup-linux, or copy packaging/linux/49-tetherx.rules to /etc/polkit-1/rules.d/), or run: "+FixGnomeAutoSuspend)
	} else {
		health.Clear(HealthInhibit)
	}
}

func fmtDuration(d time.Duration) string {
	d = d.Round(time.Minute)
	h, m := int(d.Hours()), int(d.Minutes())%60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}
