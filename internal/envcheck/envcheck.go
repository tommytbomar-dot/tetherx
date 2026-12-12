// Package envcheck is a read-only "environment doctor": it looks for things on
// the host that sabotage TetherX (competing tether software, firewall drops,
// idle/lid suspend, battery, weak hotspot clients, TUN MTU) and says how to fix
// them. It never changes the system. All I/O goes through Env so tests can fake
// commands and files, and every probe degrades to a hint when it lacks rights.
package envcheck

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tetherx/tetherx/internal/health"
)

// Check is one environment finding. Status is "ok" or "warn": environment
// problems never fail the doctor, so they can't block the daemon's
// ExecStartPre.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// Env abstracts the host. Zero fields fall back to the real system.
type Env struct {
	ReadFile func(string) ([]byte, error)
	ReadDir  func(string) ([]string, error)
	Run      func(ctx context.Context, name string, args ...string) (string, error)
	UID      int
}

// Options tunes a run.
type Options struct {
	TunIface string // default tetherx0
	// KernelLogSince bounds the UFW-drop scan ("-b" = this boot, or a
	// journalctl --since value such as "-2min"). Empty disables the scan.
	KernelLogSince string
}

// System returns an Env backed by the real host.
func System() Env {
	return Env{
		ReadFile: os.ReadFile,
		ReadDir: func(dir string) ([]string, error) {
			ents, err := os.ReadDir(dir)
			if err != nil {
				return nil, err
			}
			out := make([]string, 0, len(ents))
			for _, e := range ents {
				out = append(out, e.Name())
			}
			return out, nil
		},
		Run: func(ctx context.Context, name string, args ...string) (string, error) {
			c, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			cmd := exec.CommandContext(c, name, args...)
			cmd.Env = append(os.Environ(), "LC_ALL=C")
			out, err := cmd.Output()
			return string(out), err
		},
		UID: os.Getuid(),
	}
}

// Run executes every check.
func Run(ctx context.Context, env Env, opts Options) []Check {
	if opts.TunIface == "" {
		opts.TunIface = "tetherx0"
	}
	hs := findHotspot(ctx, env)
	return []Check{
		checkCompetitors(ctx, env, opts),
		checkFirewall(ctx, env, opts, hs.dev),
		checkSuspend(ctx, env),
		checkBattery(env),
		checkHotspot(ctx, env, hs),
		checkMTU(env, opts, hs.dev),
	}
}

// Publish mirrors checks into the health registry as env.<name>.
func Publish(checks []Check) {
	for _, c := range checks {
		id := "env." + c.Name
		if c.Status == "ok" {
			health.Clear(id)
			continue
		}
		health.Set(id, health.Warn, titles[c.Name], c.Detail, c.Fix)
	}
}

var titles = map[string]string{
	"competitors": "Competing tether software is running",
	"firewall":    "Firewall may block TetherX traffic",
	"suspend":     "Laptop will suspend and drop the tether",
	"battery":     "Laptop is on battery",
	"hotspot":     "Hotspot link is weak or misconfigured",
	"mtu":         "TUN MTU looks wrong",
}

// ---------- competitors ----------

type proc struct {
	pid  string
	argv []string
}

func listProcs(env Env) []proc {
	names, err := env.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []proc
	for _, n := range names {
		if _, err := strconv.Atoi(n); err != nil {
			continue
		}
		raw, err := env.ReadFile("/proc/" + n + "/cmdline")
		if err != nil || len(raw) == 0 {
			continue
		}
		argv := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		out = append(out, proc{pid: n, argv: argv})
	}
	sort.Slice(out, func(i, j int) bool { a, _ := strconv.Atoi(out[i].pid); b, _ := strconv.Atoi(out[j].pid); return a < b })
	return out
}

