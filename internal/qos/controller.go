// Package qos implements "Smooth mode": adaptive anti-bufferbloat shaping of the
// phone uplink so calls, games and browsing stay snappy while a stream or a big
// download runs.
//
// Design (after lynxthecat/cake-autorate and sqm-autorate): CAKE shapes traffic a
// little below what the cellular link can carry, so the queue builds in CAKE (which
// keeps flows and hosts apart) instead of in the carrier's or phone's buffers. A
// controller moves the shaper rate once per tick:
//
//   - RTT (probe through the primary phone) is compared with a slowly tracked
//     baseline; when at least WindowHits of the last Window samples exceed the
//     baseline by DelayThreshold, the loaded direction(s) are cut, to at most 90%
//     of the rate and to 90% of what the link actually delivered;
//   - when a direction runs at >= HighLoad of its shaper rate without bloat, its
//     rate grows by StepUp per tick up to the ceiling;
//   - otherwise (idle, light load) the rate is held.
//
// Rates never go below max(MinKbit, FloorPeakFrac x learned peak of that direction),
// so Smooth mode can make things a bit slower but never starve the link. MinKbit
// defaults low (0.5 Mbit/s) so slow uplinks can still be shaped below capacity.
package qos

import (
	"math"
	"time"
)

// Params tunes the controller. Zero fields take the defaults (see withDefaults).
type Params struct {
	MinKbit        int           // absolute floor for both directions (default 500)
	MaxDownKbit    int           // download ceiling (default 300000)
	MaxUpKbit      int           // upload ceiling (default 60000)
	FloorPeakFrac  float64       // floor = this x learned peak achieved rate (default 0.25)
	DelayThreshold time.Duration // RTT above baseline that counts as bloat (default 30ms)
	Window         int           // detection window, samples (default 4)
	WindowHits     int           // bloated samples in window to act (default 2)
	HighLoad       float64       // achieved/rate at which a direction may grow (default 0.75)
	StepUp         float64       // growth factor per tick under high load (default 1.05)
	CutMin         float64       // mildest cut factor (default 0.90)
	CutDeep        float64       // deepest single cut factor (default 0.70)
	PeakHalfLife   time.Duration // learned peak decay (default 30 min)
	UploadOnly     bool          // never cut the download rate (download is not shaped)
}

func (p Params) withDefaults() Params {
	if p.MinKbit <= 0 {
		p.MinKbit = 500
	}
	if p.MaxDownKbit <= 0 {
		p.MaxDownKbit = 300000
	}
	if p.MaxUpKbit <= 0 {
		p.MaxUpKbit = 60000
	}
	if p.MaxDownKbit < p.MinKbit {
		p.MaxDownKbit = p.MinKbit
	}
	if p.MaxUpKbit < p.MinKbit {
		p.MaxUpKbit = p.MinKbit
	}
	if p.FloorPeakFrac <= 0 {
		p.FloorPeakFrac = 0.25
	}
	if p.DelayThreshold <= 0 {
		p.DelayThreshold = 30 * time.Millisecond
	}
	if p.Window <= 0 {
		p.Window = 4
	}
	if p.WindowHits <= 0 || p.WindowHits > p.Window {
		p.WindowHits = min(2, p.Window)
	}
	if p.HighLoad <= 0 {
		p.HighLoad = 0.75
	}
	if p.StepUp <= 1 {
		p.StepUp = 1.05
	}
	if p.CutMin <= 0 || p.CutMin >= 1 {
		p.CutMin = 0.90
	}
	if p.CutDeep <= 0 || p.CutDeep > p.CutMin {
		p.CutDeep = min(0.70, p.CutMin)
	}
	if p.PeakHalfLife <= 0 {
		p.PeakHalfLife = 30 * time.Minute
	}
	return p
}

// Sample is one controller input: what the link carried since the last sample and
// one RTT measurement (0 = none this tick).
type Sample struct {
	At        time.Time
	DownKbit  float64 // achieved download rate
	UpKbit    float64 // achieved upload rate
	RTT       time.Duration
	Reflector string // baselines are kept per reflector
}

