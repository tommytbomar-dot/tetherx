package failover

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakeADB struct {
	devices []string
	outputs map[string]string // cmd -> output
	errs    map[string]error
	cmds    []string
	onCmd   func(cmd string)
}

func (a *fakeADB) Devices(context.Context) ([]string, error) { return a.devices, nil }
func (a *fakeADB) Shell(_ context.Context, serial, cmd string) (string, error) {
	a.cmds = append(a.cmds, serial+": "+cmd)
	if a.onCmd != nil {
		a.onCmd(cmd)
	}
	return a.outputs[cmd], a.errs[cmd]
}

func noSleep(context.Context, time.Duration) error { return nil }

func TestUSBTetherSequence(t *testing.T) {
	routes := []Route{{Iface: "tetherx0", Metric: 0}}
	adb := &fakeADB{devices: []string{"R5CX123"}, outputs: map[string]string{"svc usb getFunctions": "mtp\n"},
		errs: map[string]error{"svc usb setFunctions rndis": errors.New("EOF")}} // adb drops on re-enumeration
	polls := 0
	u := &USBTether{ADB: adb, Skip: []string{"tetherx0"}, Sleep: noSleep, Poll: time.Second, Wait: 10 * time.Second,
		Routes: func() ([]Route, error) {
			polls++
			if polls == 3 { // NM finishes DHCP on the new gadget interface
				routes = append(routes, Route{Iface: "enx0a1b2c3d4e5f", Metric: 100})
			}
			return routes, nil
		}}
	iface, err := u.Up(context.Background())
	if err != nil || iface != "enx0a1b2c3d4e5f" {
		t.Fatalf("Up = %q, %v", iface, err)
	}
	if err := u.Down(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"R5CX123: svc usb getFunctions",
		"R5CX123: svc usb setFunctions rndis",
		"R5CX123: svc usb setFunctions mtp",
	}
	if !reflect.DeepEqual(adb.cmds, want) {
		t.Fatalf("cmds:\n%v\nwant\n%v", adb.cmds, want)
	}
	// Down is idempotent.
	_ = u.Down(context.Background())
	if len(adb.cmds) != 3 {
		t.Fatal("second Down must not run commands")
	}
}

func TestUSBTetherNCMAndGetpropFallback(t *testing.T) {
	adb := &fakeADB{devices: []string{"a", "b"},
		outputs: map[string]string{"svc usb getFunctions": "Error: unknown command\n", "getprop sys.usb.config": "mtp,adb\n"}}
	u := &USBTether{ADB: adb, Serial: "b", Function: "ncm", Sleep: noSleep,
		Routes: func() ([]Route, error) { return []Route{{Iface: "usb0"}}, nil }}
	if _, err := u.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = u.Down(context.Background())
	want := []string{"b: svc usb getFunctions", "b: getprop sys.usb.config", "b: svc usb setFunctions ncm", "b: svc usb setFunctions mtp"}
	if !reflect.DeepEqual(adb.cmds, want) {
		t.Fatalf("cmds %v", adb.cmds)
	}
}

func TestUSBTetherAlreadyTetheringLeavesModeAlone(t *testing.T) {
	adb := &fakeADB{devices: []string{"a"}, outputs: map[string]string{"svc usb getFunctions": "rndis"}}
	u := &USBTether{ADB: adb, Sleep: noSleep, Routes: func() ([]Route, error) { return []Route{{Iface: "usb0"}}, nil }}
	if _, err := u.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = u.Down(context.Background())
	if len(adb.cmds) != 1 {
		t.Fatalf("must only read functions: %v", adb.cmds)
	}
}

func TestUSBTetherNoRouteTimesOutAndRestores(t *testing.T) {
	adb := &fakeADB{devices: []string{"a"}, outputs: map[string]string{"svc usb getFunctions": ""}}
	u := &USBTether{ADB: adb, Sleep: noSleep, Wait: 3 * time.Second, Poll: time.Second,
		Routes: func() ([]Route, error) { return []Route{{Iface: "wlp0s20f3"}}, nil }} // not a usb iface
	if _, err := u.Up(context.Background()); err == nil || !strings.Contains(err.Error(), "no usb0/enx*") {
		t.Fatalf("want timeout error, got %v", err)
	}
	_ = u.Down(context.Background())
	// getFunctions empty -> getprop empty -> assume "mtp"
	last := adb.cmds[len(adb.cmds)-1]
	if last != "a: svc usb setFunctions mtp" {
		t.Fatalf("restore cmd %q (all %v)", last, adb.cmds)
	}
}

