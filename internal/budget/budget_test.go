package budget

import (
	"context"
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/health"
)

type fakeRunner struct {
	mu        sync.Mutex
	scripts   []string
	counters  map[string]uint64
	failList  error
	failApply error
}

func (f *fakeRunner) Run(_ context.Context, stdin string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(args) > 0 && args[0] == "-f" {
		if f.failApply != nil {
			return nil, f.failApply
		}
		f.scripts = append(f.scripts, stdin)
		if strings.Contains(stdin, "table inet tetherx_budget {\n") {
			f.counters = map[string]uint64{} // recreated table: counters restart
		}
		return nil, nil
	}
	if f.failList != nil {
		return nil, f.failList
	}
	var b strings.Builder
	b.WriteString(`{"nftables":[{"metainfo":{"version":"1.0.9"}}`)
	for n, v := range f.counters {
		fmt.Fprintf(&b, `,{"counter":{"family":"inet","name":%q,"table":"tetherx_budget","handle":1,"packets":1,"bytes":%d}}`, n, v)
	}
	b.WriteString(`]}`)
	return []byte(b.String()), nil
}

func (f *fakeRunner) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.scripts) == 0 {
		return ""
	}
	return f.scripts[len(f.scripts)-1]
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestTracker(t *testing.T, cfg config.BudgetConfig, c *clock, r Runner, neigh []Neighbor) (*Tracker, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "budget.json")
	tr := New(Options{StatePath: path, Config: cfg, Runner: r, Now: c.now,
		Neighbors: func() ([]Neighbor, error) { return neigh, nil }})
	return tr, path
}

func usage(tr *Tracker, key string) uint64 {
	for _, e := range tr.Report().Entities {
		if e.Key == key {
			return e.Bytes
		}
	}
	return 0
}

func TestPhoneAccumulatesAcrossResetsAndRestart(t *testing.T) {
	c := &clock{time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)}
	cfg := config.BudgetConfig{ResetDay: 1, Phones: map[string]config.PhoneBudget{"MOM": {CapGB: 10}}}
	tr, path := newTestTracker(t, cfg, c, &fakeRunner{}, nil)
	ctx := context.Background()
	tr.Sample(ctx, []PhoneSample{{Serial: "MOM", RxBytes: 100, TxBytes: 50}})
	tr.Sample(ctx, []PhoneSample{{Serial: "MOM", RxBytes: 300, TxBytes: 100}})
	if got := usage(tr, "phone:MOM"); got != 400 {
		t.Fatalf("usage = %d, want 400", got)
	}
	// reconnect: session counters restart from 0
	tr.Sample(ctx, []PhoneSample{{Serial: "MOM", RxBytes: 70, TxBytes: 0}})
	if got := usage(tr, "phone:MOM"); got != 470 {
		t.Fatalf("after reset usage = %d, want 470", got)
	}
	tr.Close(ctx)

	// daemon restart: new tracker loads state; counters restarted
	tr2 := New(Options{StatePath: path, Config: cfg, Runner: &fakeRunner{}, Now: c.now,
		Neighbors: func() ([]Neighbor, error) { return nil, nil }})
	if err := tr2.Load(); err != nil {
		t.Fatal(err)
	}
	tr2.Sample(ctx, []PhoneSample{{Serial: "MOM", RxBytes: 30}})
	if got := usage(tr2, "phone:MOM"); got != 500 {
		t.Fatalf("after restart usage = %d, want 500", got)
	}
	// same counters again: no double count
	tr2.Sample(ctx, []PhoneSample{{Serial: "MOM", RxBytes: 30}})
	if got := usage(tr2, "phone:MOM"); got != 500 {
		t.Fatalf("repeat sample usage = %d, want 500", got)
	}
	rep := tr2.Report()
	if len(rep.Days) != 31 || rep.Days[30].Date != "2026-12-10" || rep.Days[30].Total != 500 {
		t.Fatalf("history tail = %+v (len %d)", rep.Days[len(rep.Days)-1], len(rep.Days))
	}
}