// adbServerPort returns the port an adb server process listens on, or "" if
// argv is not an adb server.
func adbServerPort(argv []string) string {
	if len(argv) == 0 || filepath.Base(argv[0]) != "adb" {
		return ""
	}
	isServer := false
	port := "5037"
	for i, a := range argv {
		switch {
		case a == "fork-server" || a == "server" || a == "start-server" || a == "nodaemon":
			isServer = true
		case a == "-P" && i+1 < len(argv):
			port = argv[i+1]
		case a == "-L" && i+1 < len(argv):
			if m := regexp.MustCompile(`tcp:(?:[^:]*:)?(\d+)`).FindStringSubmatch(argv[i+1]); m != nil {
				port = m[1]
			}
		}
	}
	if !isServer {
		return ""
	}
	return port
}

func checkCompetitors(ctx context.Context, env Env, opts Options) Check {
	var found, fixes []string
	tetrdDaemon, tetrdUI := false, false
	adbPorts := map[string][]string{}
	for _, p := range listProcs(env) {
		exe := p.argv[0]
		base := filepath.Base(exe)
		joined := strings.Join(p.argv, " ")
		switch {
		case strings.HasPrefix(exe, "/opt/Tetrd/bin/tetrd") || (base == "tetrd" && strings.Contains(joined, "--rpc-address")):
			tetrdDaemon = true
		case strings.HasPrefix(exe, "/opt/Tetrd/") || base == "tetrd":
			if !strings.Contains(joined, "--type=") {
				tetrdUI = true
			}
		case strings.Contains(joined, "gnirehtet"):
			found = append(found, "gnirehtet (pid "+p.pid+")")
			fixes = append(fixes, "stop gnirehtet (`gnirehtet stop`)")
		}
		if port := adbServerPort(p.argv); port != "" {
			adbPorts[port] = append(adbPorts[port], p.pid)
		}
	}
	if tetrdDaemon || tetrdUI {
		what := "Tetrd"
		if tetrdDaemon {
			what += " root USB daemon (switches phones into AOA accessory mode 18d1:2d00/2d01 and claims the USB interface)"
		}
		found = append(found, what)
		fixes = append(fixes, "quit Tetrd and stop its autostart: `/opt/Tetrd/tetrd --quit; rm ~/.config/autostart/tetrd.desktop` (or `sudo apt remove tetrd`)")
	}
	var ports []string
	total := 0
	for port, pids := range adbPorts {
		ports = append(ports, port)
		total += len(pids)
	}
	sort.Strings(ports)
	if total > 1 || (total == 1 && ports[0] != "5037") {
		found = append(found, fmt.Sprintf("%d adb servers (ports %s); two servers fight over the same USB interface", total, strings.Join(ports, ",")))
		fixes = append(fixes, "stop the extra adb server (`adb -P <port> kill-server`); keep only TetherX's on 5037")
	}
	if dev := otherTunDefault(ctx, env, opts.TunIface); dev != "" {
		found = append(found, "another TUN/VPN owns a default route ("+dev+")")
		fixes = append(fixes, "disconnect that VPN/tether app while TetherX is in use")
	}
	if len(found) == 0 {
		return Check{Name: "competitors", Status: "ok", Detail: "no Tetrd, gnirehtet, extra adb server or foreign TUN default route"}
	}
	return Check{Name: "competitors", Status: "warn", Detail: strings.Join(found, "; "), Fix: strings.Join(fixes, "; ")}
}

// otherTunDefault returns a non-TetherX TUN device that carries a default route.
func otherTunDefault(ctx context.Context, env Env, tun string) string {
	for _, fam := range []string{"-4", "-6"} {
		out, err := env.Run(ctx, "ip", fam, "-o", "route", "show", "table", "all")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(out, "\n") {
			f := strings.Fields(line)
			if len(f) < 3 || f[0] != "default" {
				continue
			}
			for i := 0; i+1 < len(f); i++ {
				if f[i] == "dev" && f[i+1] != tun {
					if _, err := env.ReadFile("/sys/class/net/" + f[i+1] + "/tun_flags"); err == nil {
						return f[i+1]
					}
				}
			}
		}
	}
	return ""
}

// ---------- firewall ----------

