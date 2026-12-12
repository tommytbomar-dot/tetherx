package signal

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/proto"
)

func ip(v int) *int         { return &v }
func fp(v float64) *float64 { return &v }
func bp(v bool) *bool       { return &v }
func lte(rsrp, sinr int) *proto.CellStats {
	return &proto.CellStats{RAT: "lte", RSRP: ip(rsrp), SINR: ip(sinr)}
}

func TestQualityTable(t *testing.T) {
	cases := []struct {
		name string
		c    *proto.CellStats
		want int
	}{
		{"nil", nil, -1},
		{"empty", &proto.CellStats{}, -1},
		{"lte excellent", lte(-75, 25), 100},
		{"lte floor", lte(-125, -10), 0},
		{"lte mid", lte(-100, 8), 49}, // 0.6*50 + 0.4*47.8
		{"lte rsrp only", &proto.CellStats{RSRP: ip(-100)}, 50},
		{"lte rsrq stands in", &proto.CellStats{RSRP: ip(-100), RSRQ: ip(-14)}, 50},
		{"nr only", &proto.CellStats{RAT: "nr", NRRSRP: ip(-95), NRSINR: ip(10)}, 50},
		{"nsa better leg 70%", &proto.CellStats{RSRP: ip(-120), SINR: ip(-3), NRRSRP: ip(-75), NRSINR: ip(25)}, 70},
		{"bars only", &proto.CellStats{Level: ip(3)}, 75},
		{"bars out of range", &proto.CellStats{Level: ip(9)}, -1},
	}
	for _, tc := range cases {
		if got := Quality(tc.c); got != tc.want {
			t.Errorf("%s: Quality = %d, want %d", tc.name, got, tc.want)
		}
	}
	for q, want := range map[int]string{-1: "unknown", 0: "poor", 24: "poor", 25: "fair", 50: "good", 75: "excellent", 100: "excellent"} {
		if got := Label(q); got != want {
			t.Errorf("Label(%d) = %q, want %q", q, got, want)
		}
	}
}

// Old peers send no cell/battery fields; new fields are omitted when unset and
// round-trip when set.
func TestStatsWireCompat(t *testing.T) {
	old := []byte(`{"battery_pct":80,"thermal_state":"none","network_type":"5g","rx_bytes":1,"tx_bytes":2}`)
	st, err := proto.DecodeStats(old)
	if err != nil || st.Cell != nil || st.BatteryTempC != nil || st.Charging != nil || st.ThermalStatus != nil {
		t.Fatalf("old payload: %+v %v", st, err)
	}
	raw, _ := json.Marshal(proto.StatsPayload{BatteryPct: 5})
	for _, k := range []string{"cell", "battery_temp_c", "charging", "thermal_status"} {
		if strings.Contains(string(raw), k) {
			t.Fatalf("unset %s encoded: %s", k, raw)
		}
	}
	in := []byte(`{"battery_pct":50,"rx_bytes":0,"tx_bytes":0,"battery_temp_c":41.5,"charging":true,"thermal_status":3,
		"cell":{"rat":"nr","nr_state":"nsa","rsrp":-98,"sinr":0,"pci":0,"band":"n41","arfcn":520110,"carrier":"T-Mobile","future":1}}`)
	st, err = proto.DecodeStats(in)
	if err != nil || st.Cell == nil || *st.Cell.PCI != 0 || *st.Cell.SINR != 0 || st.Cell.Band != "n41" || *st.BatteryTempC != 41.5 || !*st.Charging || *st.ThermalStatus != 3 {
		t.Fatalf("new payload: %+v %v", st, err)
	}
}

func hasAdvice(ps PhoneStatus, sub string) bool {
	for _, a := range ps.Advice {
		if strings.Contains(a, sub) {
			return true
		}
	}
	return false
}