func TestCycleBoundsShortMonths(t *testing.T) {
	loc := time.UTC
	cases := []struct {
		now        time.Time
		day        int
		start, end string
	}{
		{time.Date(2026, 2, 15, 0, 0, 0, 0, loc), 31, "2026-01-31", "2026-02-28"},
		{time.Date(2026, 2, 28, 0, 0, 0, 0, loc), 31, "2026-02-28", "2026-03-31"},
		{time.Date(2028, 2, 29, 5, 0, 0, 0, loc), 30, "2028-02-29", "2028-03-30"},
		{time.Date(2026, 3, 29, 0, 0, 0, 0, loc), 30, "2026-02-28", "2026-03-30"},
		{time.Date(2026, 12, 12, 0, 0, 0, 0, loc), 15, "2026-11-15", "2026-12-15"},
		{time.Date(2027, 1, 3, 0, 0, 0, 0, loc), 5, "2026-12-05", "2027-01-05"},
		{time.Date(2026, 4, 30, 23, 0, 0, 0, loc), 31, "2026-04-30", "2026-05-31"},
		{time.Date(2026, 5, 1, 0, 0, 0, 0, loc), 0, "2026-05-01", "2026-06-01"},
	}
	for _, tc := range cases {
		s, e := CycleBounds(tc.now, tc.day)
		if dayKey(s) != tc.start || dayKey(e) != tc.end {
			t.Errorf("CycleBounds(%s, %d) = %s..%s, want %s..%s", dayKey(tc.now), tc.day, dayKey(s), dayKey(e), tc.start, tc.end)
		}
	}
}

func TestCycleRolloverOnResetDay(t *testing.T) {
	c := &clock{time.Date(2026, 2, 27, 23, 0, 0, 0, time.Local)}
	cfg := config.BudgetConfig{Phones: map[string]config.PhoneBudget{"P": {CapGB: 1, ResetDay: 31}}}
	tr, _ := newTestTracker(t, cfg, c, &fakeRunner{}, nil)
	ctx := context.Background()
	tr.Sample(ctx, []PhoneSample{{Serial: "P", RxBytes: 900}})
	c.t = time.Date(2026, 2, 28, 0, 30, 0, 0, time.Local) // Feb has no 31st: resets on the 28th
	tr.Sample(ctx, []PhoneSample{{Serial: "P", RxBytes: 1000}})
	if got := usage(tr, "phone:P"); got != 100 {
		t.Fatalf("after rollover usage = %d, want 100", got)
	}
	// history keeps both days
	rep := tr.Report()
	if rep.Days[29].Date != "2026-02-27" || rep.Days[29].Total != 900 {
		t.Fatalf("day before = %+v", rep.Days[29])
	}
}

func TestAlertThresholds(t *testing.T) {
	if Level(79, 100) != 0 || Level(80, 100) != 80 || Level(99, 100) != 80 || Level(100, 100) != 100 || Level(5, 0) != 0 {
		t.Fatal("Level thresholds wrong")
	}
	c := &clock{time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)}
	cfg := config.BudgetConfig{Phones: map[string]config.PhoneBudget{"ALRT": {Name: "Mom", CapGB: 0.000001}}} // 1000 B
	tr, _ := newTestTracker(t, cfg, c, &fakeRunner{}, nil)
	ctx := context.Background()
	find := func() *health.Warning {
		for _, w := range health.List() {
			if w.ID == "budget.phone:ALRT" {
				w := w
				return &w
			}
		}
		return nil
	}
	tr.Sample(ctx, []PhoneSample{{Serial: "ALRT", RxBytes: 500}})
	if find() != nil {
		t.Fatal("alert at 50%")
	}
	tr.Sample(ctx, []PhoneSample{{Serial: "ALRT", RxBytes: 850}})
	if w := find(); w == nil || w.Level != health.Warn || !strings.Contains(w.Title, "Mom") {
		t.Fatalf("80%% alert = %+v", w)
	}
	tr.Sample(ctx, []PhoneSample{{Serial: "ALRT", RxBytes: 1000}})
	if w := find(); w == nil || w.Level != health.Crit {
		t.Fatalf("100%% alert = %+v", w)
	}
	if err := tr.Reset("phone:ALRT"); err != nil {
		t.Fatal(err)
	}
	if find() != nil {
		t.Fatal("alert survived reset")
	}
}

