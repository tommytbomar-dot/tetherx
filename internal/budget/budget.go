// Package budget is the laptop-side data budget: it accounts bytes per phone
// (from session rx/tx counters, carried across reconnects and restarts) and per
// hotspot client (from nftables counters in its own "inet tetherx_budget"
// table), keeps monthly cycles with a reset day, raises health alerts at 80% and
// 100% of a cap, and - only when a client is configured for it - pauses or
// polices that client while it is over budget. 1 GB = 1e9 bytes.
package budget

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/health"
)

const (
	historyKeepDays = 62
	historyAPIDays  = 31
	saveEvery       = time.Minute
	healthPrefix    = "budget."
	nftHealthID     = "budget.nft"
	laptopKey       = "laptop"
)

// PhoneSample is one phone session's cumulative byte counters.
type PhoneSample struct {
	Serial  string
	Name    string
	RxBytes uint64
	TxBytes uint64
}

// Options configures a Tracker.
type Options struct {
	StatePath string
	Config    config.BudgetConfig
	Runner    Runner                     // nil = ExecRunner
	Neighbors func() ([]Neighbor, error) // nil = ReadProcARP
	Now       func() time.Time
	Logf      func(level, format string, args ...any)
}

type cycleUsage struct {
	Start string `json:"start"` // cycle start date (local)
	Bytes uint64 `json:"bytes"`
	Level int    `json:"level"` // last alert level raised: 0, 80, 100
}

type persisted struct {
	Version int                          `json:"version"`
	Last    map[string]uint64            `json:"last"`   // raw counter baselines
	Cycles  map[string]*cycleUsage       `json:"cycles"` // entity -> current cycle
	Daily   map[string]map[string]uint64 `json:"daily"`  // day -> entity -> bytes
	Names   map[string]string            `json:"names"`
	SavedAt time.Time                    `json:"saved_at"`
}

// Tracker owns budget state. All methods are safe for concurrent use.
type Tracker struct {
	mu        sync.Mutex
	cfg       config.BudgetConfig
	st        persisted
	path      string
	runner    Runner
	neighbors func() ([]Neighbor, error)
	now       func() time.Time
	logf      func(level, format string, args ...any)

	dirty    bool
	lastSave time.Time
	kick     chan struct{}

	// nftables state (in memory only; the table is recreated on start).
	installed     bool
	appliedScript string
	owners        map[netip.Addr]string // client IP -> entity key, as applied
	knownIPs      map[netip.Addr]string // sticky IP -> entity key
	enforced      map[netip.Addr]Enforcement
	nftErr        string
	raised        map[string]bool
}

// New returns a Tracker; call Load to restore persisted usage.
func New(opts Options) *Tracker {
	t := &Tracker{
		cfg:       opts.Config,
		path:      opts.StatePath,
		runner:    opts.Runner,
		neighbors: opts.Neighbors,
		now:       opts.Now,
		logf:      opts.Logf,
		kick:      make(chan struct{}, 1),
		owners:    map[netip.Addr]string{},
		knownIPs:  map[netip.Addr]string{},
		enforced:  map[netip.Addr]Enforcement{},
		raised:    map[string]bool{},
	}
	if t.runner == nil {
		t.runner = ExecRunner{}
	}
	if t.neighbors == nil {
		t.neighbors = ReadProcARP
	}
	if t.now == nil {
		t.now = time.Now
	}
	if t.logf == nil {
		t.logf = func(string, string, ...any) {}
	}
	t.st = emptyState()
	return t
}

func emptyState() persisted {
	return persisted{Version: 1, Last: map[string]uint64{}, Cycles: map[string]*cycleUsage{},
		Daily: map[string]map[string]uint64{}, Names: map[string]string{}}
}

// Load restores usage from the state file; a missing file is not an error.
func (t *Tracker) Load() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.path == "" {
		return nil
	}
	data, err := os.ReadFile(t.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	st := emptyState()
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("parse %s: %w", t.path, err)
	}
	if st.Last == nil {
		st.Last = map[string]uint64{}
	}
	if st.Cycles == nil {
		st.Cycles = map[string]*cycleUsage{}
	}
	if st.Daily == nil {
		st.Daily = map[string]map[string]uint64{}
	}
	if st.Names == nil {
		st.Names = map[string]string{}
	}
	// nft counters never survive a restart (the table is recreated).
	for k := range st.Last {
		if strings.HasPrefix(k, "nft:") {
			delete(st.Last, k)
		}
	}
	t.st = st
	return nil
}

