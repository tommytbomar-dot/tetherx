// Package signal is the "signal coach": it keeps a short history of each phone's
// cellular radio quality and battery/thermal state (from peer_stats), scores it
// 0-100, and turns it into placement advice and heat/battery warnings. The session
// manager also reads Rank to nudge the auto-primary choice.
//
// Thresholds follow Android's own signal-bar buckets (CellSignalStrengthLte /
// CellSignalStrengthNr level thresholds in AOSP CarrierConfigManager defaults:
// LTE RSRP -115/-105/-95/-85 dBm, LTE RSSNR -3/1/5/13 dB, NR SS-RSRP
// -110/-90/-80/-65 dBm, NR SS-SINR -5/5/15/30 dB) and common field guidance
// (RSRP > -80 excellent, -80..-90 good, -90..-100 fair, < -100 poor; SINR > 20
// excellent, 13..20 good, 0..13 fair, < 0 poor).
package signal

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/proto"
)

const (
	// historyKeep is how far back samples are kept per phone.
	historyKeep = 10 * time.Minute
	// historyMax caps samples per phone (phones report every 10-30 s).
	historyMax = 64
	// dropWindow is the window for "fell N dB" advice.
	dropWindow = 3 * time.Minute
	// dropDB is the fall (dB) in SINR or RSRP that counts as a placement change.
	dropDB = 10
	// staleAfter drops a phone that stopped reporting from status and warnings.
	staleAfter = 3 * time.Minute
	// sameCellFresh is how recent both phones' samples must be to compare cells.
	sameCellFresh = 2 * time.Minute

	// Battery temperature thresholds (°C). Li-ion ages markedly faster above
	// ~40 °C, especially when held at high charge; phones throttle near 45 °C.
	TempWarmC = 40.0
	TempHotC  = 45.0

	// Android PowerManager.THERMAL_STATUS_* values.
	ThermalModerate = 2
	ThermalSevere   = 3
	ThermalCritical = 4
)

// Sample is one peer_stats report.
type Sample struct {
	At      time.Time
	Stats   proto.StatsPayload
	Quality int // 0..100, -1 unknown
}

// PhoneStatus is one phone's entry in /api/status "signal".
type PhoneStatus struct {
	Name          string           `json:"name,omitempty"`
	UpdatedAt     time.Time        `json:"updated_at"`
	AgeSec        float64          `json:"age_s"`
	NetworkType   string           `json:"network_type,omitempty"`
	Cell          *proto.CellStats `json:"cell,omitempty"`
	BatteryPct    int              `json:"battery_pct"`
	BatteryTempC  *float64         `json:"battery_temp_c,omitempty"`
	Charging      *bool            `json:"charging,omitempty"`
	ThermalStatus *int             `json:"thermal_status,omitempty"`
	Quality       int              `json:"quality"`       // 0..100, -1 unknown
	QualityLabel  string           `json:"quality_label"` // excellent/good/fair/poor/unknown
	Trend         string           `json:"trend,omitempty"`
	History       []int            `json:"history,omitempty"` // recent quality values, oldest first
	Advice        []string         `json:"advice"`
}

// Warning is a health warning the caller publishes (see internal/health).
type Warning struct {
	ID     string
	Level  string // "info", "warn", "crit"
	Title  string
	Detail string
	Fix    string
}

// Rank is what the auto-primary needs about a phone.
type Rank struct {
	Known    bool    // a fresh report with a quality score exists
	Quality  int     // 0..100 (valid when Known)
	TempC    float64 // battery temperature, 0 when unknown
	Charging bool
	Hot      bool // thermal status >= SEVERE or battery >= TempHotC
}

type phone struct {
	name    string
	samples []Sample
}

// Tracker holds recent samples for each phone. Safe for concurrent use.
type Tracker struct {
	mu     sync.Mutex
	phones map[string]*phone
}

// NewTracker returns an empty Tracker.
func NewTracker() *Tracker { return &Tracker{phones: make(map[string]*phone)} }