func TestClientCountingLaptopAndEnforcement(t *testing.T) {
	c := &clock{time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)}
	tv := netip.MustParseAddr("10.42.0.178")
	other := netip.MustParseAddr("10.42.0.50")
	neigh := []Neighbor{
		{IP: tv, MAC: "94:b3:f7:e8:48:70", Device: "wlp0s20f3"},
		{IP: other, MAC: "aa:bb:cc:dd:ee:ff", Device: "wlp0s20f3"},
		{IP: netip.MustParseAddr("192.168.1.1"), MAC: "11:22:33:44:55:66", Device: "tetherx0"},
	}
	cfg := config.BudgetConfig{CountClients: true, Clients: []config.ClientBudget{
		{Name: "TV", MAC: "94:B3:F7:E8:48:70", CapGB: 0.000002, Action: "pause"}, // 2000 B
	}}
	fr := &fakeRunner{}
	tr, _ := newTestTracker(t, cfg, c, fr, neigh)
	ctx := context.Background()

	tr.Sample(ctx, []PhoneSample{{Serial: "P", RxBytes: 0}})
	s := fr.last()
	if !strings.Contains(s, "counter up_10_42_0_178 {}") || !strings.Contains(s, "priority -150; policy accept;") ||
		strings.Contains(s, "drop") || strings.Contains(s, "192.168.1.1") {
		t.Fatalf("initial script:\n%s", s)
	}
	nApplied := len(fr.scripts)

	fr.mu.Lock()
	fr.counters["up_10_42_0_178"] = 300
	fr.counters["dn_10_42_0_178"] = 1200
	fr.counters["dn_10_42_0_50"] = 100
	fr.mu.Unlock()
	tr.Sample(ctx, []PhoneSample{{Serial: "P", RxBytes: 2000}})
	if got := usage(tr, "client:94:b3:f7:e8:48:70"); got != 1500 {
		t.Fatalf("tv = %d", got)
	}
	if got := usage(tr, "client:aa:bb:cc:dd:ee:ff"); got != 100 {
		t.Fatalf("other = %d", got)
	}
	if got := usage(tr, "laptop"); got != 400 {
		t.Fatalf("laptop = %d, want 2000-1600", got)
	}
	if len(fr.scripts) != nApplied {
		t.Fatal("table rebuilt without a change")
	}

	// TV crosses its cap -> pause rules
	fr.mu.Lock()
	fr.counters["dn_10_42_0_178"] = 1800
	fr.mu.Unlock()
	tr.Sample(ctx, []PhoneSample{{Serial: "P", RxBytes: 2600}})
	s = fr.last()
	if !strings.Contains(s, `ip saddr 10.42.0.178 oifname "tetherx0" drop`) || !strings.Contains(s, `ip daddr 10.42.0.178 iifname "tetherx0" drop`) {
		t.Fatalf("pause not applied:\n%s", s)
	}
	if strings.Contains(s, "10.42.0.50 oifname \"tetherx0\" drop") {
		t.Fatal("unconfigured client paused")
	}
	if sum := tr.Summary(); sum.Enforced != 1 {
		t.Fatalf("summary = %+v", sum)
	}
	// counters restarted with the rebuilt table: a fresh reading is not lost
	fr.mu.Lock()
	fr.counters["dn_10_42_0_178"] = 10
	fr.mu.Unlock()
	tr.Sample(ctx, []PhoneSample{{Serial: "P", RxBytes: 2610}})
	if got := usage(tr, "client:94:b3:f7:e8:48:70"); got != 2110 {
		t.Fatalf("tv after rebuild = %d, want 2110", got)
	}

	// reset lifts the pause
	if err := tr.Reset("client:94:b3:f7:e8:48:70"); err != nil {
		t.Fatal(err)
	}
	tr.Sample(ctx, nil)
	if s = fr.last(); strings.Contains(s, "drop") {
		t.Fatalf("pause not removed:\n%s", s)
	}

	// disabling client counting deletes the table
	cfg.CountClients = false
	tr.SetConfig(cfg)
	tr.Sample(ctx, nil)
	if s = fr.last(); s != DeleteScript() {
		t.Fatalf("table not deleted: %q", s)
	}
	if tr.Report().TableActive {
		t.Fatal("table still active")
	}
}