func TestUSBTetherNoPhoneAndBadFunction(t *testing.T) {
	u := &USBTether{ADB: &fakeADB{}, Routes: func() ([]Route, error) { return nil, nil }}
	if _, err := u.Plan(context.Background()); err == nil {
		t.Fatal("no phone must be unusable")
	}
	u = &USBTether{ADB: &fakeADB{devices: []string{"a"}}, Function: "rndis;reboot", Routes: func() ([]Route, error) { return nil, nil }}
	if _, err := u.Up(context.Background()); err == nil {
		t.Fatal("shell metacharacters must be rejected")
	}
}

func TestParseFunctions(t *testing.T) {
	cases := map[string]string{"mtp,adb": "mtp", "adb": "", "none": "", "ptp": "ptp", "rndis,adb\n": "rndis"}
	for in, want := range cases {
		got, ok := parseFunctions(in)
		if !ok || got != want {
			t.Errorf("parseFunctions(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
	if _, ok := parseFunctions("mtp; rm -rf /"); ok {
		t.Error("garbage accepted")
	}
}

func TestExistingBackend(t *testing.T) {
	e := &Existing{Skip: []string{"tetherx0"}, Routes: func() ([]Route, error) {
		return []Route{{Iface: "tetherx0"}, {Iface: "wlan1", Metric: 600}, {Iface: "eth0", Metric: 100}}, nil
	}}
	if iface, err := e.Up(context.Background()); err != nil || iface != "eth0" {
		t.Fatalf("got %q %v", iface, err)
	}
	e.Routes = func() ([]Route, error) { return []Route{{Iface: "tetherx0"}}, nil }
	if _, err := e.Plan(context.Background()); err == nil {
		t.Fatal("only TetherX route: unusable")
	}
}

type fakeCmd struct {
	out  map[string]string
	err  map[string]error
	runs []string
}

func (c *fakeCmd) Run(_ context.Context, name string, args ...string) (string, error) {
	k := name + " " + strings.Join(args, " ")
	c.runs = append(c.runs, k)
	return c.out[k], c.err[k]
}

const iwDev = `phy#0
	Interface wlp0s20f3
		ifindex 3
		type AP
		ssid LaptopTV
		channel 11 (2462 MHz), width: 20 MHz, center1: 2462 MHz
`

func nmFake(ssidChan string) *fakeCmd {
	return &fakeCmd{out: map[string]string{
		"nmcli -g connection.type,802-11-wireless.ssid connection show id Galaxy": "802-11-wireless\nGalaxy S25\n",
		"iw dev": iwDev,
		"nmcli -t -f SSID,CHAN device wifi list --rescan no": "LaptopTV:11\n" + ssidChan,
		"nmcli -g GENERAL.STATE connection show id Galaxy":   "\n",
		"nmcli -g GENERAL.DEVICES connection show id Galaxy": "wlp0s20f3\n",
	}}
}

func TestNMRefusesOtherChannel(t *testing.T) {
	c := nmFake("Galaxy S25:6\n")
	n := &NMConnection{Conn: "Galaxy", Cmd: c}
	if _, err := n.Up(context.Background()); err == nil || !strings.Contains(err.Error(), "channel 11") {
		t.Fatalf("want channel refusal, got %v", err)
	}
	for _, r := range c.runs {
		if strings.Contains(r, "connection up") {
			t.Fatal("must not activate")
		}
	}
	// Unknown channel (not in scan) also refused by default.
	if _, err := (&NMConnection{Conn: "Galaxy", Cmd: nmFake("")}).Plan(context.Background()); err == nil {
		t.Fatal("unknown channel must be refused")
	}
	// Explicit override allows it.
	if _, err := (&NMConnection{Conn: "Galaxy", Cmd: nmFake("Galaxy S25:6\n"), AllowChannelChange: true}).Plan(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestNMSameChannelUpDown(t *testing.T) {
	c := nmFake("Galaxy S25:11\n")
	n := &NMConnection{Conn: "Galaxy", Cmd: c}
	iface, err := n.Up(context.Background())
	if err != nil || iface != "wlp0s20f3" {
		t.Fatalf("Up %q %v", iface, err)
	}
	if err := n.Down(context.Background()); err != nil {
		t.Fatal(err)
	}
	var acts []string
	for _, r := range c.runs {
		if strings.Contains(r, "connection up") || strings.Contains(r, "connection down") {
			acts = append(acts, r)
		}
	}
	want := []string{"nmcli --wait 30 connection up id Galaxy", "nmcli connection down id Galaxy"}
	if !reflect.DeepEqual(acts, want) {
		t.Fatalf("acts %v", acts)
	}
}

func TestNMAlreadyActiveNotDowned(t *testing.T) {
	c := &fakeCmd{out: map[string]string{
		"nmcli -g connection.type,802-11-wireless.ssid connection show id Wired": "802-3-ethernet\n\n",
		"nmcli -g GENERAL.STATE connection show id Wired":                        "activated\n",
	}}
	n := &NMConnection{Conn: "Wired", Cmd: c}
	if _, err := n.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = n.Down(context.Background())
	for _, r := range c.runs {
		if strings.Contains(r, "connection up") || strings.Contains(r, "connection down") {
			t.Fatalf("already-active connection must be left alone: %v", c.runs)
		}
	}
}

func TestBuildAndValidName(t *testing.T) {
	bs := Build([]string{"usb-tether", "existing", "nm:Galaxy hotspot", "bogus", "nm:"}, Deps{})
	var names []string
	for _, b := range bs {
		names = append(names, b.Name())
	}
	if !reflect.DeepEqual(names, []string{"usb-tether", "existing", "nm:Galaxy hotspot"}) {
		t.Fatalf("names %v", names)
	}
	if ValidName("nm:") || ValidName("wifi") || !ValidName("nm:x") {
		t.Fatal("ValidName")
	}
}

func TestParseProcRouteAndJudge(t *testing.T) {
	const tbl = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
enx1	00000000	012AA8C0	0003	0	0	100	00000000	0	0	0
enx1	002AA8C0	00000000	0001	0	0	100	00FFFFFF	0	0	0
tetherx0	00000000	00000000	0001	0	0	0	00000000	0	0	0
`
	rs, err := parseProcRoute(strings.NewReader(tbl))
	if err != nil || len(rs) != 2 || rs[0] != (Route{Iface: "enx1", Metric: 100}) {
		t.Fatalf("routes %+v %v", rs, err)
	}
	if judge(DefaultProbeURL, 204) != nil || judge(DefaultProbeURL, 200) == nil || judge("https://x/ok", 200) != nil {
		t.Fatal("judge")
	}
}

// exitErr is what the adb client returns when a command ran and exited non-zero.
type exitErr int

func (e exitErr) Error() string   { return "exit status " + string(rune('0'+int(e))) }
func (e exitErr) ExitStatus() int { return int(e) }

// tetherPhone switches its reported USB mode when setFunctions runs.
func tetherPhone(serial, mode string) *fakeADB {
	a := &fakeADB{devices: []string{serial}, outputs: map[string]string{"svc usb getFunctions": mode}, errs: map[string]error{}}
	a.onCmd = func(cmd string) {
		if f, ok := strings.CutPrefix(cmd, "svc usb setFunctions "); ok && a.outputs[cmd] == "" && a.errs[cmd] == nil {
			a.outputs["svc usb getFunctions"] = f + ",adb\n"
		}
	}
	return a
}

func countCmd(cmds []string, cmd string) int {
	n := 0
	for _, c := range cmds {
		if strings.HasSuffix(c, ": "+cmd) {
			n++
		}
	}
	return n
}

func TestUSBTetherReportsUSBCutAndShadow(t *testing.T) {
	routes := []Route{{Iface: "tetherx0", Metric: 0}, {Iface: "enx1", Metric: 100}}
	u := &USBTether{ADB: tetherPhone("R5CX", "mtp\n"), Skip: []string{"tetherx0"}, Sleep: noSleep,
		Routes: func() ([]Route, error) { return routes, nil }}
	if u.DownDropsUSB() != "" {
		t.Fatal("nothing changed yet")
	}
	if _, err := u.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	if u.DownDropsUSB() != "R5CX" || !u.Shadowed() {
		t.Fatalf("drops=%q shadowed=%v", u.DownDropsUSB(), u.Shadowed())
	}
	routes = []Route{{Iface: "enx1", Metric: 100}, {Iface: "wlan0", Metric: 600}} // no TetherX gateway
	if u.Shadowed() {
		t.Fatal("tether interface carries the default route: not shadowed")
	}
	// Phone already tethering before failover: Down changes nothing.
	v := &USBTether{ADB: tetherPhone("R5CX", "rndis,adb\n"), Sleep: noSleep, Routes: func() ([]Route, error) { return routes, nil }}
	if _, err := v.Up(context.Background()); err != nil || v.DownDropsUSB() != "" {
		t.Fatalf("Up %v drops=%q", err, v.DownDropsUSB())
	}
}

// A kept backup brought up again must still restore the user's mode, not rndis.
func TestUSBTetherReUpKeepsOriginalMode(t *testing.T) {
	adb := tetherPhone("R5CX", "mtp,adb\n")
	u := &USBTether{ADB: adb, Sleep: noSleep, Routes: func() ([]Route, error) { return []Route{{Iface: "usb0"}}, nil }}
	for i := 0; i < 2; i++ {
		if _, err := u.Up(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if err := u.Down(context.Background()); err != nil {
		t.Fatal(err)
	}
	if countCmd(adb.cmds, "svc usb setFunctions rndis") != 1 || countCmd(adb.cmds, "svc usb setFunctions mtp") != 1 {
		t.Fatalf("cmds %v", adb.cmds)
	}
	// Kept phone unplugged meanwhile (Android drops the temporary mode): forget it.
	adb = tetherPhone("R5CX", "mtp,adb\n")
	u = &USBTether{ADB: adb, Sleep: noSleep, Wait: time.Second, Poll: time.Second, Routes: func() ([]Route, error) { return []Route{{Iface: "usb0"}}, nil }}
	if _, err := u.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	adb.devices = nil
	if _, err := u.Up(context.Background()); err == nil {
		t.Fatal("no phone: Up must fail")
	}
	n := len(adb.cmds)
	if err := u.Down(context.Background()); err != nil || len(adb.cmds) != n {
		t.Fatalf("unplugged phone: nothing to restore, got %v %v", err, adb.cmds[n:])
	}
}

func TestUSBTetherSvcRefusalFailsFast(t *testing.T) {
	for name, set := range map[string]func(a *fakeADB){
		"exception": func(a *fakeADB) {
			a.outputs["svc usb setFunctions rndis"] = "Exception occurred while executing 'setFunctions':\njava.lang.SecurityException: denied\n"
		},
		"exit status": func(a *fakeADB) { a.errs["svc usb setFunctions rndis"] = exitErr(1) },
	} {
		t.Run(name, func(t *testing.T) {
			adb := tetherPhone("R5CX", "mtp\n")
			set(adb)
			polls := 0
			u := &USBTether{ADB: adb, Sleep: noSleep, Routes: func() ([]Route, error) { polls++; return nil, nil }}
			if _, err := u.Up(context.Background()); err == nil || polls != 0 {
				t.Fatalf("want immediate failure, got %v after %d polls", err, polls)
			}
			n := len(adb.cmds)
			if err := u.Down(context.Background()); err != nil || len(adb.cmds) != n {
				t.Fatalf("mode never changed: Down must not touch USB, got %v", adb.cmds[n:])
			}
		})
	}
}

func TestUSBTetherDownJudgesByMode(t *testing.T) {
	// svc says Error (exit 0): the switch did not happen, retry.
	adb := tetherPhone("R5CX", "mtp\n")
	u := &USBTether{ADB: adb, Sleep: noSleep, Routes: func() ([]Route, error) { return []Route{{Iface: "usb0"}}, nil }}
	if _, err := u.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	adb.outputs["svc usb setFunctions mtp"] = "Error: USB function switch busy\n"
	tries := 0
	prev := adb.onCmd
	adb.onCmd = func(cmd string) {
		if cmd == "svc usb setFunctions mtp" {
			if tries++; tries == 2 {
				delete(adb.outputs, cmd)
			}
		}
		prev(cmd)
	}
	if err := u.Down(context.Background()); err != nil || tries != 2 {
		t.Fatalf("want success on 2nd try, got %v after %d", err, tries)
	}

	// adb drops mid-command (no exit status) but the mode did switch: success,
	// without re-running setFunctions (each run re-enumerates USB again).
	adb = tetherPhone("R5CX", "mtp\n")
	u = &USBTether{ADB: adb, Sleep: noSleep, Routes: func() ([]Route, error) { return []Route{{Iface: "usb0"}}, nil }}
	if _, err := u.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	prev = adb.onCmd
	adb.onCmd = func(cmd string) {
		if cmd == "svc usb setFunctions mtp" {
			adb.outputs["svc usb getFunctions"] = "mtp,adb\n"
			adb.errs[cmd] = errors.New("shell ended without exit status")
			return
		}
		prev(cmd)
	}
	if err := u.Down(context.Background()); err != nil || countCmd(adb.cmds, "svc usb setFunctions mtp") != 1 {
		t.Fatalf("want 1 setFunctions and success, got %v %v", err, adb.cmds)
	}

	// Mode never switches: report failure.
	adb = tetherPhone("R5CX", "mtp\n")
	u = &USBTether{ADB: adb, Sleep: noSleep, Routes: func() ([]Route, error) { return []Route{{Iface: "usb0"}}, nil }}
	if _, err := u.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	adb.errs["svc usb setFunctions mtp"] = exitErr(1)
	if err := u.Down(context.Background()); err == nil {
		t.Fatal("want restore failure")
	}
}