// Observe records a peer_stats report from serial (device name for advice text).
func (t *Tracker) Observe(serial, name string, st proto.StatsPayload, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.phones[serial]
	if p == nil {
		p = &phone{}
		t.phones[serial] = p
	}
	if name != "" {
		p.name = name
	}
	p.samples = append(p.samples, Sample{At: now, Stats: st, Quality: Quality(st.Cell)})
	cut := 0
	for cut < len(p.samples) && now.Sub(p.samples[cut].At) > historyKeep {
		cut++
	}
	if over := len(p.samples) - cut - historyMax; over > 0 {
		cut += over
	}
	if cut > 0 {
		p.samples = append([]Sample(nil), p.samples[cut:]...)
	}
}

// Forget drops serial's history.
func (t *Tracker) Forget(serial string) {
	t.mu.Lock()
	delete(t.phones, serial)
	t.mu.Unlock()
}

// Rank returns serial's latest quality and heat state for the auto-primary.
func (t *Tracker) Rank(serial string, now time.Time) Rank {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.phones[serial]
	if p == nil || len(p.samples) == 0 {
		return Rank{}
	}
	last := p.samples[len(p.samples)-1]
	if now.Sub(last.At) > staleAfter {
		return Rank{}
	}
	r := Rank{Quality: last.Quality, Known: last.Quality >= 0}
	if last.Stats.BatteryTempC != nil {
		r.TempC = *last.Stats.BatteryTempC
	}
	if last.Stats.Charging != nil {
		r.Charging = *last.Stats.Charging
	}
	r.Hot = r.TempC >= TempHotC || (last.Stats.ThermalStatus != nil && *last.Stats.ThermalStatus >= ThermalSevere)
	return r
}

// Status returns every fresh phone's status (stale phones are pruned) and the
// health warnings that should be active now.
func (t *Tracker) Status(now time.Time) (map[string]PhoneStatus, []Warning) {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]PhoneStatus, len(t.phones))
	var warns []Warning
	serials := make([]string, 0, len(t.phones))
	for serial, p := range t.phones {
		if len(p.samples) == 0 || now.Sub(p.samples[len(p.samples)-1].At) > staleAfter {
			delete(t.phones, serial)
			continue
		}
		serials = append(serials, serial)
	}
	sort.Strings(serials)
	for _, serial := range serials {
		p := t.phones[serial]
		ps, w := phoneStatus(serial, p, now)
		out[serial] = ps
		warns = append(warns, w...)
	}
	// Cross-phone advice: two phones on the same serving cell.
	for i := 0; i < len(serials); i++ {
		for j := i + 1; j < len(serials); j++ {
			a, b := t.phones[serials[i]], t.phones[serials[j]]
			if msg := sameCellAdvice(displayName(serials[i], a), displayName(serials[j], b), a, b, now); msg != "" {
				for _, s := range []string{serials[i], serials[j]} {
					ps := out[s]
					ps.Advice = append(ps.Advice, msg)
					out[s] = ps
				}
			}
		}
	}
	return out, warns
}

func displayName(serial string, p *phone) string {
	if p.name != "" {
		return p.name
	}
	return serial
}

func phoneStatus(serial string, p *phone, now time.Time) (PhoneStatus, []Warning) {
	last := p.samples[len(p.samples)-1]
	st := last.Stats
	ps := PhoneStatus{
		Name:          p.name,
		UpdatedAt:     last.At,
		AgeSec:        math.Round(now.Sub(last.At).Seconds()*10) / 10,
		NetworkType:   st.NetworkType,
		Cell:          st.Cell,
		BatteryPct:    st.BatteryPct,
		BatteryTempC:  st.BatteryTempC,
		Charging:      st.Charging,
		ThermalStatus: st.ThermalStatus,
		Quality:       last.Quality,
		QualityLabel:  Label(last.Quality),
		Trend:         trend(p.samples, now),
		Advice:        []string{},
	}
	for _, s := range p.samples {
		if s.Quality >= 0 {
			ps.History = append(ps.History, s.Quality)
		}
	}
	name := displayName(serial, p)
	ps.Advice = append(ps.Advice, advice(name, p.samples, now)...)
	return ps, warnings(serial, name, st, last.Quality)
}