func readKV(env Env, path string) map[string]string {
	raw, err := env.ReadFile(path)
	if err != nil {
		return nil
	}
	kv := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok {
			kv[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return kv
}

// nftAccepts reports whether ruleset has an accept rule matching iif (and oif
// if non-empty; when oif is empty the rule must not restrict oifname).
func nftAccepts(ruleset, iif, oif string) bool {
	for _, line := range strings.Split(ruleset, "\n") {
		if !strings.Contains(line, "accept") || !strings.Contains(line, `iifname "`+iif+`"`) {
			continue
		}
		if oif == "" {
			if !strings.Contains(line, "oifname") && !strings.Contains(line, "dport") {
				return true
			}
			continue
		}
		if strings.Contains(line, `oifname "`+oif+`"`) || !strings.Contains(line, "oifname") {
			return true
		}
	}
	return false
}

func checkFirewall(ctx context.Context, env Env, opts Options, hot string) Check {
	ufw := readKV(env, "/etc/ufw/ufw.conf")
	if !strings.EqualFold(ufw["ENABLED"], "yes") {
		return Check{Name: "firewall", Status: "ok", Detail: "UFW not enabled"}
	}
	def := readKV(env, "/etc/default/ufw")
	in, fwd := def["DEFAULT_INPUT_POLICY"], def["DEFAULT_FORWARD_POLICY"]
	tun := opts.TunIface
	var probs, fixes []string
	detail := fmt.Sprintf("UFW active (INPUT=%s FORWARD=%s)", orQ(in), orQ(fwd))

	if rs, err := env.Run(ctx, "nft", "list", "ruleset"); err == nil && strings.TrimSpace(rs) != "" {
		if !strings.EqualFold(in, "ACCEPT") && !nftAccepts(rs, tun, "") {
			probs = append(probs, "no allow rule for traffic arriving on "+tun)
			fixes = append(fixes, "sudo ufw allow in on "+tun)
		}
		if hot != "" {
			if !strings.EqualFold(fwd, "ACCEPT") && !nftAccepts(rs, hot, tun) {
				probs = append(probs, "hotspot "+hot+" → "+tun+" forwarding not allowed")
				fixes = append(fixes, "sudo ufw route allow in on "+hot+" out on "+tun)
			}
			if !strings.EqualFold(in, "ACCEPT") && !nftAccepts(rs, hot, "") && !strings.Contains(rs, `iifname "`+hot+`" udp dport 53`) && !strings.Contains(rs, `iifname "`+hot+`" meta l4proto udp udp dport 53`) {
				probs = append(probs, "DNS/DHCP from hotspot clients may be dropped")
				fixes = append(fixes, "sudo ufw allow in on "+hot+" to any port 53 && sudo ufw allow in on "+hot+" to any port 67 proto udp")
			}
		}
	} else {
		detail += "; rules unreadable (run as root to check)"
	}

	if blocks, ok := ufwBlocks(ctx, env, opts.KernelLogSince, tun); ok && blocks > 0 {
		probs = append(probs, fmt.Sprintf("%d [UFW BLOCK] IN=%s unicast drops in the kernel log", blocks, tun))
		if !contains(fixes, "sudo ufw allow in on "+tun) {
			fixes = append(fixes, "sudo ufw allow in on "+tun)
		}
	}
	if len(probs) == 0 {
		return Check{Name: "firewall", Status: "ok", Detail: detail}
	}
	return Check{Name: "firewall", Status: "warn", Detail: detail + ": " + strings.Join(probs, "; "), Fix: strings.Join(fixes, "; ")}
}

// ufwBlocks counts UFW drops of unicast packets arriving on tun. Multicast
// (e.g. WS-Discovery 239.255.255.250:3702 looped back) is harmless and skipped.
func ufwBlocks(ctx context.Context, env Env, since, tun string) (int, bool) {
	if since == "" {
		return 0, false
	}
	args := []string{"-k", "--no-pager", "-o", "cat", "-q"}
	if since == "-b" {
		args = append(args, "-b")
	} else {
		args = append(args, "--since", since)
	}
	out, err := env.Run(ctx, "journalctl", append(args, "-g", "UFW BLOCK")...)
	if err != nil && out == "" {
		return 0, false
	}
	n := 0
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "IN="+tun+" ") {
			continue
		}
		if strings.Contains(line, "DST=239.") || strings.Contains(line, "DST=224.") || strings.Contains(line, "DST=ff0") {
			continue
		}
		n++
	}
	return n, true
}

