package failover

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ADB runs shell commands on phones (the daemon's own adb server).
type ADB interface {
	// Devices lists serials in the "device" state.
	Devices(ctx context.Context) ([]string, error)
	Shell(ctx context.Context, serial, cmd string) (string, error)
}

// Cmd runs a host program (nmcli, iw) without a shell.
type Cmd interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
}

// Route is one IPv4 default route.
type Route struct {
	Iface  string
	Metric int
}

// RouteSource lists the host's IPv4 default routes.
type RouteSource func() ([]Route, error)

// Sleeper waits; tests pass a no-op.
type Sleeper func(ctx context.Context, d time.Duration) error

// excluded reports interfaces that are never a backup (TetherX's own TUN).
func excluded(iface string, skip []string) bool {
	for _, s := range skip {
		if iface == s {
			return true
		}
	}
	return false
}

// bestRoute is the lowest-metric default route not on a skipped interface.
func bestRoute(routes []Route, skip []string, match func(string) bool) (Route, bool) {
	var c []Route
	for _, r := range routes {
		if excluded(r.Iface, skip) || (match != nil && !match(r.Iface)) {
			continue
		}
		c = append(c, r)
	}
	if len(c) == 0 {
		return Route{}, false
	}
	sort.SliceStable(c, func(i, j int) bool { return c[i].Metric < c[j].Metric })
	return c[0], true
}

// ---------------------------------------------------------------- existing

// Existing uses whatever non-TetherX default route NetworkManager already has
// (Ethernet, user-configured Wi-Fi). Up changes nothing; the probe decides.
type Existing struct {
	Routes RouteSource
	Skip   []string // e.g. tetherx0
}

func (e *Existing) Name() string { return "existing" }

func (e *Existing) Plan(context.Context) ([]string, error) {
	r, err := e.pick()
	if err != nil {
		return nil, err
	}
	return []string{fmt.Sprintf("use the host's existing default route via %s (metric %d); nothing is changed", r.Iface, r.Metric)}, nil
}

func (e *Existing) pick() (Route, error) {
	routes, err := e.Routes()
	if err != nil {
		return Route{}, fmt.Errorf("read routes: %w", err)
	}
	r, ok := bestRoute(routes, e.Skip, nil)
	if !ok {
		return Route{}, errors.New("no non-TetherX default route (NetworkManager has no Ethernet/Wi-Fi uplink)")
	}
	return r, nil
}

func (e *Existing) Up(context.Context) (string, error) {
	r, err := e.pick()
	return r.Iface, err
}

func (e *Existing) Down(context.Context) error { return nil }

// ---------------------------------------------------------------- usb-tether

var usbFuncRe = regexp.MustCompile(`^[a-z_]+(,[a-z_]+)*$`)

// IsUSBNetIface matches the host side of Android USB tethering (rndis_host /
// cdc_ncm): usb0 on plain kernels, enx<mac> with systemd/udev MAC naming.
func IsUSBNetIface(name string) bool {
	return strings.HasPrefix(name, "usb") || strings.HasPrefix(name, "enx")
}

// USBTether turns on the phone's native USB tethering over adb:
// `svc usb setFunctions rndis|ncm`. Android's Tethering module starts USB
// tethering (DHCP server on the phone) when the gadget function is configured;
// adb is re-added automatically, but the gadget re-enumerates so the adb link
// drops for a few seconds. Down restores the original functions, which
// re-enumerates again: see USBBound for why the Manager may keep it up instead.
type USBTether struct {
	ADB      ADB
	Routes   RouteSource
	Serial   string // "" = first adb device
	Function string // "rndis" (default) or "ncm"
	Skip     []string
	Wait     time.Duration // for the host interface + DHCP route; default 30 s
	Poll     time.Duration // default 1 s
	Sleep    Sleeper

	serial  string
	orig    string // functions before Up, minus adb
	changed bool
}

func (u *USBTether) Name() string { return "usb-tether" }

func (u *USBTether) function() string {
	if u.Function == "" {
		return "rndis"
	}
	return u.Function
}

func (u *USBTether) pickSerial(ctx context.Context) (string, error) {
	devs, err := u.ADB.Devices(ctx)
	if err != nil {
		return "", fmt.Errorf("adb devices: %w", err)
	}
	if u.Serial != "" {
		for _, d := range devs {
			if d == u.Serial {
				return d, nil
			}
		}
		return "", fmt.Errorf("phone %s is not connected over adb", u.Serial)
	}
	if len(devs) == 0 {
		return "", errors.New("no phone connected over adb (USB debugging)")
	}
	return devs[0], nil
}