// Config returns the active budget config.
func (t *Tracker) Config() config.BudgetConfig {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cfg
}

// SetConfig swaps the config; the next sample (triggered at once) applies it.
func (t *Tracker) SetConfig(cfg config.BudgetConfig) {
	t.mu.Lock()
	t.cfg = cfg
	t.mu.Unlock()
	t.Kick()
}

// Kick asks Run to sample now.
func (t *Tracker) Kick() {
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

// Run samples every interval until ctx ends, then cleans up (table removed,
// state saved).
func (t *Tracker) Run(ctx context.Context, interval time.Duration, phones func() []PhoneSample) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	tk := time.NewTicker(interval)
	defer tk.Stop()
	t.Sample(ctx, phones())
	for {
		select {
		case <-ctx.Done():
			cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			t.Close(cctx)
			cancel()
			return
		case <-tk.C:
		case <-t.kick:
		}
		t.Sample(ctx, phones())
	}
}

// Close removes the nftables table (if installed) and saves state.
func (t *Tracker) Close(ctx context.Context) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.removeTableLocked(ctx)
	_ = t.saveLocked()
}

func delta(last, cur uint64) uint64 {
	if cur >= last {
		return cur - last
	}
	return cur // counter reset (reconnect, restart, table rebuilt)
}

func phoneKey(serial string) string { return "phone:" + serial }
func clientKey(id string) string    { return "client:" + id }

// Sample folds new counter readings into usage, rolls cycles, raises alerts,
// and keeps the nftables table in step with the config.
func (t *Tracker) Sample(ctx context.Context, phones []PhoneSample) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if t.cfg.Disabled {
		t.removeTableLocked(ctx)
		t.clearAlertsLocked()
		return
	}
	t.rollAllLocked(now)

	var phoneTotal uint64
	for _, p := range phones {
		if p.Serial == "" {
			continue
		}
		k := phoneKey(p.Serial)
		cur := p.RxBytes + p.TxBytes
		last, seen := t.st.Last[k]
		d := cur
		if seen {
			d = delta(last, cur)
		}
		t.st.Last[k] = cur
		if p.Name != "" && t.st.Names[k] != p.Name {
			t.st.Names[k] = p.Name
			t.dirty = true
		}
		if d > 0 {
			t.addLocked(k, d, now)
			phoneTotal += d
		}
	}

	if t.cfg.CountClients {
		clientTotal := t.readClientsLocked(ctx, now)
		if phoneTotal > clientTotal {
			t.addLocked(laptopKey, phoneTotal-clientTotal, now)
		}
		t.syncTableLocked(ctx)
	} else {
		t.removeTableLocked(ctx)
	}
	t.alertsLocked()
	if t.dirty && now.Sub(t.lastSave) >= saveEvery {
		_ = t.saveLocked()
	}
}

// readClientsLocked reads nft counters, attributes deltas to their owners, and
// refreshes the IP -> client mapping from config and the neighbor table.
func (t *Tracker) readClientsLocked(ctx context.Context, now time.Time) uint64 {
	var total uint64
	if t.installed {
		out, err := t.runner.Run(ctx, "", ListCountersArgs()...)
		if err == nil {
			var counters map[string]uint64
			counters, err = ParseCounters(out)
			for ip, owner := range t.owners {
				up, dn := CounterNames(ip)
				for _, name := range []string{up, dn} {
					cur, ok := counters[name]
					if !ok {
						continue
					}
					k := "nft:" + name
					d := delta(t.st.Last[k], cur)
					t.st.Last[k] = cur
					if d > 0 {
						t.addLocked(owner, d, now)
						total += d
					}
				}
			}
		}
		if err != nil {
			t.setNftErrLocked(err)
		}
	}
	t.resolveClientsLocked()
	return total
}

func (t *Tracker) tunIface() string {
	if t.cfg.TunIface != "" {
		return t.cfg.TunIface
	}
	return "tetherx0"
}

