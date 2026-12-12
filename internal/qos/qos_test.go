package qos

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/health"
)

// link simulates a cellular link: traffic above its capacity queues and the RTT climbs.
type link struct {
	capDown, capUp float64 // kbit/s
	base           time.Duration
}

func (l link) sample(at time.Time, demandDown, demandUp, rateDown, rateUp float64) Sample {
	d := min(demandDown, rateDown, l.capDown)
	u := min(demandUp, rateUp, l.capUp)
	rtt := l.base
	// Bloat: the shaper lets more through than the link carries, so the excess queues.
	if min(demandDown, rateDown) > l.capDown*0.97 || min(demandUp, rateUp) > l.capUp*0.97 {
		rtt += 250 * time.Millisecond
	}
	return Sample{At: at, DownKbit: d, UpKbit: u, RTT: rtt, Reflector: "r1"}
}

func run(c *Controller, l link, ticks int, demandDown, demandUp float64, t0 time.Time) (bloatTicks int, at time.Time) {
	at = t0
	for range ticks {
		at = at.Add(time.Second)
		d, u := c.Rates()
		s := l.sample(at, demandDown, demandUp, float64(d), float64(u))
		if s.RTT > l.base {
			bloatTicks++
		}
		c.Step(s)
	}
	return bloatTicks, at
}

func TestControllerBufferbloatCutsRate(t *testing.T) {
	c := NewController(Params{})
	l := link{capDown: 80000, capUp: 10000, base: 50 * time.Millisecond}
	t0 := time.Unix(1000, 0)
	// A few quiet samples learn the baseline.
	_, at := run(c, l, 3, 0, 0, t0)
	// Big download: starts bloated at the 300 Mbit ceiling.
	_, at = run(c, l, 3, 1e6, 0, at)
	if d, _ := c.Rates(); d >= 300000 || d > 80000 {
		t.Fatalf("download rate after bloat = %d kbit, want cut to <= link capacity", d)
	}
	// Over a minute it settles around capacity with little bloat.
	bloat, _ := run(c, l, 60, 1e6, 0, at)
	d, _ := c.Rates()
	if d < 50000 || d > 88000 {
		t.Fatalf("download rate = %d kbit, want ~capacity 80000", d)
	}
	if bloat > 20 {
		t.Fatalf("bloated %d of 60 ticks, want the controller to keep queues short", bloat)
	}
	if _, u := c.Rates(); u != 60000 {
		t.Fatalf("upload rate = %d, want untouched ceiling (only download was loaded)", u)
	}
}

func TestControllerIdleHoldsRate(t *testing.T) {
	c := NewController(Params{})
	l := link{capDown: 80000, capUp: 10000, base: 40 * time.Millisecond}
	_, at := run(c, l, 3, 0, 0, time.Unix(0, 0))
	_, at = run(c, l, 6, 1e6, 0, at) // cut once
	before, beforeU := c.Rates()
	run(c, l, 120, 200, 50, at) // idle: a few kbit/s
	if d, u := c.Rates(); d != before || u != beforeU {
		t.Fatalf("idle changed rates %d/%d -> %d/%d", before, beforeU, d, u)
	}
	if c.State() != StateIdle {
		t.Fatalf("state = %q, want idle", c.State())
	}
}

func TestControllerLoadWithoutBloatRampsToMax(t *testing.T) {
	c := NewController(Params{MaxDownKbit: 100000, MaxUpKbit: 20000})
	c.down, c.up = 10000, 5000 // as if earlier cut hard
	l := link{capDown: 1e9, capUp: 1e9, base: 30 * time.Millisecond}
	run(c, l, 200, 1e9, 1e9, time.Unix(0, 0))
	if d, u := c.Rates(); d != 100000 || u != 20000 {
		t.Fatalf("rates = %d/%d, want ceilings 100000/20000", d, u)
	}
	if c.State() != StateSteady {
		t.Fatalf("state = %q, want steady at ceiling", c.State())
	}
}