func TestAdviceRules(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	type obs struct {
		at time.Duration
		st proto.StatsPayload
	}
	cases := []struct {
		name    string
		obs     []obs
		want    []string
		notWant []string
	}{
		{"sinr drop", []obs{
			{0, proto.StatsPayload{Cell: lte(-90, 18)}},
			{60 * time.Second, proto.StatsPayload{Cell: lte(-92, 15)}},
			{120 * time.Second, proto.StatsPayload{Cell: lte(-93, 6)}},
		}, []string{"Pixel SINR fell 12 dB in 2 min"}, []string{"poor"}},
		{"old drop outside window ignored", []obs{
			{0, proto.StatsPayload{Cell: lte(-90, 20)}},
			{5 * time.Minute, proto.StatsPayload{Cell: lte(-90, 5)}},
		}, nil, []string{"fell"}},
		{"poor signal", []obs{{0, proto.StatsPayload{Cell: lte(-118, -2)}}}, []string{"signal is poor (RSRP -118 dBm, SINR -2 dB)", "window"}, nil},
		{"hot while charging", []obs{{0, proto.StatsPayload{BatteryTempC: fp(41), Charging: bp(true)}}}, []string{"battery 41°C while charging", "80% limit"}, nil},
		{"warm on battery", []obs{{0, proto.StatsPayload{BatteryTempC: fp(41), Charging: bp(false), BatteryPct: 60}}}, []string{"warm"}, []string{"while charging"}},
		{"too hot", []obs{{0, proto.StatsPayload{BatteryTempC: fp(46), Charging: bp(true)}}}, []string{"too hot while charging"}, nil},
		{"throttling", []obs{{0, proto.StatsPayload{ThermalStatus: ip(3)}}}, []string{"thermal throttling (severe)"}, nil},
		{"low battery unplugged", []obs{{0, proto.StatsPayload{BatteryPct: 15, Charging: bp(false)}}}, []string{"on battery at 15%"}, nil},
		{"no location", []obs{{0, proto.StatsPayload{Cell: &proto.CellStats{RSRP: ip(-85), SINR: ip(15), Note: "no_location_permission"}}}}, []string{"Location"}, nil},
		{"all good", []obs{{0, proto.StatsPayload{Cell: lte(-80, 22), BatteryTempC: fp(33), Charging: bp(true), ThermalStatus: ip(0), BatteryPct: 80}}}, nil, []string{""}},
	}
	for _, tc := range cases {
		tr := NewTracker()
		var now time.Time
		for _, o := range tc.obs {
			now = t0.Add(o.at)
			tr.Observe("p1", "Pixel", o.st, now)
		}
		st, _ := tr.Status(now)
		ps := st["p1"]
		for _, w := range tc.want {
			if !hasAdvice(ps, w) {
				t.Errorf("%s: missing advice %q in %q", tc.name, w, ps.Advice)
			}
		}
		for _, w := range tc.notWant {
			if w == "" && len(ps.Advice) > 0 || w != "" && hasAdvice(ps, w) {
				t.Errorf("%s: unexpected advice %q in %q", tc.name, w, ps.Advice)
			}
		}
	}
}