// resolveClientsLocked maps client IPs to entity keys: configured clients by IP
// or MAC (via ARP), plus any other hotspot neighbor (keyed by MAC). IPs stay
// known for the daemon's lifetime so idle clients keep their counters.
func (t *Tracker) resolveClientsLocked() {
	neigh, _ := t.neighbors()
	byMAC := map[string]config.ClientBudget{}
	ipOnly := map[netip.Addr]bool{} // IPs of clients configured without a MAC
	for _, c := range t.cfg.Clients {
		id := clientID(c)
		if id == "" {
			continue
		}
		if c.MAC != "" {
			byMAC[strings.ToLower(c.MAC)] = c
		}
		if ip, err := netip.ParseAddr(strings.TrimSpace(c.IP)); err == nil && ip.Is4() {
			t.knownIPs[ip] = clientKey(id)
			if strings.TrimSpace(c.MAC) == "" {
				ipOnly[ip] = true
			}
		}
		if c.Name != "" {
			t.st.Names[clientKey(id)] = c.Name
		}
	}
	for _, n := range neigh {
		if !n.IP.Is4() || n.Device == t.tunIface() {
			continue
		}
		if t.cfg.HotspotIface != "" && n.Device != t.cfg.HotspotIface {
			continue
		}
		key := clientKey(n.MAC)
		if c, ok := byMAC[n.MAC]; ok {
			key = clientKey(clientID(c))
		} else if ipOnly[n.IP] {
			continue // keep the IP-configured client's key (cap, action)
		} else if _, ok := t.st.Names[key]; !ok {
			t.st.Names[key] = n.MAC
		}
		t.knownIPs[n.IP] = key
	}
}

func clientID(c config.ClientBudget) string {
	if m := strings.ToLower(strings.TrimSpace(c.MAC)); m != "" {
		return m
	}
	return strings.TrimSpace(c.IP)
}

func (t *Tracker) clientCfg(key string) (config.ClientBudget, bool) {
	for _, c := range t.cfg.Clients {
		if id := clientID(c); id != "" && clientKey(id) == key {
			return c, true
		}
	}
	return config.ClientBudget{}, false
}

// desiredEnforcementLocked lists verdicts for clients over cap with a pause or
// throttle action. Default action is warn: no verdict.
func (t *Tracker) desiredEnforcementLocked() map[netip.Addr]Enforcement {
	out := map[netip.Addr]Enforcement{}
	for ip, key := range t.knownIPs {
		c, ok := t.clientCfg(key)
		if !ok || c.CapGB <= 0 {
			continue
		}
		cu := t.st.Cycles[key]
		if cu == nil || cu.Bytes < capBytes(c.CapGB) {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(c.Action)) {
		case "pause":
			out[ip] = Enforcement{Pause: true}
		case "throttle", "throttle_kbit":
			if c.ThrottleKbit > 0 {
				out[ip] = Enforcement{ThrottleKbit: c.ThrottleKbit}
			}
		}
	}
	return out
}

func (t *Tracker) syncTableLocked(ctx context.Context) {
	enf := t.desiredEnforcementLocked()
	ips := make([]netip.Addr, 0, len(t.knownIPs))
	for ip := range t.knownIPs {
		ips = append(ips, ip)
	}
	script := BuildScript(RuleSpec{TunIface: t.tunIface(), HotspotIface: t.cfg.HotspotIface, IPs: ips, Enforce: enf})
	if t.installed && script == t.appliedScript {
		// Same counters, but an IP may have moved to another device: counters
		// were already credited to the old owner this sample, so switch now.
		t.refreshOwnersLocked()
		return
	}
	if _, err := t.runner.Run(ctx, script, "-f", "-"); err != nil {
		t.setNftErrLocked(err)
		return
	}
	for k := range t.st.Last {
		if strings.HasPrefix(k, "nft:") {
			delete(t.st.Last, k)
		}
	}
	for ip, e := range enf {
		if old, ok := t.enforced[ip]; !ok || old != e {
			t.logf("warn", "data budget: %s %s (over budget)", t.st.Names[t.knownIPs[ip]], e)
		}
	}
	for ip := range t.enforced {
		if _, ok := enf[ip]; !ok {
			t.logf("info", "data budget: %s no longer limited", t.st.Names[t.knownIPs[ip]])
		}
	}
	t.enforced = enf
	t.installed = true
	t.appliedScript = script
	t.refreshOwnersLocked()
	if t.nftErr != "" {
		t.nftErr = ""
		health.Clear(nftHealthID)
	}
}