func TestControllerFloors(t *testing.T) {
	c := NewController(Params{})
	at := time.Unix(0, 0)
	c.Step(Sample{At: at, DownKbit: 0, RTT: 30 * time.Millisecond, Reflector: "r"})
	// Learn a 100 Mbit peak, then the link collapses with heavy bloat.
	at = at.Add(time.Second)
	c.Step(Sample{At: at, DownKbit: 100000, RTT: 30 * time.Millisecond, Reflector: "r"})
	for range 50 {
		at = at.Add(time.Second)
		c.Step(Sample{At: at, DownKbit: 900, UpKbit: 10, RTT: 900 * time.Millisecond, Reflector: "r"})
	}
	if d, _ := c.Rates(); d < 25000 {
		t.Fatalf("download = %d kbit, want >= 25%% of learned 100 Mbit peak", d)
	}
	c2 := NewController(Params{})
	c2.Step(Sample{At: at, RTT: 30 * time.Millisecond, Reflector: "r"}) // baseline
	for range 50 {
		at = at.Add(time.Second)
		c2.Step(Sample{At: at, DownKbit: 300, UpKbit: 300, RTT: 900 * time.Millisecond, Reflector: "r"})
	}
	if d, u := c2.Rates(); d != 500 || u != 500 {
		t.Fatalf("rates = %d/%d, want the 500 kbit default absolute floor", d, u)
	}
	// min_mbit stays an explicit floor.
	c3 := NewController(Params{MinKbit: 5000})
	c3.Step(Sample{At: at, RTT: 30 * time.Millisecond, Reflector: "r"}) // baseline
	for range 50 {
		at = at.Add(time.Second)
		c3.Step(Sample{At: at, DownKbit: 3000, UpKbit: 3000, RTT: 900 * time.Millisecond, Reflector: "r"})
	}
	if d, u := c3.Rates(); d != 5000 || u != 5000 {
		t.Fatalf("rates = %d/%d, want the explicit 5000 kbit floor", d, u)
	}
}

// A slow uplink (4.7 Mbit/s, below the old fixed 5 Mbit/s floor) must still be
// shaped below its capacity so the queue builds in CAKE, not in the phone.
func TestControllerSlowUplinkSettlesBelowCapacity(t *testing.T) {
	c := NewController(Params{})
	l := link{capDown: 80000, capUp: 4700, base: 50 * time.Millisecond}
	_, at := run(c, l, 3, 0, 0, time.Unix(0, 0))
	_, at = run(c, l, 20, 0, 1e6, at) // big upload: cut from the ceiling
	bloat, below, lowest := 0, 0, 1<<30
	for range 60 {
		b, next := run(c, l, 1, 0, 1e6, at)
		at, bloat = next, bloat+b
		_, u := c.Rates()
		lowest = min(lowest, u)
		if u < 4700 {
			below++
		}
	}
	// It saws around capacity (probe up, cut on bloat) but mostly sits below it.
	if below < 45 {
		t.Fatalf("upload rate below the 4700 kbit capacity in %d of 60 ticks, want most", below)
	}
	if _, fu := c.Floors(); lowest < int(fu) || fu > 1200 {
		t.Fatalf("lowest rate %d kbit, floor %.0f: want >= 25%% of the 4700 kbit peak", lowest, fu)
	}
	if bloat > 20 {
		t.Fatalf("bloated %d of 60 ticks, want the controller to keep queues short", bloat)
	}
}

func TestControllerNoCutForForeignBloat(t *testing.T) {
	c := NewController(Params{})
	at := time.Unix(0, 0)
	c.Step(Sample{At: at, DownKbit: 50000, RTT: 30 * time.Millisecond, Reflector: "r"})
	for range 10 {
		at = at.Add(time.Second)
		c.Step(Sample{At: at, DownKbit: 100, RTT: 400 * time.Millisecond, Reflector: "r"})
	}
	if d, _ := c.Rates(); d != 300000 {
		t.Fatalf("download = %d, want held at ceiling (bloat not caused by our load)", d)
	}
	if c.State() != StateHold {
		t.Fatalf("state = %q, want hold", c.State())
	}
}

