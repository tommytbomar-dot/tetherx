package envcheck

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/tetherx/tetherx/internal/health"
)

type fake struct {
	files map[string]string
	cmds  map[string]string // "name arg1 arg2" -> output; missing = error
	uid   int
}

func (f fake) env() Env {
	return Env{
		ReadFile: func(p string) ([]byte, error) {
			if v, ok := f.files[p]; ok {
				return []byte(v), nil
			}
			return nil, errors.New("ENOENT")
		},
		ReadDir: func(dir string) ([]string, error) {
			seen := map[string]bool{}
			for p := range f.files {
				if rest, ok := strings.CutPrefix(p, dir+"/"); ok {
					seen[strings.SplitN(rest, "/", 2)[0]] = true
				}
			}
			if len(seen) == 0 {
				return nil, errors.New("ENOENT")
			}
			var out []string
			for k := range seen {
				out = append(out, k)
			}
			sort.Strings(out)
			return out, nil
		},
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			key := strings.Join(append([]string{name}, args...), " ")
			for k, v := range f.cmds {
				if k == key || (strings.HasSuffix(k, "*") && strings.HasPrefix(key, strings.TrimSuffix(k, "*"))) {
					return v, nil
				}
			}
			return "", errors.New("exec: " + key + ": permission denied")
		},
		UID: f.uid,
	}
}

func byName(cs []Check) map[string]Check {
	m := map[string]Check{}
	for _, c := range cs {
		m[c.Name] = c
	}
	return m
}

// machine reproduces the 2026-12-11 laptop: Tetrd running, UFW drop, GNOME
// suspend on battery, TV at -79 dBm.
func machine() fake {
	return fake{
		uid: 1000,
		files: map[string]string{
			"/proc/1856/cmdline":                                         "adb\x00-L\x00tcp:5037\x00fork-server\x00server\x00--reply-fd\x004\x00",
			"/proc/3947/cmdline":                                         "/opt/Tetrd/tetrd\x00",
			"/proc/4070/cmdline":                                         "/opt/Tetrd/tetrd\x00--type=zygote\x00",
			"/proc/5094/cmdline":                                         "/opt/Tetrd/bin/tetrd\x00--appdir\x00/opt/Tetrd\x00--datadir\x00/etc/Tetrd\x00--rpc-address\x00/run/tetrd-30a8a9795d08.sock\x00",
			"/proc/self/cmdline":                                         "x",
			"/etc/ufw/ufw.conf":                                          "# comment\nENABLED=yes\nLOGLEVEL=low\n",
			"/etc/default/ufw":                                           "IPV6=yes\nDEFAULT_INPUT_POLICY=\"DROP\"\nDEFAULT_FORWARD_POLICY=\"DROP\"\n",
			"/sys/class/power_supply/ACAD/type":                          "Mains\n",
			"/sys/class/power_supply/ACAD/online":                        "0\n",
			"/sys/class/power_supply/BAT1/type":                          "Battery\n",
			"/sys/class/power_supply/BAT1/capacity":                      "69\n",
			"/sys/class/power_supply/BAT1/status":                        "Discharging\n",
			"/sys/class/power_supply/ucsi-source-psy-USBC000:001/type":   "USB\n",
			"/sys/class/power_supply/ucsi-source-psy-USBC000:001/online": "1\n",
			"/sys/class/net/tetherx0/mtu":                                "1500\n",
			"/sys/class/net/tetherx0/tun_flags":                          "0x1001\n",
			"/sys/class/net/wlp0s20f3/mtu":                               "1500\n",
		},
		cmds: map[string]string{
			"ip -4 -o route show table all": "default dev tetherx0 \n10.42.0.0/24 dev wlp0s20f3 proto kernel scope link src 10.42.0.1 metric 600\n",
			"ip -6 -o route show table all": "default dev tetherx0 metric 1024 pref medium\n",
			"journalctl -k*": "[UFW BLOCK] IN=tetherx0 OUT= MAC= SRC=1.2.3.4 DST=10.214.0.1 LEN=52 PROTO=TCP SPT=443 DPT=5000 ACK\n" +
				"[UFW BLOCK] IN=tetherx0 OUT= MAC= SRC=10.214.0.1 DST=239.255.255.250 LEN=635 PROTO=UDP SPT=50000 DPT=3702\n" +
				"[UFW BLOCK] IN=wlp0s20f3 OUT= MAC= SRC=10.42.0.1 DST=239.255.255.250 PROTO=UDP\n",
			"gsettings get org.gnome.settings-daemon.plugins.power sleep-inactive-battery-type":                                              "'suspend'\n",
			"gsettings get org.gnome.settings-daemon.plugins.power sleep-inactive-battery-timeout":                                           "900\n",
			"gsettings get org.gnome.settings-daemon.plugins.power sleep-inactive-ac-type":                                                   "'nothing'\n",
			"gsettings get org.gnome.settings-daemon.plugins.power sleep-inactive-ac-timeout":                                                "3600\n",
			"busctl get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager HandleLidSwitch":              "s \"suspend\"\n",
			"busctl get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager HandleLidSwitchExternalPower": "s \"\"\n",
			"nmcli -t -f NAME,TYPE,DEVICE connection show --active":                                                                          "Hotspot:802-11-wireless:wlp0s20f3\ntetherx0:tun:tetherx0\n",
			"nmcli -t -g 802-11-wireless.mode connection show Hotspot":                                                                       "ap\n",
			"nmcli -t -g 802-11-wireless-security.key-mgmt,802-11-wireless-security.pmf connection show Hotspot":                             "wpa-psk sae\n0\n",
			"iw dev wlp0s20f3 info": "Interface wlp0s20f3\n\ttype AP\n\tchannel 11 (2462 MHz), width: 20 MHz, center1: 2462 MHz\n",
			"iw dev wlp0s20f3 station dump": `Station 94:b3:f7:e8:48:70 (on wlp0s20f3)
	authorized:	yes
	tx packets:	211969
	tx retries:	7380
	tx failed:	0
	signal:  	-75 [-80, -75] dBm
	signal avg:	-79 dBm
	tx bitrate:	52.0 MBit/s MCS 11
Station 80:05:1f:38:5e:3f (on wlp0s20f3)
	tx packets:	116329
	tx retries:	19
	tx failed:	0
	signal:  	-34 [-34, -35] dBm
	signal avg:	-31 dBm
	tx bitrate:	144.4 MBit/s MCS 15 short GI
`,
		},
	}
}