// refreshOwnersLocked points each counted IP at its current entity key.
func (t *Tracker) refreshOwnersLocked() {
	t.owners = make(map[netip.Addr]string, len(t.knownIPs))
	for ip, k := range t.knownIPs {
		t.owners[ip] = k
	}
}

func (t *Tracker) removeTableLocked(ctx context.Context) {
	if !t.installed {
		return
	}
	if _, err := t.runner.Run(ctx, DeleteScript(), "-f", "-"); err != nil {
		t.setNftErrLocked(err)
		return
	}
	t.installed = false
	t.appliedScript = ""
	t.enforced = map[netip.Addr]Enforcement{}
	t.owners = map[netip.Addr]string{}
}

func (t *Tracker) setNftErrLocked(err error) {
	msg := err.Error()
	if msg != t.nftErr {
		t.logf("warn", "data budget: %s", msg)
	}
	t.nftErr = msg
	health.Set(nftHealthID, health.Warn, "Data budget can't count hotspot clients",
		msg, "The daemon needs CAP_NET_ADMIN and the nft tool; or set [budget] count_clients = false")
}

// resetDayFor returns the entity's reset day (its own, else the default).
func (t *Tracker) resetDayFor(key string) int {
	if strings.HasPrefix(key, "phone:") {
		if p, ok := t.cfg.Phones[strings.TrimPrefix(key, "phone:")]; ok && p.ResetDay > 0 {
			return p.ResetDay
		}
	}
	if c, ok := t.clientCfg(key); ok && c.ResetDay > 0 {
		return c.ResetDay
	}
	return clampDay(t.cfg.ResetDay)
}

func (t *Tracker) capFor(key string) uint64 {
	switch {
	case key == laptopKey:
		return capBytes(t.cfg.LaptopCapGB)
	case strings.HasPrefix(key, "phone:"):
		return capBytes(t.cfg.Phones[strings.TrimPrefix(key, "phone:")].CapGB)
	}
	if c, ok := t.clientCfg(key); ok {
		return capBytes(c.CapGB)
	}
	return 0
}

func capBytes(gb float64) uint64 {
	if gb <= 0 || math.IsNaN(gb) || math.IsInf(gb, 0) {
		return 0
	}
	return uint64(gb * 1e9)
}

func (t *Tracker) cycleLocked(key string, now time.Time) *cycleUsage {
	start, _ := CycleBounds(now, t.resetDayFor(key))
	cu := t.st.Cycles[key]
	if cu == nil {
		cu = &cycleUsage{Start: dayKey(start)}
		t.st.Cycles[key] = cu
		t.dirty = true
	} else if cu.Start != dayKey(start) {
		t.logf("info", "data budget: new cycle for %s (%s used last cycle)", t.displayName(key), FormatBytes(cu.Bytes))
		*cu = cycleUsage{Start: dayKey(start)}
		t.dirty = true
		_ = t.saveLocked()
	}
	return cu
}

func (t *Tracker) rollAllLocked(now time.Time) {
	for k := range t.st.Cycles {
		t.cycleLocked(k, now)
	}
	// prune history
	cut := dayKey(now.AddDate(0, 0, -historyKeepDays))
	for d := range t.st.Daily {
		if d < cut {
			delete(t.st.Daily, d)
			t.dirty = true
		}
	}
}

func (t *Tracker) addLocked(key string, n uint64, now time.Time) {
	t.cycleLocked(key, now).Bytes += n
	dk := dayKey(now)
	day := t.st.Daily[dk]
	if day == nil {
		day = map[string]uint64{}
		t.st.Daily[dk] = day
	}
	day[key] += n
	t.dirty = true
}