// fakeRunner records commands and fails those matching failOn.
type fakeRunner struct {
	mu     sync.Mutex
	cmds   []string
	failOn map[string]string // substring -> error message
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := name + " " + strings.Join(args, " ")
	f.cmds = append(f.cmds, line)
	for sub, msg := range f.failOn {
		if strings.Contains(line, sub) {
			return msg, errors.New(line + ": " + msg)
		}
	}
	return "", nil
}

func (f *fakeRunner) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cmds
	f.cmds = nil
	return c
}

var (
	wantStale = []string{
		"tc filter del dev tetherx0 parent ffff: pref 29816",
		"tc qdisc del dev tetherx0 root handle 7478:",
		"ip link del dev ifb-tx0",
	}
	wantInstall = []string{
		"ip link add name ifb-tx0 type ifb",
		"ip link set dev ifb-tx0 up",
		"tc qdisc replace dev ifb-tx0 root handle 7478: cake bandwidth 300000kbit diffserv4 dual-dsthost nat wash ingress rtt 100ms",
		"tc qdisc replace dev tetherx0 root handle 7478: cake bandwidth 60000kbit diffserv4 dual-srchost nat rtt 100ms",
		"tc qdisc add dev tetherx0 handle ffff: ingress",
		"tc filter replace dev tetherx0 parent ffff: protocol all pref 29816 handle 1 matchall action mirred egress redirect dev ifb-tx0",
	}
	wantTeardown = []string{
		"tc filter del dev tetherx0 parent ffff: pref 29816",
		"tc qdisc del dev tetherx0 handle ffff: ingress",
		"tc qdisc del dev tetherx0 root handle 7478:",
		"ip link del dev ifb-tx0",
	}
)

func TestShaperSetupAndTeardownSequence(t *testing.T) {
	f := &fakeRunner{}
	s := &Shaper{R: f, Dev: "tetherx0"}
	if err := s.Setup(context.Background(), 300000, 60000); err != nil {
		t.Fatal(err)
	}
	if got, want := f.take(), append(append([]string{}, wantStale...), wantInstall...); !reflect.DeepEqual(got, want) {
		t.Fatalf("setup:\n got %q\nwant %q", got, want)
	}
	if err := s.SetRates(context.Background(), 72000, 60000); err != nil {
		t.Fatal(err)
	}
	if got, want := f.take(), []string{"tc qdisc change dev ifb-tx0 root handle 7478: cake bandwidth 72000kbit"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("set rates:\n got %q\nwant %q", got, want)
	}
	if err := s.SetRates(context.Background(), 72000, 60000); err != nil || len(f.take()) != 0 {
		t.Fatalf("unchanged rates should run nothing (err %v)", err)
	}
	if err := s.Teardown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.take(); !reflect.DeepEqual(got, wantTeardown) {
		t.Fatalf("teardown:\n got %q\nwant %q", got, wantTeardown)
	}
}