func TestThrottleAndClose(t *testing.T) {
	c := &clock{time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)}
	ip := netip.MustParseAddr("10.42.0.9")
	cfg := config.BudgetConfig{CountClients: true, HotspotIface: "wlp0s20f3", Clients: []config.ClientBudget{
		{Name: "Laptop2", IP: "10.42.0.9", CapGB: 0.000001, Action: "throttle_kbit", ThrottleKbit: 2000},
	}}
	fr := &fakeRunner{}
	tr, _ := newTestTracker(t, cfg, c, fr, nil)
	ctx := context.Background()
	tr.Sample(ctx, nil)
	fr.mu.Lock()
	fr.counters["up_10_42_0_9"] = 5000
	fr.mu.Unlock()
	tr.Sample(ctx, nil)
	s := fr.last()
	want := `ip saddr 10.42.0.9 iifname "wlp0s20f3" oifname "tetherx0" limit rate over 250 kbytes/second drop`
	if !strings.Contains(s, want) {
		t.Fatalf("throttle missing:\n%s", s)
	}
	if e := tr.desiredEnforcementLocked()[ip]; e.ThrottleKbit != 2000 {
		t.Fatalf("enforcement = %+v", e)
	}
	tr.Close(ctx)
	if fr.last() != DeleteScript() {
		t.Fatal("Close did not delete table")
	}
}

func TestNftErrorRaisesHealth(t *testing.T) {
	c := &clock{time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)}
	fr := &fakeRunner{failApply: fmt.Errorf("Operation not permitted")}
	tr, _ := newTestTracker(t, config.BudgetConfig{CountClients: true}, c, fr, nil)
	tr.Sample(context.Background(), nil)
	found := false
	for _, w := range health.List() {
		if w.ID == nftHealthID {
			found = true
		}
	}
	if !found || tr.Report().NftError == "" {
		t.Fatal("nft failure not surfaced")
	}
	health.Clear(nftHealthID)
}

func TestParseCountersAndARP(t *testing.T) {
	js := `{"nftables":[{"metainfo":{"version":"1.0.9"}},{"counter":{"family":"inet","name":"up_10_42_0_178","table":"tetherx_budget","handle":2,"packets":10,"bytes":12345}},{"counter":{"family":"inet","name":"x","table":"other","handle":3,"packets":1,"bytes":9}}]}`
	m, err := ParseCounters([]byte(js))
	if err != nil || len(m) != 1 || m["up_10_42_0_178"] != 12345 {
		t.Fatalf("ParseCounters = %v, %v", m, err)
	}
	if _, err := ParseCounters([]byte("nope")); err == nil {
		t.Fatal("want parse error")
	}
	arp := `IP address       HW type     Flags       HW address            Mask     Device
10.42.0.178      0x1         0x2         94:B3:F7:E8:48:70     *        wlp0s20f3
10.42.0.77       0x1         0x0         00:00:00:00:00:00     *        wlp0s20f3
`
	n := ParseARP(strings.NewReader(arp))
	if len(n) != 1 || n[0].MAC != "94:b3:f7:e8:48:70" || n[0].Device != "wlp0s20f3" {
		t.Fatalf("ParseARP = %+v", n)
	}
	if got := ListCountersArgs(); strings.Join(got, " ") != "-j list counters table inet tetherx_budget" {
		t.Fatalf("args = %v", got)
	}
}