func (u *USBTether) Plan(ctx context.Context) ([]string, error) {
	if !usbFuncRe.MatchString(u.function()) {
		return nil, fmt.Errorf("invalid usb function %q", u.function())
	}
	serial, err := u.pickSerial(ctx)
	if err != nil {
		return nil, err
	}
	return []string{
		fmt.Sprintf("adb -s %s shell svc usb getFunctions   (remember current USB mode)", serial),
		fmt.Sprintf("adb -s %s shell svc usb setFunctions %s   (phone starts USB tethering; adb drops for a few seconds)", serial, u.function()),
		"wait up to 30 s for usb0/enx* to get a DHCP default route from NetworkManager",
		"probe the internet over that interface",
		fmt.Sprintf("on recovery: adb -s %s shell svc usb setFunctions <original>", serial),
	}, nil
}

// parseFunctions turns `svc usb getFunctions` / sys.usb.config output into the
// settable list (adb removed: Android re-adds it when USB debugging is on).
func parseFunctions(out string) (string, bool) {
	out = strings.TrimSpace(out)
	if out == "" || strings.Contains(out, " ") || strings.Contains(strings.ToLower(out), "error") {
		return "", false
	}
	var keep []string
	for _, f := range strings.Split(out, ",") {
		f = strings.TrimSpace(f)
		if f == "" || f == "adb" || f == "none" {
			continue
		}
		keep = append(keep, f)
	}
	s := strings.Join(keep, ",")
	if s != "" && !usbFuncRe.MatchString(s) {
		return "", false
	}
	return s, true
}

// readFunctions reads the phone's settable USB functions (adb removed).
func (u *USBTether) readFunctions(ctx context.Context, serial string) (string, bool) {
	for _, cmd := range []string{"svc usb getFunctions", "getprop sys.usb.config"} {
		if out, err := u.ADB.Shell(ctx, serial, cmd); err == nil {
			if f, ok := parseFunctions(out); ok {
				return f, true
			}
		}
	}
	return "", false
}

func (u *USBTether) currentFunctions(ctx context.Context, serial string) string {
	if f, ok := u.readFunctions(ctx, serial); ok {
		return f
	}
	return "mtp"
}

// svcRefused reports that a svc command ran and said no: a non-zero exit
// status, or an Error/Exception printed by svc (some Android versions exit 0
// on failure). adb dropping mid-command (USB re-enumeration) is not a refusal.
func svcRefused(out string, err error) error {
	var exit interface{ ExitStatus() int }
	if errors.As(err, &exit) {
		return err
	}
	if strings.Contains(out, "Error") || strings.Contains(out, "Exception") {
		line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
		return errors.New(strings.TrimSpace(line))
	}
	return nil
}

func (u *USBTether) connected(ctx context.Context, serial string) bool {
	devs, err := u.ADB.Devices(ctx)
	if err != nil {
		return true // unknown: assume it is still there
	}
	for _, d := range devs {
		if d == serial {
			return true
		}
	}
	return false
}

// DownDropsUSB implements USBBound: the phone whose USB mode Down restores.
func (u *USBTether) DownDropsUSB() string {
	if u.changed {
		return u.serial
	}
	return ""
}

// Shadowed implements USBBound: a TetherX route (Skip, e.g. tetherx0, which the
// gateway installs at metric 0) has a lower metric than every other default
// route, so the tether interface's DHCP route (NetworkManager, metric ~100)
// carries no laptop traffic.
func (u *USBTether) Shadowed() bool {
	routes, err := u.Routes()
	if err != nil {
		return false
	}
	tx, other := -1, -1
	for _, r := range routes {
		if excluded(r.Iface, u.Skip) {
			if tx < 0 || r.Metric < tx {
				tx = r.Metric
			}
		} else if other < 0 || r.Metric < other {
			other = r.Metric
		}
	}
	return tx >= 0 && (other < 0 || tx < other)
}

func hasFunc(list, f string) bool {
	for _, x := range strings.Split(list, ",") {
		if x == f {
			return true
		}
	}
	return false
}