// Controller states.
const (
	StateLearning = "learning" // no RTT baseline yet
	StateIdle     = "idle"     // little traffic; rates held
	StateSteady   = "steady"   // load without bloat, rates at ceiling or held
	StateRamp     = "ramp"     // load without bloat, rate growing
	StateBloat    = "bloat"    // bufferbloat seen, rate cut this tick
	StateSettling = "settling" // just cut; waiting for queues to drain
	StateHold     = "hold"     // RTT high but not caused by our load (radio/carrier)
)

// Controller is the pure rate controller. It is not safe for concurrent use.
type Controller struct {
	p Params

	down, up         float64 // shaper rates, kbit/s
	peakDown, peakUp float64 // learned peak achieved rates
	baseline         map[string]float64
	rttNow           float64 // ms
	window           []bool
	refractory       int
	lastAt           time.Time
	state            string
}

// NewController starts at the ceilings (shaping that does nothing until bloat is seen).
func NewController(p Params) *Controller {
	p = p.withDefaults()
	return &Controller{
		p:        p,
		down:     float64(p.MaxDownKbit),
		up:       float64(p.MaxUpKbit),
		baseline: map[string]float64{},
		state:    StateLearning,
	}
}

// Params returns the effective (defaulted) parameters.
func (c *Controller) Params() Params { return c.p }

// Retune returns a controller rebuilt for new parameters. It keeps what was measured
// (RTT baselines, learned peaks) and the current rates clamped into the new
// [floor, ceiling]; the bloat window, taken with the old threshold, starts over.
func (c *Controller) Retune(p Params) *Controller {
	n := NewController(p)
	for r, b := range c.baseline {
		n.baseline[r] = b
	}
	n.rttNow, n.peakDown, n.peakUp, n.lastAt, n.state = c.rttNow, c.peakDown, c.peakUp, c.lastAt, c.state
	floorD, floorU := n.Floors()
	n.down = min(max(c.down, floorD), float64(n.p.MaxDownKbit))
	n.up = min(max(c.up, floorU), float64(n.p.MaxUpKbit))
	return n
}

// Rates returns the current shaper rates in kbit/s.
func (c *Controller) Rates() (downKbit, upKbit int) {
	return int(math.Round(c.down)), int(math.Round(c.up))
}

// State returns the last controller state.
func (c *Controller) State() string { return c.state }

// RTT returns the baseline of the last reflector seen and the last RTT, in ms.
func (c *Controller) RTT(reflector string) (baselineMs, nowMs float64) {
	return c.baseline[reflector], c.rttNow
}

// Floors returns the current rate floors in kbit/s.
func (c *Controller) Floors() (downKbit, upKbit float64) {
	return c.floor(c.peakDown, c.p.MaxDownKbit), c.floor(c.peakUp, c.p.MaxUpKbit)
}

func (c *Controller) floor(peak float64, maxKbit int) float64 {
	// The peak-based part of the floor never exceeds half the ceiling: a burst into
	// the daemon's buffers can read as hundreds of Mbit/s, and a floor at or above
	// the ceiling would pin the shaper there so it could never cut (seen live: a
	// 10 Mbit/s uplink stayed shaped at 60 Mbit/s while pings hit 2 s).
	pf := min(c.p.FloorPeakFrac*peak, 0.5*float64(maxKbit))
	return min(max(float64(c.p.MinKbit), pf), float64(maxKbit))
}