// ---------- suspend ----------

func checkSuspend(ctx context.Context, env Env) Check {
	var probs, fixes, notes []string
	if env.UID >= 1000 {
		get := func(key string) string {
			out, err := env.Run(ctx, "gsettings", "get", "org.gnome.settings-daemon.plugins.power", key)
			if err != nil {
				return ""
			}
			return strings.Trim(strings.TrimSpace(out), "'")
		}
		for _, src := range []string{"battery", "ac"} {
			typ := get("sleep-inactive-" + src + "-type")
			tmo := get("sleep-inactive-" + src + "-timeout")
			if typ == "" {
				continue
			}
			secs, _ := strconv.Atoi(strings.TrimPrefix(tmo, "int32 "))
			if (typ == "suspend" || typ == "hibernate") && secs > 0 {
				probs = append(probs, fmt.Sprintf("GNOME %ss after %d min idle on %s", typ, secs/60, src))
				fixes = append(fixes, "gsettings set org.gnome.settings-daemon.plugins.power sleep-inactive-"+src+"-type 'nothing'")
			}
		}
	} else {
		notes = append(notes, "GNOME idle-suspend not visible to a system user (run `tetherx doctor` as the desktop user)")
	}
	for _, p := range []string{"HandleLidSwitch", "HandleLidSwitchExternalPower"} {
		out, err := env.Run(ctx, "busctl", "get-property", "org.freedesktop.login1", "/org/freedesktop/login1", "org.freedesktop.login1.Manager", p)
		if err != nil {
			continue
		}
		v := strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out), "s ")), `"`)
		if v == "suspend" || v == "hibernate" || v == "hybrid-sleep" || v == "suspend-then-hibernate" || v == "poweroff" {
			probs = append(probs, "closing the lid will "+v+" ("+p+")")
			fixes = append(fixes, "sudo mkdir -p /etc/systemd/logind.conf.d && printf '[Login]\\nHandleLidSwitch=ignore\\nHandleLidSwitchExternalPower=ignore\\n' | sudo tee /etc/systemd/logind.conf.d/tetherx-lid.conf (applies next boot)")
			break
		}
	}
	if len(probs) == 0 {
		d := "no idle/lid suspend found"
		if len(notes) > 0 {
			d += "; " + strings.Join(notes, "; ")
		}
		return Check{Name: "suspend", Status: "ok", Detail: d}
	}
	return Check{Name: "suspend", Status: "warn", Detail: strings.Join(append(probs, notes...), "; "), Fix: strings.Join(fixes, "; ")}
}

// ---------- battery ----------

func checkBattery(env Env) Check {
	names, err := env.ReadDir("/sys/class/power_supply")
	if err != nil || len(names) == 0 {
		return Check{Name: "battery", Status: "ok", Detail: "no power supply info (desktop?)"}
	}
	rd := func(n, f string) string {
		b, _ := env.ReadFile("/sys/class/power_supply/" + n + "/" + f)
		return strings.TrimSpace(string(b))
	}
	mains, discharging := false, false
	var bats []string
	low := false
	for _, n := range names {
		switch rd(n, "type") {
		case "Mains":
			if rd(n, "online") == "1" {
				mains = true
			}
		case "Battery":
			st, cap := rd(n, "status"), rd(n, "capacity")
			if st == "Discharging" {
				discharging = true
			}
			if c, err := strconv.Atoi(cap); err == nil && c <= 20 {
				low = true
			}
			bats = append(bats, fmt.Sprintf("%s %s%% %s", n, cap, strings.ToLower(st)))
		}
	}
	if len(bats) == 0 {
		return Check{Name: "battery", Status: "ok", Detail: "no battery"}
	}
	d := strings.Join(bats, ", ")
	if discharging && !mains {
		if low {
			d += " (LOW)"
		}
		return Check{Name: "battery", Status: "warn", Detail: "on battery: " + d + "; idle/low-battery suspend will drop the tether and hotspot", Fix: "plug in the AC adapter"}
	}
	return Check{Name: "battery", Status: "ok", Detail: "on AC: " + d}
}