// lin maps v linearly from [lo,hi] onto [0,100], clamped.
func lin(v, lo, hi float64) float64 {
	return math.Max(0, math.Min(100, (v-lo)/(hi-lo)*100))
}

// Quality scores a cell report 0..100 (-1 when it carries no signal values).
// LTE: RSRP -120..-80 dBm and SINR -3..20 dB weighted 60/40 (RSRQ -20..-8 dB stands
// in for a missing SINR). NR: SS-RSRP -115..-75 dBm and SS-SINR -5..25 dB. Under
// 5G NSA both legs carry data: the better leg counts 70 %, the other 30 %. With no
// dBm values, Android's 0..4 bar level is used.
func Quality(c *proto.CellStats) int {
	if c == nil {
		return -1
	}
	lte := legScore(c.RSRP, c.SINR, c.RSRQ, -120, -80, -3, 20)
	nr := legScore(c.NRRSRP, c.NRSINR, c.NRRSRQ, -115, -75, -5, 25)
	var q float64
	switch {
	case lte >= 0 && nr >= 0:
		q = 0.7*math.Max(lte, nr) + 0.3*math.Min(lte, nr)
	case lte >= 0:
		q = lte
	case nr >= 0:
		q = nr
	case c.Level != nil && *c.Level >= 0 && *c.Level <= 4:
		q = float64(*c.Level) * 25
	default:
		return -1
	}
	return int(math.Round(q))
}

func legScore(rsrp, sinr, rsrq *int, rLo, rHi, sLo, sHi float64) float64 {
	if rsrp == nil {
		return -1
	}
	r := lin(float64(*rsrp), rLo, rHi)
	switch {
	case sinr != nil:
		return 0.6*r + 0.4*lin(float64(*sinr), sLo, sHi)
	case rsrq != nil:
		return 0.6*r + 0.4*lin(float64(*rsrq), -20, -8)
	}
	return r
}

// Label names a quality score.
func Label(q int) string {
	switch {
	case q < 0:
		return "unknown"
	case q >= 75:
		return "excellent"
	case q >= 50:
		return "good"
	case q >= 25:
		return "fair"
	}
	return "poor"
}

// trend compares the latest quality with the average of samples 1-4 minutes old.
func trend(ss []Sample, now time.Time) string {
	last := ss[len(ss)-1]
	if last.Quality < 0 {
		return ""
	}
	sum, n := 0, 0
	for _, s := range ss[:len(ss)-1] {
		age := now.Sub(s.At)
		if s.Quality >= 0 && age >= time.Minute && age <= 4*time.Minute {
			sum += s.Quality
			n++
		}
	}
	if n == 0 {
		return ""
	}
	d := float64(last.Quality) - float64(sum)/float64(n)
	switch {
	case d >= 10:
		return "rising"
	case d <= -10:
		return "falling"
	}
	return "steady"
}

// fall returns how far a metric fell from its best within dropWindow to now, and
// how long ago that best was.
func fall(ss []Sample, now time.Time, get func(*proto.CellStats) *int) (int, time.Duration) {
	last := ss[len(ss)-1]
	if last.Stats.Cell == nil || get(last.Stats.Cell) == nil {
		return 0, 0
	}
	cur := *get(last.Stats.Cell)
	best, bestAt := cur, last.At
	for _, s := range ss[:len(ss)-1] {
		if now.Sub(s.At) > dropWindow || s.Stats.Cell == nil || get(s.Stats.Cell) == nil {
			continue
		}
		if v := *get(s.Stats.Cell); v > best {
			best, bestAt = v, s.At
		}
	}
	return best - cur, last.At.Sub(bestAt)
}

func minutes(d time.Duration) string {
	m := int(math.Ceil(d.Minutes()))
	if m <= 1 {
		return "1 min"
	}
	return fmt.Sprintf("%d min", m)
}