func TestShaperSharedIngressKept(t *testing.T) {
	f := &fakeRunner{failOn: map[string]string{"handle ffff: ingress": "Error: Exclusivity flag on, cannot modify. File exists"}}
	s := &Shaper{R: f, Dev: "tetherx0"}
	if err := s.Setup(context.Background(), 1000, 1000); err != nil {
		t.Fatal(err)
	}
	f.take()
	f.failOn = nil
	if err := s.Teardown(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.take() {
		if strings.Contains(c, "ffff: ingress") {
			t.Fatalf("deleted an ingress qdisc it did not create: %q", c)
		}
	}
}

func TestShaperTeardownIgnoresAlreadyGone(t *testing.T) {
	f := &fakeRunner{failOn: map[string]string{
		"filter del": "Error: Cannot find specified filter chain.",
		"qdisc del":  "Error: Cannot delete qdisc with handle of zero.",
		"link del":   "Cannot find device \"ifb-tx0\"",
	}}
	s := &Shaper{R: f, Dev: "tetherx0"}
	if err := s.Teardown(context.Background()); err != nil {
		t.Fatalf("teardown of nothing = %v, want nil", err)
	}
}

func TestServiceFailOpen(t *testing.T) {
	health.Clear(WarningID)
	defer health.Clear(WarningID)
	f := &fakeRunner{failOn: map[string]string{"dev tetherx0 root handle 7478: cake": "Error: Specified qdisc kind is unknown."}}
	svc := NewService(Options{Runner: f})
	svc.SetDevice(context.Background(), "tetherx0")
	if err := svc.SetMode(context.Background(), "auto"); err != nil {
		t.Fatal(err)
	}
	st := svc.Status()
	if st.State != StateError || st.Error == "" || st.DownKbit != 0 {
		t.Fatalf("status = %+v, want error state, no rates", st)
	}
	cmds := f.take()
	// After the failing step everything installed so far is removed again.
	tail := cmds[len(cmds)-3:]
	if !reflect.DeepEqual(tail, wantStale) {
		t.Fatalf("after failure got %q, want teardown %q", tail, wantStale)
	}
	found := false
	for _, w := range health.List() {
		found = found || w.ID == WarningID
	}
	if !found {
		t.Fatal("no health warning raised")
	}
	// Ticks do not retry before the back-off and run no tc commands.
	svc.Tick(context.Background(), time.Now(), 1, 1, 50*time.Millisecond, "r")
	if c := f.take(); len(c) != 0 {
		t.Fatalf("tick in error state ran %q", c)
	}
	// Off clears the warning.
	if err := svc.SetMode(context.Background(), "off"); err != nil {
		t.Fatal(err)
	}
	for _, w := range health.List() {
		if w.ID == WarningID {
			t.Fatal("warning kept after off")
		}
	}
}

func TestServiceRateChangeFailureFailsOpen(t *testing.T) {
	health.Clear(WarningID)
	defer health.Clear(WarningID)
	f := &fakeRunner{}
	svc := NewService(Options{Runner: f})
	svc.SetDevice(context.Background(), "tetherx0")
	if err := svc.SetMode(context.Background(), "on"); err != nil {
		t.Fatal(err)
	}
	if st := svc.Status(); st.State != StateLearning || st.DownKbit != 300000 {
		t.Fatalf("status after on = %+v", st)
	}
	f.take()
	f.failOn = map[string]string{"qdisc change": "Error: device gone"}
	at := time.Unix(100, 0)
	var rx uint64
	for i := range 6 {
		at = at.Add(time.Second)
		rx += 100e6 / 8 // 100 Mbit/s
		rtt := 40 * time.Millisecond
		if i > 1 {
			rtt = 400 * time.Millisecond
		}
		svc.Tick(context.Background(), at, rx, 0, rtt, "r")
	}
	st := svc.Status()
	if st.State != StateError {
		t.Fatalf("state = %q, want error after tc change failed", st.State)
	}
	cmds := f.take()
	if last := cmds[len(cmds)-1]; last != "ip link del dev ifb-tx0" {
		t.Fatalf("last command %q, want shaping removed", last)
	}
}

// Changed limits apply to running shaping at once (no restart), and to a controller
// kept across off/on.
func TestServiceSetParamsAppliesLive(t *testing.T) {
	health.Clear(WarningID)
	defer health.Clear(WarningID)
	f := &fakeRunner{}
	svc := NewService(Options{Runner: f})
	svc.SetDevice(context.Background(), "tetherx0")
	if err := svc.SetMode(context.Background(), "auto"); err != nil {
		t.Fatal(err)
	}
	if st := svc.Status(); st.DownKbit != 300000 || st.UpKbit != 60000 {
		t.Fatalf("status after on = %+v", st)
	}
	f.take()

	// Lower ceilings: current rates are clamped and tc changes them in place.
	svc.SetParams(Params{MaxDownKbit: 100000, MaxUpKbit: 20000, DelayThreshold: 50 * time.Millisecond})
	want := []string{
		"tc qdisc change dev ifb-tx0 root handle 7478: cake bandwidth 100000kbit",
		"tc qdisc change dev tetherx0 root handle 7478: cake bandwidth 20000kbit",
	}
	if got := f.take(); !reflect.DeepEqual(got, want) {
		t.Fatalf("set params ran\n %q\nwant %q", got, want)
	}
	if st := svc.Status(); st.DownKbit != 100000 || st.UpKbit != 20000 || st.State == StateError {
		t.Fatalf("status after set params = %+v", st)
	}
	if d := svc.ctrl.Params().DelayThreshold; d != 50*time.Millisecond {
		t.Fatalf("delay threshold = %v, want 50ms", d)
	}
	// Re-applying the mode (as saveConfig does) keeps the new rates.
	if err := svc.SetMode(context.Background(), "auto"); err != nil {
		t.Fatal(err)
	}
	if st := svc.Status(); st.DownKbit != 100000 || st.UpKbit != 20000 {
		t.Fatalf("status after re-set mode = %+v", st)
	}
	// Same params again: nothing to do.
	svc.SetParams(Params{MaxDownKbit: 100000, MaxUpKbit: 20000, DelayThreshold: 50 * time.Millisecond})
	if got := f.take(); len(got) != 0 {
		t.Fatalf("unchanged params ran %q", got)
	}
	// A higher floor raises a rate below it.
	svc.SetParams(Params{MinKbit: 25000, MaxDownKbit: 100000, MaxUpKbit: 40000})
	if got, want := f.take(), []string{"tc qdisc change dev tetherx0 root handle 7478: cake bandwidth 25000kbit"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("raised floor ran\n %q\nwant %q", got, want)
	}
	if st := svc.Status(); st.DownKbit != 100000 || st.UpKbit != 25000 {
		t.Fatalf("status after raised floor = %+v", st)
	}

	// While off, a change still reaches the kept controller: on installs the new limits.
	if err := svc.SetMode(context.Background(), "off"); err != nil {
		t.Fatal(err)
	}
	svc.SetParams(Params{MaxDownKbit: 50000, MaxUpKbit: 10000})
	f.take()
	if err := svc.SetMode(context.Background(), "auto"); err != nil {
		t.Fatal(err)
	}
	if st := svc.Status(); st.DownKbit != 50000 || st.UpKbit != 10000 {
		t.Fatalf("status after off/on = %+v", st)
	}
	for _, c := range f.take() {
		if strings.Contains(c, "cake bandwidth") && !strings.Contains(c, "bandwidth 50000kbit") && !strings.Contains(c, "bandwidth 10000kbit") {
			t.Fatalf("install used stale rate: %q", c)
		}
	}
}

// A tc failure while applying new params fails open like any rate change.
func TestServiceSetParamsFailureFailsOpen(t *testing.T) {
	health.Clear(WarningID)
	defer health.Clear(WarningID)
	f := &fakeRunner{}
	svc := NewService(Options{Runner: f})
	svc.SetDevice(context.Background(), "tetherx0")
	if err := svc.SetMode(context.Background(), "auto"); err != nil {
		t.Fatal(err)
	}
	f.take()
	f.failOn = map[string]string{"qdisc change": "Error: device gone"}
	svc.SetParams(Params{MaxDownKbit: 100000})
	if st := svc.Status(); st.State != StateError || st.DownKbit != 0 {
		t.Fatalf("status = %+v, want error state, no rates", st)
	}
	cmds := f.take()
	if last := cmds[len(cmds)-1]; last != "ip link del dev ifb-tx0" {
		t.Fatalf("last command %q, want shaping removed", last)
	}
}

func TestServiceOffTearsDownAndUnavailableWithoutTUN(t *testing.T) {
	f := &fakeRunner{}
	svc := NewService(Options{Runner: f})
	if err := svc.SetMode(context.Background(), "auto"); err != nil {
		t.Fatal(err)
	}
	if st := svc.Status(); st.State != StateUnavailable || len(f.take()) != 0 {
		t.Fatalf("without a TUN: %+v", st)
	}
	svc.SetDevice(context.Background(), "tetherx0")
	f.take()
	if err := svc.SetMode(context.Background(), "off"); err != nil {
		t.Fatal(err)
	}
	if got := f.take(); !reflect.DeepEqual(got, wantTeardown) {
		t.Fatalf("off ran %q, want %q", got, wantTeardown)
	}
	if _, err := ParseMode("turbo"); err == nil {
		t.Fatal("bad mode accepted")
	}
}

// A burst far above the ceiling (buffer fill) must not raise the floor to the
// ceiling: with a 10 Mbit/s uplink the shaper has to be able to cut below 60.
func TestControllerBurstDoesNotPinFloorAtCeiling(t *testing.T) {
	c := NewController(Params{MaxDownKbit: 300000, MaxUpKbit: 60000})
	now := time.Unix(1000, 0)
	// burst: 270 Mbit/s "upload" into the daemon for one tick
	c.Step(Sample{At: now, UpKbit: 270000, RTT: 50 * time.Millisecond, Reflector: "r"})
	if _, fu := c.Floors(); fu > 30000 {
		t.Fatalf("up floor %v kbit pinned near the ceiling after a burst", fu)
	}
	// sustained 10 Mbit/s with bloat: the up rate must come down well below 60
	for i := 1; i <= 20; i++ {
		c.Step(Sample{At: now.Add(time.Duration(i) * time.Second), UpKbit: 10000, RTT: 600 * time.Millisecond, Reflector: "r"})
	}
	if _, u := c.Rates(); u > 30000 {
		t.Fatalf("up rate %d kbit never cut under sustained bloat on a 10 Mbit/s uplink", u)
	}
}

func TestShaperUploadOnlyInstallsEgressOnly(t *testing.T) {
	r := &fakeRunnerUO{}
	s := &Shaper{R: r, Dev: "tetherx0", UploadOnly: true}
	if err := s.Setup(context.Background(), 300000, 60000); err != nil {
		t.Fatal(err)
	}
	for _, c := range r.cmds {
		if strings.Contains(c, " del ") {
			continue // stale-state cleanup of a previous run is expected
		}
		if strings.Contains(c, IFBName) || strings.Contains(c, "ingress") || strings.Contains(c, "mirred") {
			t.Fatalf("upload-only setup touched download path: %q", c)
		}
	}
	r.cmds = nil
	if err := s.SetRates(context.Background(), 1000, 5000); err != nil {
		t.Fatal(err)
	}
	if len(r.cmds) != 1 || !strings.Contains(r.cmds[0], "tetherx0") {
		t.Fatalf("SetRates cmds = %q", r.cmds)
	}
}

func TestControllerUploadOnlyNeverCutsDownload(t *testing.T) {
	c := NewController(Params{MaxDownKbit: 300000, MaxUpKbit: 60000, UploadOnly: true})
	now := time.Unix(1000, 0)
	c.Step(Sample{At: now, DownKbit: 12000, UpKbit: 3000, RTT: 50 * time.Millisecond, Reflector: "r"})
	for i := 1; i <= 20; i++ {
		c.Step(Sample{At: now.Add(time.Duration(i) * time.Second), DownKbit: 12000, UpKbit: 3000, RTT: 600 * time.Millisecond, Reflector: "r"})
	}
	if d, u := c.Rates(); d != 300000 || u >= 60000 {
		t.Fatalf("rates down=%d up=%d: want download untouched, upload cut", d, u)
	}
}

type fakeRunnerUO struct{ cmds []string }

func (f *fakeRunnerUO) Run(_ context.Context, name string, args ...string) (string, error) {
	f.cmds = append(f.cmds, name+" "+strings.Join(args, " "))
	if strings.Contains(strings.Join(args, " "), " del ") || (len(args) > 1 && args[1] == "del") {
		return "", errors.New("Cannot find device")
	}
	return "", nil
}

func TestControllerDownloadACKsDoNotCutUpload(t *testing.T) {
	c := NewController(Params{MaxDownKbit: 300000, MaxUpKbit: 60000, UploadOnly: true})
	now := time.Unix(1000, 0)
	c.Step(Sample{At: now, DownKbit: 85000, UpKbit: 2200, RTT: 48 * time.Millisecond, Reflector: "r"})
	for i := 1; i <= 30; i++ {
		c.Step(Sample{At: now.Add(time.Duration(i) * time.Second), DownKbit: 85000, UpKbit: 2200, RTT: 130 * time.Millisecond, Reflector: "r"})
	}
	if _, u := c.Rates(); u < 30000 {
		t.Fatalf("upload limit %d kbit: a download's ACK stream must not drive upload cuts", u)
	}
}