// Step feeds one sample and returns the new rates (kbit/s).
func (c *Controller) Step(s Sample) (downKbit, upKbit int) {
	// Learned peaks decay slowly so the floor follows a link that got worse.
	if !c.lastAt.IsZero() && s.At.After(c.lastAt) {
		decay := math.Pow(0.5, s.At.Sub(c.lastAt).Seconds()/c.p.PeakHalfLife.Seconds())
		c.peakDown *= decay
		c.peakUp *= decay
	}
	c.lastAt = s.At
	c.peakDown = max(c.peakDown, min(s.DownKbit, float64(c.p.MaxDownKbit)))
	c.peakUp = max(c.peakUp, min(s.UpKbit, float64(c.p.MaxUpKbit)))

	bloat, haveRTT, deltaMs := false, false, 0.0
	if s.RTT > 0 {
		haveRTT = true
		ms := float64(s.RTT) / float64(time.Millisecond)
		c.rttNow = ms
		base, ok := c.baseline[s.Reflector]
		if !ok {
			c.baseline[s.Reflector] = ms
			base = ms
		}
		deltaMs = ms - base
		// cake-autorate: baseline follows drops fast and rises slowly, so bloat does
		// not leak into it but a real path change is absorbed within a minute or two.
		if ms < base {
			c.baseline[s.Reflector] = 0.9*ms + 0.1*base
		} else {
			c.baseline[s.Reflector] = base + 0.02*(ms-base)
		}
		c.window = append(c.window, deltaMs > float64(c.p.DelayThreshold)/float64(time.Millisecond))
		if len(c.window) > c.p.Window {
			c.window = c.window[len(c.window)-c.p.Window:]
		}
		hits := 0
		for _, b := range c.window {
			if b {
				hits++
			}
		}
		bloat = hits >= c.p.WindowHits
	}

	floorD, floorU := c.Floors()
	loadD, loadU := s.DownKbit/max(c.down, 1), s.UpKbit/max(c.up, 1)
	utilD, utilU := s.DownKbit/max(c.peakDown, 1), s.UpKbit/max(c.peakUp, 1)
	busy := s.DownKbit >= 1000 || s.UpKbit >= 500

	switch {
	case bloat && c.refractory == 0:
		cutD := loadD >= c.p.HighLoad || utilD >= 0.5
		cutU := loadU >= c.p.HighLoad || utilU >= 0.5
		if !cutD && !cutU {
			// Pick the busier direction relative to what it has done before.
			switch {
			case utilD >= utilU && utilD >= 0.2:
				cutD = true
			case utilU > utilD && utilU >= 0.2:
				cutU = true
			}
		}
		if !cutD && !cutU {
			// Peaks can be inflated by bursts into the daemon's buffers, so also
			// treat any direction carrying real traffic during bloat as the cause:
			// on a phone uplink, delay that rises while we push data is our queue.
			cutD = s.DownKbit >= 1000
			cutU = s.UpKbit >= 500
		}
		if c.p.UploadOnly {
			cutD = false
		}
		// Upload traffic under 1/10 of the download is just the download's ACKs
		// (~1/40 of its rate): the delay comes from the download side, and cutting
		// the upload would only starve those ACKs (seen live: an 85 Mbit/s download
		// drove the upload limit to 1.8 Mbit/s).
		if s.UpKbit*10 < s.DownKbit {
			cutU = false
		}
		if !cutD && !cutU {
			c.state = StateHold // bloat we did not cause: cutting would not help
			break
		}
		thr := float64(c.p.DelayThreshold) / float64(time.Millisecond)
		sev := min(max((deltaMs-thr)/(3*thr), 0), 1)
		factor := c.p.CutMin - (c.p.CutMin-c.p.CutDeep)*sev
		if cutD {
			c.down = min(c.down*factor, max(s.DownKbit*0.9, floorD))
		}
		if cutU {
			c.up = min(c.up*factor, max(s.UpKbit*0.9, floorU))
		}
		c.window = c.window[:0]
		c.refractory = 2
		c.state = StateBloat
	case c.refractory > 0:
		c.refractory--
		c.state = StateSettling
	case !haveRTT && len(c.baseline) == 0:
		c.state = StateLearning
	case !busy:
		c.state = StateIdle
	case !haveRTT:
		c.state = StateSteady // no fresh RTT: never grow blind
	default:
		c.state = StateSteady
		if loadD >= c.p.HighLoad && c.down < float64(c.p.MaxDownKbit) {
			c.down *= c.p.StepUp
			c.state = StateRamp
		}
		if loadU >= c.p.HighLoad && c.up < float64(c.p.MaxUpKbit) {
			c.up *= c.p.StepUp
			c.state = StateRamp
		}
	}
	c.down = min(max(c.down, floorD), float64(c.p.MaxDownKbit))
	c.up = min(max(c.up, floorU), float64(c.p.MaxUpKbit))
	return c.Rates()
}
