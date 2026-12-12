package session

import (
	"fmt"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/health"
	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/signal"
)

const (
	// primarySignalDwell rate-limits signal/heat-driven primary moves.
	primarySignalDwell = 3 * time.Minute
	// primarySignalPoor is the quality (0..100) below which a healthy primary may be
	// moved to a stably healthy phone with at least primarySignalMargin more.
	primarySignalPoor   = 25
	primarySignalMargin = 30
	// primaryTieMargin: scores within this fraction count as a tie, broken toward the
	// cooler / plugged-in phone.
	primaryTieMargin = 0.03
)

// signalCoach feeds peer_stats into the signal tracker and keeps its health
// warnings in sync. The zero value is ready to use.
type signalCoach struct {
	once   sync.Once
	t      *signal.Tracker
	mu     sync.Mutex
	active map[string]bool // health warning ids currently set
}

func (c *signalCoach) tracker() *signal.Tracker {
	c.once.Do(func() { c.t = signal.NewTracker() })
	return c.t
}

func (c *signalCoach) observe(serial, name string, st proto.StatsPayload, now time.Time) {
	c.tracker().Observe(serial, name, st, now)
}

func (c *signalCoach) rank(serial string, now time.Time) signal.Rank {
	return c.tracker().Rank(serial, now)
}

// status returns per-phone signal status and sets/clears the signal health warnings.
func (c *signalCoach) status(now time.Time) map[string]signal.PhoneStatus {
	st, warns := c.tracker().Status(now)
	c.mu.Lock()
	defer c.mu.Unlock()
	next := make(map[string]bool, len(warns))
	for _, w := range warns {
		next[w.ID] = true
		health.Set(w.ID, health.Level(w.Level), w.Title, w.Detail, w.Fix)
	}
	for id := range c.active {
		if !next[id] {
			health.Clear(id)
		}
	}
	c.active = next
	return st
}

// SignalStatus returns each reporting phone's radio quality, trend and advice (by
// serial) and refreshes the signal-coach health warnings.
func (m *Manager) SignalStatus() map[string]signal.PhoneStatus {
	return m.coach.status(m.now())
}

// signalFactor is the modest (0.855..1.0) weight the signal coach puts on a fully
// healthy phone's primary score: 0.9..1.0 by radio quality (0.95 when unknown),
// times 0.95 when the phone is hot or throttling.
func signalFactor(r signal.Rank) float64 {
	f := 0.95
	if r.Known {
		f = 0.9 + 0.1*float64(r.Quality)/100
	}
	if r.Hot {
		f *= 0.95
	}
	return f
}

// coolerOrPlugged breaks a primary-score tie: a not-hot phone beats a hot one, then a
// charging phone beats one on battery, then a phone >= 3 °C cooler wins.
func coolerOrPlugged(a, b signal.Rank) bool {
	if a.Hot != b.Hot {
		return !a.Hot
	}
	if a.Charging != b.Charging {
		return a.Charging
	}
	return a.TempC > 0 && b.TempC > 0 && a.TempC+3 <= b.TempC
}

// signalMoveReason says why a healthy, unpinned primary (rank cur) should hand over
// to a stably healthy phone (rank to), or "" to stay.
func signalMoveReason(cur, to signal.Rank) string {
	if cur.Hot && !to.Hot && (!to.Known || to.Quality >= primarySignalPoor) {
		return fmt.Sprintf("primary overheating (battery %.0f°C or throttling)", cur.TempC)
	}
	if cur.Known && to.Known && cur.Quality < primarySignalPoor && to.Quality >= cur.Quality+primarySignalMargin && !to.Hot {
		return fmt.Sprintf("signal %d/100 vs %d/100", to.Quality, cur.Quality)
	}
	return ""
}