func (t *Tracker) displayName(key string) string {
	if key == laptopKey {
		return "This laptop"
	}
	if strings.HasPrefix(key, "phone:") {
		if p, ok := t.cfg.Phones[strings.TrimPrefix(key, "phone:")]; ok && p.Name != "" {
			return p.Name
		}
	}
	if n := t.st.Names[key]; n != "" {
		return n
	}
	return strings.TrimPrefix(strings.TrimPrefix(key, "phone:"), "client:")
}

// Level maps usage to an alert level: 0, 80 or 100.
func Level(used, capB uint64) int {
	if capB == 0 {
		return 0
	}
	switch {
	case used >= capB:
		return 100
	case used*100 >= capB*80:
		return 80
	}
	return 0
}

func healthID(key string) string { return healthPrefix + key }

func (t *Tracker) alertsLocked() {
	seen := map[string]bool{}
	keys := make([]string, 0, len(t.st.Cycles))
	for k := range t.st.Cycles {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cu := t.st.Cycles[k]
		capB := t.capFor(k)
		lvl := Level(cu.Bytes, capB)
		if lvl != cu.Level {
			if lvl > cu.Level {
				t.logf("warn", "data budget: %s at %d%% of %s", t.displayName(k), lvl, FormatBytes(capB))
			}
			cu.Level = lvl
			t.dirty = true
		}
		if lvl == 0 {
			continue
		}
		id := healthID(k)
		seen[id] = true
		level, title := health.Warn, fmt.Sprintf("%s has used 80%% of its data budget", t.displayName(k))
		if lvl >= 100 {
			level, title = health.Crit, fmt.Sprintf("%s is over its data budget", t.displayName(k))
		}
		_, end := CycleBounds(t.now(), t.resetDayFor(k))
		detail := fmt.Sprintf("%s of %s used this cycle (resets %s)", FormatBytes(cu.Bytes), FormatBytes(capB), end.Format("Jan 2"))
		fix := "Raise the cap or reset usage: tetherx data set / tetherx data reset"
		if c, ok := t.clientCfg(k); ok && lvl >= 100 {
			switch strings.ToLower(c.Action) {
			case "pause":
				detail += "; forwarding paused"
			case "throttle", "throttle_kbit":
				detail += fmt.Sprintf("; throttled to %d kbit/s", c.ThrottleKbit)
			}
		}
		health.Set(id, level, title, detail, fix)
		t.raised[id] = true
	}
	for id := range t.raised {
		if !seen[id] {
			health.Clear(id)
			delete(t.raised, id)
		}
	}
}

func (t *Tracker) clearAlertsLocked() {
	for id := range t.raised {
		health.Clear(id)
	}
	t.raised = map[string]bool{}
}

// Reset zeroes the current cycle of one entity key ("phone:SERIAL",
// "client:MAC", "laptop") or of every entity when key is "". Lifts enforcement
// on the next sample (triggered at once).
func (t *Tracker) Reset(key string) error {
	t.mu.Lock()
	found := false
	for k, cu := range t.st.Cycles {
		if key == "" || k == key {
			cu.Bytes, cu.Level = 0, 0
			found = true
		}
	}
	t.dirty = true
	err := t.saveLocked()
	t.alertsLocked()
	t.mu.Unlock()
	if key != "" && !found {
		return fmt.Errorf("unknown budget entity %q", key)
	}
	t.Kick()
	return err
}

func (t *Tracker) saveLocked() error {
	if t.path == "" || !t.dirty {
		return nil
	}
	t.st.SavedAt = t.now()
	data, err := json.MarshalIndent(t.st, "", " ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(t.path, data); err != nil {
		t.logf("warn", "data budget: save %s: %v", t.path, err)
		return err
	}
	t.dirty = false
	t.lastSave = t.now()
	return nil
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// FormatBytes renders bytes in decimal units (carriers bill in GB = 1e9).
func FormatBytes(b uint64) string {
	switch {
	case b >= 1e9:
		return fmt.Sprintf("%.2f GB", float64(b)/1e9)
	case b >= 1e6:
		return fmt.Sprintf("%.1f MB", float64(b)/1e6)
	case b >= 1e3:
		return fmt.Sprintf("%.0f KB", float64(b)/1e3)
	}
	return fmt.Sprintf("%d B", b)
}