func TestMachineFindsEverything(t *testing.T) {
	m := byName(Run(context.Background(), machine().env(), Options{KernelLogSince: "-b"}))

	c := m["competitors"]
	if c.Status != "warn" || !strings.Contains(c.Detail, "Tetrd root USB daemon") || !strings.Contains(c.Fix, "tetrd.desktop") {
		t.Errorf("competitors = %+v", c)
	}
	if strings.Contains(c.Detail, "adb servers") {
		t.Errorf("single adb on 5037 must not warn: %s", c.Detail)
	}

	f := m["firewall"]
	if f.Status != "warn" || !strings.Contains(f.Detail, "run as root") || !strings.Contains(f.Detail, "1 [UFW BLOCK]") || f.Fix != "sudo ufw allow in on tetherx0" {
		t.Errorf("firewall = %+v (multicast must not count)", f)
	}

	s := m["suspend"]
	if s.Status != "warn" || !strings.Contains(s.Detail, "suspends after 15 min idle on battery") || !strings.Contains(s.Detail, "lid will suspend") ||
		!strings.Contains(s.Fix, "sleep-inactive-battery-type 'nothing'") || strings.Contains(s.Fix, "sleep-inactive-ac-type") {
		t.Errorf("suspend = %+v", s)
	}

	b := m["battery"]
	if b.Status != "warn" || !strings.Contains(b.Detail, "BAT1 69% discharging") {
		t.Errorf("battery = %+v", b)
	}

	h := m["hotspot"]
	if h.Status != "warn" || !strings.Contains(h.Detail, "weak 94:b3:f7:e8:48:70 -79 dBm tx 52.0 MBit/s retries 3.5%") ||
		strings.Contains(h.Detail, "weak 80:05") || !strings.Contains(h.Detail, "WPA3/SAE") || !strings.Contains(h.Detail, "ch11 2462MHz width 20") {
		t.Errorf("hotspot = %+v", h)
	}

	if mt := m["mtu"]; mt.Status != "ok" || mt.Detail != "tetherx0 MTU 1500" {
		t.Errorf("mtu = %+v", mt)
	}
}

func TestCleanMachineIsOK(t *testing.T) {
	f := fake{uid: 1000, files: map[string]string{
		"/proc/1856/cmdline":                    "adb\x00-L\x00tcp:5037\x00fork-server\x00server\x00",
		"/etc/ufw/ufw.conf":                     "ENABLED=no\n",
		"/sys/class/power_supply/AC/type":       "Mains",
		"/sys/class/power_supply/AC/online":     "1",
		"/sys/class/power_supply/BAT0/type":     "Battery",
		"/sys/class/power_supply/BAT0/status":   "Charging",
		"/sys/class/power_supply/BAT0/capacity": "80",
	}, cmds: map[string]string{
		"gsettings get org.gnome.settings-daemon.plugins.power sleep-inactive-battery-type":                                 "'nothing'",
		"gsettings get org.gnome.settings-daemon.plugins.power sleep-inactive-ac-type":                                      "'nothing'",
		"busctl get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager HandleLidSwitch": `s "ignore"`,
	}}
	for _, c := range Run(context.Background(), f.env(), Options{}) {
		if c.Status != "ok" {
			t.Errorf("%s = %+v, want ok", c.Name, c)
		}
	}
}