// ---------- hotspot ----------

type hotspot struct {
	name, dev string
}

func findHotspot(ctx context.Context, env Env) hotspot {
	out, err := env.Run(ctx, "nmcli", "-t", "-f", "NAME,TYPE,DEVICE", "connection", "show", "--active")
	if err != nil {
		return hotspot{}
	}
	for _, line := range strings.Split(out, "\n") {
		f := splitNM(line)
		if len(f) < 3 || f[1] != "802-11-wireless" {
			continue
		}
		mode, _ := env.Run(ctx, "nmcli", "-t", "-g", "802-11-wireless.mode", "connection", "show", f[0])
		if strings.TrimSpace(mode) == "ap" {
			return hotspot{name: f[0], dev: f[2]}
		}
	}
	return hotspot{}
}

// splitNM splits nmcli -t output on unescaped colons.
func splitNM(line string) []string {
	var out []string
	var cur strings.Builder
	for i := 0; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) {
			cur.WriteByte(line[i+1])
			i++
			continue
		}
		if line[i] == ':' {
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(line[i])
	}
	return append(out, cur.String())
}

// Station is one hotspot client from `iw station dump`.
type Station struct {
	MAC                            string
	Signal, SignalAvg              int
	TxBitrate                      string
	TxPackets, TxRetries, TxFailed int
}

func parseStations(out string) []Station {
	var st []Station
	var cur *Station
	num := func(s string) int {
		f := strings.Fields(s)
		if len(f) == 0 {
			return 0
		}
		n, _ := strconv.Atoi(f[0])
		return n
	}
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "Station ") {
			f := strings.Fields(t)
			st = append(st, Station{MAC: f[1]})
			cur = &st[len(st)-1]
			continue
		}
		if cur == nil {
			continue
		}
		k, v, ok := strings.Cut(t, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "signal":
			cur.Signal = num(v)
		case "signal avg":
			cur.SignalAvg = num(v)
		case "tx bitrate":
			if f := strings.Fields(v); len(f) >= 2 {
				cur.TxBitrate = f[0] + " " + f[1]
			}
		case "tx packets":
			cur.TxPackets = num(v)
		case "tx retries":
			cur.TxRetries = num(v)
		case "tx failed":
			cur.TxFailed = num(v)
		}
	}
	return st
}