func (u *USBTether) Up(ctx context.Context) (string, error) {
	fn := u.function()
	if !usbFuncRe.MatchString(fn) {
		return "", fmt.Errorf("invalid usb function %q", fn)
	}
	serial, err := u.pickSerial(ctx)
	if u.changed && serial != u.serial {
		// Kept up from an earlier failover on another phone: put that one back,
		// unless it was unplugged (Android drops a temporary USB mode then).
		if u.connected(ctx, u.serial) {
			_ = u.Down(ctx)
		}
		u.changed = false
	}
	if err != nil {
		return "", err
	}
	cur := u.currentFunctions(ctx, serial)
	if !u.changed {
		// Remember the user's mode. A kept instance (still tethering from the
		// last failover) already knows it; cur would be our own rndis.
		u.serial, u.orig = serial, cur
	}
	if !hasFunc(cur, "rndis") && !hasFunc(cur, "ncm") {
		out, err := u.ADB.Shell(ctx, serial, "svc usb setFunctions "+fn)
		if rerr := svcRefused(out, err); rerr != nil {
			u.changed = false
			return "", fmt.Errorf("phone %s refused USB tethering (svc usb setFunctions %s): %v", serial, fn, rerr)
		}
		// The gadget re-enumerates, so the adb stream may die mid-command even
		// though the switch worked: judge by the interface, not that error.
		u.changed = true
	}
	wait, poll := u.Wait, u.Poll
	if wait <= 0 {
		wait = 30 * time.Second
	}
	if poll <= 0 {
		poll = time.Second
	}
	sleep := u.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	for waited := time.Duration(0); ; waited += poll {
		if routes, err := u.Routes(); err == nil {
			if r, ok := bestRoute(routes, u.Skip, IsUSBNetIface); ok {
				return r.Iface, nil
			}
		}
		if waited >= wait {
			return "", fmt.Errorf("phone %s: no usb0/enx* DHCP route after %s (carrier may block tethering, or NetworkManager ignores the device)", serial, wait)
		}
		if err := sleep(ctx, poll); err != nil {
			return "", err
		}
	}
}