func TestExtraADBServersAndForeignTun(t *testing.T) {
	f := fake{files: map[string]string{
		"/proc/10/cmdline":              "adb\x00-L\x00tcp:5037\x00fork-server\x00server\x00",
		"/proc/11/cmdline":              "/usr/lib/android-sdk/platform-tools/adb\x00-P\x005038\x00fork-server\x00server\x00",
		"/proc/12/cmdline":              "adb\x00devices\x00", // a client, not a server
		"/proc/13/cmdline":              "java\x00-jar\x00gnirehtet.jar\x00relay\x00",
		"/sys/class/net/tun0/tun_flags": "0x1001",
	}, cmds: map[string]string{
		"ip -4 -o route show table all": "default via 10.8.0.1 dev tun0 table 51820\ndefault via 192.168.1.1 dev wlan0\n",
	}}
	c := checkCompetitors(context.Background(), f.env(), Options{TunIface: "tetherx0"})
	for _, want := range []string{"2 adb servers (ports 5037,5038)", "gnirehtet (pid 13)", "(tun0)"} {
		if !strings.Contains(c.Detail, want) {
			t.Errorf("missing %q in %q", want, c.Detail)
		}
	}
}

func TestAdbServerPort(t *testing.T) {
	cases := map[string]string{
		"adb -L tcp:5037 fork-server server --reply-fd 4": "5037",
		"adb -L tcp:localhost:6000 server nodaemon":       "6000",
		"adb -P 5040 start-server":                        "5040",
		"adb devices":                                     "",
		"notadb server":                                   "",
	}
	for in, want := range cases {
		if got := adbServerPort(strings.Fields(in)); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestFirewallWithRuleset(t *testing.T) {
	base := machine()
	base.cmds["journalctl -k*"] = ""
	ruleset := `table ip filter {
	chain ufw-user-input {
		iifname "tetherx0" counter packets 0 bytes 0 accept
		iifname "wlp0s20f3" udp dport 53 counter packets 0 bytes 0 accept
	}
	chain ufw-user-forward {
		iifname "wlp0s20f3" oifname "tetherx0" counter packets 9 bytes 9 accept
	}
}`
	base.cmds["nft list ruleset"] = ruleset
	c := checkFirewall(context.Background(), base.env(), Options{TunIface: "tetherx0", KernelLogSince: "-b"}, "wlp0s20f3")
	if c.Status != "ok" {
		t.Fatalf("all allowed but got %+v", c)
	}
	base.cmds["nft list ruleset"] = "table ip filter {\n chain ufw-user-input {\n }\n}"
	c = checkFirewall(context.Background(), base.env(), Options{TunIface: "tetherx0"}, "wlp0s20f3")
	for _, want := range []string{"sudo ufw allow in on tetherx0", "sudo ufw route allow in on wlp0s20f3 out on tetherx0", "port 53"} {
		if !strings.Contains(c.Fix, want) {
			t.Errorf("fix %q missing %q", c.Fix, want)
		}
	}
}

func TestSystemUserSkipsGsettings(t *testing.T) {
	f := machine()
	f.uid = 997
	c := checkSuspend(context.Background(), f.env())
	if strings.Contains(c.Detail, "GNOME suspends") || !strings.Contains(c.Detail, "not visible to a system user") {
		t.Errorf("system user must not trust gsettings defaults: %+v", c)
	}
}

func TestMTU(t *testing.T) {
	f := fake{files: map[string]string{"/sys/class/net/tetherx0/mtu": "1200", "/sys/class/net/wlan0/mtu": "1500"}}
	if c := checkMTU(f.env(), Options{TunIface: "tetherx0"}, ""); c.Status != "warn" {
		t.Errorf("1200 should warn: %+v", c)
	}
	f.files["/sys/class/net/tetherx0/mtu"] = "1400"
	if c := checkMTU(f.env(), Options{TunIface: "tetherx0"}, "wlan0"); c.Status != "warn" || !strings.Contains(c.Detail, "PMTU") {
		t.Errorf("1400 under hotspot 1500 should warn: %+v", c)
	}
}

func TestPublish(t *testing.T) {
	Publish([]Check{{Name: "battery", Status: "warn", Detail: "on battery", Fix: "plug in"}, {Name: "mtu", Status: "ok"}})
	found := false
	for _, w := range health.List() {
		if w.ID == "env.battery" && w.Level == health.Warn && w.Fix == "plug in" {
			found = true
		}
		if w.ID == "env.mtu" {
			t.Errorf("ok check must not publish")
		}
	}
	if !found {
		t.Fatal("env.battery not published")
	}
	Publish([]Check{{Name: "battery", Status: "ok"}})
	for _, w := range health.List() {
		if w.ID == "env.battery" {
			t.Fatal("env.battery not cleared")
		}
	}
}

func TestSplitNM(t *testing.T) {
	got := splitNM(`My\:Net:802-11-wireless:wlan0`)
	if len(got) != 3 || got[0] != "My:Net" {
		t.Errorf("splitNM = %q", got)
	}
}