func checkHotspot(ctx context.Context, env Env, hs hotspot) Check {
	if hs.dev == "" {
		return Check{Name: "hotspot", Status: "ok", Detail: "no NetworkManager hotspot active"}
	}
	var probs, fixes []string
	info := []string{hs.name + " on " + hs.dev}
	if out, err := env.Run(ctx, "nmcli", "-t", "-g", "802-11-wireless-security.key-mgmt,802-11-wireless-security.pmf", "connection", "show", hs.name); err == nil {
		l := strings.Split(strings.TrimSpace(out), "\n")
		km := l[0]
		pmf := ""
		if len(l) > 1 {
			pmf = l[1]
		}
		info = append(info, "key-mgmt="+km)
		if strings.Contains(km, "sae") {
			probs = append(probs, "WPA3/SAE ("+km+") breaks some TVs and older clients")
			fixes = append(fixes, "nmcli con modify '"+hs.name+"' 802-11-wireless-security.key-mgmt wpa-psk 802-11-wireless-security.pmf disable (applies at next hotspot start)")
		} else if pmf == "3" || pmf == "required" {
			probs = append(probs, "PMF required; some TVs can't join")
			fixes = append(fixes, "nmcli con modify '"+hs.name+"' 802-11-wireless-security.pmf disable (applies at next hotspot start)")
		}
	}
	if out, err := env.Run(ctx, "iw", "dev", hs.dev, "info"); err == nil {
		if m := regexp.MustCompile(`channel (\d+) \((\d+) MHz\), width: (\d+) MHz`).FindStringSubmatch(out); m != nil {
			info = append(info, "ch"+m[1]+" "+m[2]+"MHz width "+m[3])
			if f, _ := strconv.Atoi(m[2]); f < 3000 && m[3] != "20" {
				probs = append(probs, "40 MHz on crowded 2.4 GHz")
				fixes = append(fixes, "nmcli con modify '"+hs.name+"' 802-11-wireless.channel-width 20mhz")
			}
		}
	}
	out, err := env.Run(ctx, "iw", "dev", hs.dev, "station", "dump")
	if err == nil {
		sts := parseStations(out)
		info = append(info, fmt.Sprintf("%d station(s)", len(sts)))
		for _, s := range sts {
			sig := s.SignalAvg
			if sig == 0 {
				sig = s.Signal
			}
			retry := 0.0
			if s.TxPackets > 0 {
				retry = 100 * float64(s.TxRetries) / float64(s.TxPackets)
			}
			desc := fmt.Sprintf("%s %d dBm tx %s retries %.1f%% failed %d", s.MAC, sig, s.TxBitrate, retry, s.TxFailed)
			switch {
			case sig != 0 && sig < -75:
				probs = append(probs, "weak "+desc)
			case retry > 15 && s.TxPackets > 1000:
				probs = append(probs, "lossy "+desc)
			default:
				info = append(info, desc)
			}
		}
		if hasPrefix(probs, "weak ") || hasPrefix(probs, "lossy ") {
			fixes = append(fixes, "move the weak device or laptop closer / clear line of sight, or try 2.4 GHz channel 1 or 6: nmcli con modify '"+hs.name+"' 802-11-wireless.channel 1 (applies at next hotspot start)")
		}
	} else {
		info = append(info, "station list unavailable")
	}
	if len(probs) == 0 {
		return Check{Name: "hotspot", Status: "ok", Detail: strings.Join(info, "; ")}
	}
	return Check{Name: "hotspot", Status: "warn", Detail: strings.Join(append(info, probs...), "; "), Fix: strings.Join(fixes, "; ")}
}

// ---------- mtu ----------

func checkMTU(env Env, opts Options, hot string) Check {
	raw, err := env.ReadFile("/sys/class/net/" + opts.TunIface + "/mtu")
	if err != nil {
		return Check{Name: "mtu", Status: "ok", Detail: opts.TunIface + " not present"}
	}
	mtu, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	switch {
	case mtu < 1280:
		return Check{Name: "mtu", Status: "warn", Detail: fmt.Sprintf("%s MTU %d < 1280 (IPv6 minimum)", opts.TunIface, mtu), Fix: "set [network] mtu = 1500 in config.toml"}
	case mtu > 1500:
		return Check{Name: "mtu", Status: "warn", Detail: fmt.Sprintf("%s MTU %d > 1500; phones' uplinks can't carry it", opts.TunIface, mtu), Fix: "set [network] mtu = 1500 in config.toml"}
	}
	if hot != "" {
		if b, err := env.ReadFile("/sys/class/net/" + hot + "/mtu"); err == nil {
			if w, _ := strconv.Atoi(strings.TrimSpace(string(b))); w > mtu {
				return Check{Name: "mtu", Status: "warn", Detail: fmt.Sprintf("%s MTU %d < hotspot %s MTU %d; forwarded TCP needs PMTU discovery", opts.TunIface, mtu, hot, w), Fix: "set [network] mtu = 1500 in config.toml or clamp MSS on forwarded TCP"}
			}
		}
	}
	return Check{Name: "mtu", Status: "ok", Detail: fmt.Sprintf("%s MTU %d", opts.TunIface, mtu)}
}

func orQ(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func hasPrefix(xs []string, p string) bool {
	for _, x := range xs {
		if strings.HasPrefix(x, p) {
			return true
		}
	}
	return false
}