// advice is the placement/battery advice for one phone, most useful first.
func advice(name string, ss []Sample, now time.Time) []string {
	var out []string
	last := ss[len(ss)-1]
	st := last.Stats
	c := st.Cell

	type metric struct {
		label string
		get   func(*proto.CellStats) *int
	}
	for _, m := range []metric{
		{"5G SINR", func(c *proto.CellStats) *int { return c.NRSINR }},
		{"SINR", func(c *proto.CellStats) *int { return c.SINR }},
		{"5G RSRP", func(c *proto.CellStats) *int { return c.NRRSRP }},
		{"RSRP", func(c *proto.CellStats) *int { return c.RSRP }},
	} {
		if d, ago := fall(ss, now, m.get); d >= dropDB {
			out = append(out, fmt.Sprintf("%s %s fell %d dB in %s — moved or blocked? Try it back where it was, or by a window.", name, m.label, d, minutes(ago)))
			break // one drop message is enough
		}
	}
	if c != nil && last.Quality >= 0 && last.Quality < 25 {
		out = append(out, fmt.Sprintf("%s signal is poor (%s). Metal walls block signal: put it in a window facing the tower, or outside the camper.", name, describe(c)))
	} else if c != nil && last.Quality >= 25 && last.Quality < 50 {
		out = append(out, fmt.Sprintf("%s signal is fair (%s); a window or higher spot may help.", name, describe(c)))
	}
	if c != nil && c.Note == "no_location_permission" {
		out = append(out, fmt.Sprintf("%s: allow TetherX \"Location\" to show band and cell (needed to tell if both phones share a tower).", name))
	}
	charging := st.Charging != nil && *st.Charging
	if st.BatteryTempC != nil {
		t := *st.BatteryTempC
		switch {
		case t >= TempHotC:
			out = append(out, fmt.Sprintf("%s battery %.0f°C — too hot%s. Move it to shade/airflow, remove the case, and turn on the 80%% charge limit.", name, t, chargingNote(charging)))
		case t >= TempWarmC && charging:
			out = append(out, fmt.Sprintf("%s battery %.0f°C while charging — wears the battery. Enable the 80%% limit (Pixel: Charging optimization; Samsung: Protect battery) and give it airflow.", name, t))
		case t >= TempWarmC:
			out = append(out, fmt.Sprintf("%s battery %.0f°C — warm; keep it out of the sun.", name, t))
		}
	}
	if st.ThermalStatus != nil {
		switch ts := *st.ThermalStatus; {
		case ts >= ThermalSevere:
			out = append(out, fmt.Sprintf("%s is thermal throttling (%s) — speed will drop. Cool it down; the other phone may take over as primary.", name, ThermalLabel(ts)))
		case ts == ThermalModerate:
			out = append(out, fmt.Sprintf("%s is warming (thermal %s).", name, ThermalLabel(ts)))
		}
	}
	if st.Charging != nil && !charging && st.BatteryPct > 0 && st.BatteryPct <= 20 {
		out = append(out, fmt.Sprintf("%s on battery at %d%% — plug it in.", name, st.BatteryPct))
	}
	return out
}

func chargingNote(charging bool) string {
	if charging {
		return " while charging"
	}
	return ""
}

// describe renders the key radio numbers, e.g. "RSRP -112 dBm, SINR 2 dB, n41".
func describe(c *proto.CellStats) string {
	var parts []string
	if c.NRRSRP != nil {
		parts = append(parts, fmt.Sprintf("5G RSRP %d dBm", *c.NRRSRP))
	}
	if c.NRSINR != nil {
		parts = append(parts, fmt.Sprintf("5G SINR %d dB", *c.NRSINR))
	}
	if c.RSRP != nil {
		parts = append(parts, fmt.Sprintf("RSRP %d dBm", *c.RSRP))
	}
	if c.SINR != nil {
		parts = append(parts, fmt.Sprintf("SINR %d dB", *c.SINR))
	}
	if len(parts) == 0 && c.Level != nil {
		parts = append(parts, fmt.Sprintf("%d/4 bars", *c.Level))
	}
	if c.Band != "" {
		parts = append(parts, c.Band)
	}
	return strings.Join(parts, ", ")
}