func TestSameCellAdvice(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cell := func(pci, arfcn int, carrier string) *proto.CellStats {
		c := lte(-90, 10)
		c.PCI, c.ARFCN, c.Band, c.Carrier = ip(pci), arfcn, "n41", carrier
		return c
	}
	cases := []struct {
		name string
		a, b *proto.CellStats
		age  time.Duration
		want bool
	}{
		{"same pci+arfcn", cell(312, 520110, "T-Mobile"), cell(312, 520110, "T-Mobile"), 0, true},
		{"different pci", cell(312, 520110, "T-Mobile"), cell(313, 520110, "T-Mobile"), 0, false},
		{"same pci other channel", cell(312, 520110, "T-Mobile"), cell(312, 2300, "T-Mobile"), 0, false},
		{"other carrier", cell(312, 520110, "T-Mobile"), cell(312, 520110, "Verizon"), 0, false},
		{"no identity", lte(-90, 10), lte(-90, 10), 0, false},
		{"stale peer", cell(312, 520110, "T-Mobile"), cell(312, 520110, "T-Mobile"), 150 * time.Second, false},
	}
	for _, tc := range cases {
		tr := NewTracker()
		tr.Observe("a", "Pixel", proto.StatsPayload{Cell: tc.a}, now.Add(-tc.age))
		tr.Observe("b", "Galaxy", proto.StatsPayload{Cell: tc.b}, now)
		st, _ := tr.Status(now)
		got := hasAdvice(st["b"], "same cell")
		if got != tc.want {
			t.Errorf("%s: same-cell advice = %v, want %v (%q)", tc.name, got, tc.want, st["b"].Advice)
		}
		if got && (!hasAdvice(st["a"], "Pixel and Galaxy are on the same cell (PCI 312 n41)")) {
			t.Errorf("%s: advice not on both phones: %q", tc.name, st["a"].Advice)
		}
	}
}

func TestWarningsAndRank(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	tr := NewTracker()
	tr.Observe("p", "Pixel", proto.StatsPayload{BatteryTempC: fp(42), Charging: bp(true), ThermalStatus: ip(4), Cell: lte(-124, -5)}, now)
	tr.Observe("g", "Galaxy", proto.StatsPayload{BatteryTempC: fp(30), Charging: bp(false), Cell: lte(-85, 18)}, now)
	_, warns := tr.Status(now)
	got := map[string]string{}
	for _, w := range warns {
		got[w.ID] = w.Level
	}
	want := map[string]string{"signal.heat.p": "warn", "signal.thermal.p": "crit", "signal.poor.p": "warn"}
	if len(got) != len(want) {
		t.Fatalf("warnings = %v, want %v", got, want)
	}
	for id, lvl := range want {
		if got[id] != lvl {
			t.Errorf("warning %s = %q, want %q", id, got[id], lvl)
		}
	}
	r := tr.Rank("p", now)
	if !r.Known || r.Quality != 0 || !r.Hot || !r.Charging || r.TempC != 42 {
		t.Errorf("rank p = %+v", r)
	}
	if r := tr.Rank("g", now); !r.Known || r.Quality < 80 || r.Hot || r.Charging {
		t.Errorf("rank g = %+v", r)
	}
	if r := tr.Rank("g", now.Add(4*time.Minute)); r.Known {
		t.Errorf("stale rank still known: %+v", r)
	}
	// Stale phones are pruned from status (and so their warnings clear).
	st, warns := tr.Status(now.Add(4 * time.Minute))
	if len(st) != 0 || len(warns) != 0 {
		t.Errorf("stale phones kept: %v %v", st, warns)
	}
}

func TestTrendAndHistoryCap(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	tr := NewTracker()
	tr.Observe("p", "", proto.StatsPayload{Cell: lte(-115, 0)}, t0)
	tr.Observe("p", "", proto.StatsPayload{Cell: lte(-114, 0)}, t0.Add(30*time.Second))
	tr.Observe("p", "", proto.StatsPayload{Cell: lte(-85, 18)}, t0.Add(2*time.Minute))
	st, _ := tr.Status(t0.Add(2 * time.Minute))
	if ps := st["p"]; ps.Trend != "rising" || len(ps.History) != 3 || ps.QualityLabel != "excellent" && ps.QualityLabel != "good" {
		t.Fatalf("status = %+v", ps)
	}
	for i := range 200 {
		tr.Observe("p", "", proto.StatsPayload{Cell: lte(-90, 10)}, t0.Add(time.Duration(i)*time.Second))
	}
	if st, _ := tr.Status(t0.Add(200 * time.Second)); len(st["p"].History) > historyMax {
		t.Fatalf("history not capped: %d", len(st["p"].History))
	}
}