func TestBuildScriptIdempotentHeader(t *testing.T) {
	s := BuildScript(RuleSpec{IPs: []netip.Addr{netip.MustParseAddr("10.42.0.2"), netip.MustParseAddr("fe80::1")}})
	if !strings.HasPrefix(s, "table inet tetherx_budget {}\ndelete table inet tetherx_budget\n") {
		t.Fatalf("header:\n%s", s)
	}
	// "fwd" is an nft keyword (syntax error); the chain must not be called that.
	if !strings.Contains(s, "\tchain forward_budget {\n\t\ttype filter hook forward priority -150; policy accept;") {
		t.Fatalf("chain header:\n%s", s)
	}
	if strings.Contains(s, "fe80") {
		t.Fatal("IPv6 should be skipped")
	}
	if !strings.Contains(s, `ip daddr 10.42.0.2 iifname "tetherx0" counter name dn_10_42_0_2`) {
		t.Fatalf("counter rule missing:\n%s", s)
	}
}

// An IP handed to a different device (DHCP reuse) must credit the new owner
// from the next reading on, even though the nft table itself is unchanged.
func TestClientIPMovesToNewDevice(t *testing.T) {
	c := &clock{time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)}
	ip := netip.MustParseAddr("10.42.0.50")
	var mu sync.Mutex
	neigh := []Neighbor{{IP: ip, MAC: "aa:aa:aa:aa:aa:aa", Device: "wlp0s20f3"}}
	fr := &fakeRunner{}
	tr := New(Options{StatePath: filepath.Join(t.TempDir(), "budget.json"),
		Config: config.BudgetConfig{CountClients: true}, Runner: fr, Now: c.now,
		Neighbors: func() ([]Neighbor, error) {
			mu.Lock()
			defer mu.Unlock()
			return append([]Neighbor(nil), neigh...), nil
		}})
	ctx := context.Background()
	setDn := func(v uint64) {
		fr.mu.Lock()
		fr.counters["dn_10_42_0_50"] = v
		fr.mu.Unlock()
	}
	tr.Sample(ctx, nil)
	setDn(100)
	tr.Sample(ctx, nil)
	// 50 more bytes by the old device, then the IP moves to a new device.
	setDn(150)
	mu.Lock()
	neigh = []Neighbor{{IP: ip, MAC: "bb:bb:bb:bb:bb:bb", Device: "wlp0s20f3"}}
	mu.Unlock()
	nApplied := len(fr.scripts)
	tr.Sample(ctx, nil)
	if len(fr.scripts) != nApplied {
		t.Fatal("table rebuilt; test needs the unchanged-script path")
	}
	setDn(250)
	tr.Sample(ctx, nil)
	if got := usage(tr, "client:aa:aa:aa:aa:aa:aa"); got != 150 {
		t.Fatalf("old owner = %d, want 150", got)
	}
	if got := usage(tr, "client:bb:bb:bb:bb:bb:bb"); got != 100 {
		t.Fatalf("new owner = %d, want 100", got)
	}
}

// A client configured only by IP keeps its key (cap, enforcement) once its MAC
// shows up in the neighbor table.
func TestIPOnlyClientKeepsKeyWhenInARP(t *testing.T) {
	c := &clock{time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)}
	neigh := []Neighbor{{IP: netip.MustParseAddr("10.42.0.178"), MAC: "94:b3:f7:e8:48:70", Device: "wlp0s20f3"}}
	cfg := config.BudgetConfig{CountClients: true, Clients: []config.ClientBudget{
		{Name: "TV", IP: "10.42.0.178", CapGB: 0.000002, Action: "pause"}, // 2000 B
	}}
	fr := &fakeRunner{}
	tr, _ := newTestTracker(t, cfg, c, fr, neigh)
	ctx := context.Background()
	tr.Sample(ctx, nil)
	fr.mu.Lock()
	fr.counters["dn_10_42_0_178"] = 2500
	fr.mu.Unlock()
	tr.Sample(ctx, nil)
	if got := usage(tr, "client:10.42.0.178"); got != 2500 {
		t.Fatalf("ip-only client = %d, want 2500", got)
	}
	if got := usage(tr, "client:94:b3:f7:e8:48:70"); got != 0 {
		t.Fatalf("usage went to MAC key: %d", got)
	}
	if s := fr.last(); !strings.Contains(s, `ip daddr 10.42.0.178 iifname "tetherx0" drop`) {
		t.Fatalf("pause not applied:\n%s", s)
	}
}