// sameCellAdvice reports two phones served by the same cell (same PCI on the same
// ARFCN or band), where they share one sector's capacity.
func sameCellAdvice(an, bn string, a, b *phone, now time.Time) string {
	la, lb := a.samples[len(a.samples)-1], b.samples[len(b.samples)-1]
	if now.Sub(la.At) > sameCellFresh || now.Sub(lb.At) > sameCellFresh {
		return ""
	}
	ca, cb := la.Stats.Cell, lb.Stats.Cell
	if ca == nil || cb == nil || ca.PCI == nil || cb.PCI == nil || *ca.PCI != *cb.PCI {
		return ""
	}
	if ca.Carrier != "" && cb.Carrier != "" && !strings.EqualFold(ca.Carrier, cb.Carrier) {
		return ""
	}
	switch {
	case ca.ARFCN != 0 && cb.ARFCN != 0:
		if ca.ARFCN != cb.ARFCN {
			return ""
		}
	case ca.Band != "" && cb.Band != "":
		if ca.Band != cb.Band {
			return ""
		}
	case ca.CellID != 0 && cb.CellID != 0:
		if ca.CellID != cb.CellID {
			return ""
		}
	default:
		return ""
	}
	where := fmt.Sprintf("PCI %d", *ca.PCI)
	if ca.Band != "" {
		where += " " + ca.Band
	}
	return fmt.Sprintf("%s and %s are on the same cell (%s) — they share one sector, so bonding adds little speed. Moving one phone to another side of the camper may land it on a different sector.", an, bn, where)
}

// ThermalLabel names an Android thermal status.
func ThermalLabel(ts int) string {
	switch ts {
	case 0:
		return "none"
	case 1:
		return "light"
	case 2:
		return "moderate"
	case 3:
		return "severe"
	case 4:
		return "critical"
	case 5:
		return "emergency"
	case 6:
		return "shutdown"
	}
	return "unknown"
}

// warnings returns the health warnings for one phone (ids "signal.<kind>.<serial>").
func warnings(serial, name string, st proto.StatsPayload, q int) []Warning {
	var out []Warning
	charging := st.Charging != nil && *st.Charging
	if st.BatteryTempC != nil {
		t := *st.BatteryTempC
		switch {
		case t >= TempHotC:
			out = append(out, Warning{ID: "signal.heat." + serial, Level: "crit",
				Title:  fmt.Sprintf("%s battery %.0f°C", name, t),
				Detail: "Sustained heat above 45 °C" + chargingNote(charging) + " shortens battery life and can make the phone throttle or stop charging.",
				Fix:    "Move the phone to shade/airflow, remove its case, and enable the 80% charge limit (Pixel: Charging optimization; Samsung: Protect battery)."})
		case t >= TempWarmC && charging:
			out = append(out, Warning{ID: "signal.heat." + serial, Level: "warn",
				Title:  fmt.Sprintf("%s battery %.0f°C while charging", name, t),
				Detail: "Charging while warm, held near 100%, wears the battery fastest.",
				Fix:    "Enable the 80% charge limit (Pixel: Settings > Battery > Charging optimization; Samsung: Battery > Protect battery) and give it airflow."})
		}
	}
	if st.ThermalStatus != nil && *st.ThermalStatus >= ThermalSevere {
		lvl := "warn"
		if *st.ThermalStatus >= ThermalCritical {
			lvl = "crit"
		}
		out = append(out, Warning{ID: "signal.thermal." + serial, Level: lvl,
			Title:  fmt.Sprintf("%s thermal throttling (%s)", name, ThermalLabel(*st.ThermalStatus)),
			Detail: "Android is limiting performance to cool down; tethering speed will drop.",
			Fix:    "Cool the phone (shade, airflow, unplug briefly if very hot)."})
	}
	if q >= 0 && q < 15 {
		out = append(out, Warning{ID: "signal.poor." + serial, Level: "warn",
			Title:  fmt.Sprintf("%s signal very poor (%d/100)", name, q),
			Detail: describe(st.Cell),
			Fix:    "Move the phone to a window facing the tower, or outside the camper."})
	}
	return out
}