func (u *USBTether) Down(ctx context.Context) error {
	if !u.changed || u.serial == "" {
		return nil
	}
	u.changed = false
	cmd := "svc usb setFunctions"
	if u.orig != "" {
		cmd += " " + u.orig
	}
	sleep := u.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	var err error
	for i := 0; i < 3; i++ {
		var out string
		out, err = u.ADB.Shell(ctx, u.serial, cmd)
		if err == nil {
			err = svcRefused(out, nil)
		}
		if err == nil {
			return nil
		}
		// adb drops mid-command when the gadget re-enumerates (or is still
		// settling from Up). Judge by the mode itself before running
		// setFunctions again: every run re-enumerates USB once more.
		if sleep(ctx, 2*time.Second) != nil {
			break
		}
		if cur, ok := u.readFunctions(ctx, u.serial); ok && cur == u.orig {
			return nil
		}
	}
	return fmt.Errorf("restore USB mode on %s (%q): %w", u.serial, cmd, err)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ---------------------------------------------------------------- nm:<name>

// NMConnection activates a user-named NetworkManager connection (e.g. a phone's
// own Wi-Fi hotspot). On a single-radio card that also runs the TV access point
// (iw: #channels <= 1), a Wi-Fi client can only join a network on the AP's
// channel; anything else would drag or drop the AP. So a Wi-Fi profile is
// refused unless its SSID is seen on the AP's channel, or AllowChannelChange.
type NMConnection struct {
	Conn               string
	Cmd                Cmd
	AllowChannelChange bool

	wasActive bool
	upped     bool
}

func (n *NMConnection) Name() string { return "nm:" + n.Conn }

// apChannel returns the channel of the first AP-mode interface in `iw dev`.
func apChannel(iwDev string) (iface string, ch int, ok bool) {
	var cur string
	isAP := false
	for _, line := range strings.Split(iwDev, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		switch {
		case f[0] == "Interface" && len(f) > 1:
			cur, isAP = f[1], false
		case f[0] == "type" && len(f) > 1:
			isAP = f[1] == "AP"
		case f[0] == "channel" && len(f) > 1 && isAP:
			if n, err := strconv.Atoi(f[1]); err == nil {
				return cur, n, true
			}
		}
	}
	return "", 0, false
}

// ssidChannels parses `nmcli -t -f SSID,CHAN device wifi list` (":" separated,
// "\:" escaped in SSIDs).
func ssidChannels(out, ssid string) []int {
	var chans []int
	for _, line := range strings.Split(out, "\n") {
		i := strings.LastIndex(line, ":")
		if i < 0 {
			continue
		}
		name := strings.ReplaceAll(line[:i], `\:`, ":")
		if name != ssid {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimSpace(line[i+1:])); err == nil {
			chans = append(chans, n)
		}
	}
	return chans
}

// check returns the plan lines and an error when activating would be unsafe.
func (n *NMConnection) check(ctx context.Context) ([]string, error) {
	if n.Conn == "" {
		return nil, errors.New("empty NetworkManager connection name")
	}
	out, err := n.Cmd.Run(ctx, "nmcli", "-g", "connection.type,802-11-wireless.ssid", "connection", "show", "id", n.Conn)
	if err != nil {
		return nil, fmt.Errorf("NetworkManager connection %q: %w", n.Conn, err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	typ, ssid := strings.TrimSpace(lines[0]), ""
	if len(lines) > 1 {
		ssid = strings.TrimSpace(lines[1])
	}
	steps := []string{fmt.Sprintf("nmcli connection up id %q", n.Conn)}
	if typ != "802-11-wireless" {
		return append(steps, "probe the internet over its device", fmt.Sprintf("on recovery: nmcli connection down id %q (only if it was not already up)", n.Conn)), nil
	}
	warn := "WARNING: this Wi-Fi client shares the radio with the LaptopTV access point; it must be on the AP's channel or the TV loses Wi-Fi"
	iwOut, err := n.Cmd.Run(ctx, "iw", "dev")
	if err == nil {
		if apIf, apCh, ok := apChannel(iwOut); ok {
			scan, _ := n.Cmd.Run(ctx, "nmcli", "-t", "-f", "SSID,CHAN", "device", "wifi", "list", "--rescan", "no")
			chans := ssidChannels(scan, ssid)
			same := false
			for _, c := range chans {
				if c == apCh {
					same = true
				}
			}
			if !same && !n.AllowChannelChange {
				where := "not in the last Wi-Fi scan"
				if len(chans) > 0 {
					where = fmt.Sprintf("on channel %v", chans)
				}
				return nil, fmt.Errorf("%q (SSID %q) is %s but the access point on %s uses channel %d; joining it would move or drop the TV's Wi-Fi (set failover nm_allow_channel_change = true to allow)", n.Conn, ssid, where, apIf, apCh)
			}
			if same {
				warn = fmt.Sprintf("SSID %q is on channel %d, same as the access point on %s (AP stays up)", ssid, apCh, apIf)
			}
		}
	}
	return append(steps, warn, "probe the internet over its device", fmt.Sprintf("on recovery: nmcli connection down id %q", n.Conn)), nil
}

func (n *NMConnection) Plan(ctx context.Context) ([]string, error) { return n.check(ctx) }

func (n *NMConnection) Up(ctx context.Context) (string, error) {
	if _, err := n.check(ctx); err != nil {
		return "", err
	}
	state, _ := n.Cmd.Run(ctx, "nmcli", "-g", "GENERAL.STATE", "connection", "show", "id", n.Conn)
	n.wasActive = strings.TrimSpace(state) == "activated"
	n.upped = false
	if !n.wasActive {
		if out, err := n.Cmd.Run(ctx, "nmcli", "--wait", "30", "connection", "up", "id", n.Conn); err != nil {
			return "", fmt.Errorf("nmcli connection up %q: %v %s", n.Conn, err, strings.TrimSpace(out))
		}
		n.upped = true
	}
	dev, _ := n.Cmd.Run(ctx, "nmcli", "-g", "GENERAL.DEVICES", "connection", "show", "id", n.Conn)
	return strings.TrimSpace(dev), nil
}

func (n *NMConnection) Down(ctx context.Context) error {
	if !n.upped {
		return nil
	}
	n.upped = false
	if out, err := n.Cmd.Run(ctx, "nmcli", "connection", "down", "id", n.Conn); err != nil {
		return fmt.Errorf("nmcli connection down %q: %v %s", n.Conn, err, strings.TrimSpace(out))
	}
	return nil
}

// ---------------------------------------------------------------- order

// Deps are what Build needs to construct backends.
type Deps struct {
	ADB                ADB
	Cmd                Cmd
	Routes             RouteSource
	Skip               []string
	USBSerial          string
	USBFunction        string
	AllowChannelChange bool
}

// ValidName reports whether an order entry is known.
func ValidName(name string) bool {
	switch {
	case name == "usb-tether", name == "existing":
		return true
	case strings.HasPrefix(name, "nm:") && strings.TrimSpace(name[3:]) != "":
		return true
	}
	return false
}

// Build turns order names into backends; unknown names are skipped.
func Build(order []string, d Deps) []Backend {
	var out []Backend
	for _, name := range order {
		switch {
		case name == "usb-tether":
			out = append(out, &USBTether{ADB: d.ADB, Routes: d.Routes, Serial: d.USBSerial, Function: d.USBFunction, Skip: d.Skip})
		case name == "existing":
			out = append(out, &Existing{Routes: d.Routes, Skip: d.Skip})
		case strings.HasPrefix(name, "nm:"):
			if c := strings.TrimSpace(name[3:]); c != "" {
				out = append(out, &NMConnection{Conn: c, Cmd: d.Cmd, AllowChannelChange: d.AllowChannelChange})
			}
		}
	}
	return out
}
