package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// gatewayOptions describes the "share this computer's TetherX link over Wi-Fi" setup:
// a NetworkManager shared hotspot whose clients are forwarded into the TetherX TUN.
type gatewayOptions struct {
	conName  string
	iface    string
	ssid     string
	password string
	tunIface string
	dryRun   bool
}

// gatewayStep is one command the gateway needs; root marks commands that need sudo.
type gatewayStep struct {
	desc string
	root bool
	argv []string
}

// gatewayExec runs a command with the terminal attached. Tests replace it.
var gatewayExec = func(ctx context.Context, argv []string, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

// gatewayOutput runs a read-only command and returns its output. Tests replace it.
var gatewayOutput = func(ctx context.Context, argv []string) (string, error) {
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
	return string(out), err
}

var gatewayReadFile = os.ReadFile
var gatewayIsRoot = func() bool { return os.Geteuid() == 0 }

func cmdGateway(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		printGatewayUsage(stdout)
		return nil
	}
	action := args[0]
	fs := flag.NewFlagSet("gateway "+action, flag.ContinueOnError)
	fs.SetOutput(stderr)
	opts := gatewayOptions{}
	fs.StringVar(&opts.conName, "con", "Hotspot", "NetworkManager connection name")
	fs.StringVar(&opts.iface, "iface", "", "Wi-Fi interface (default: first Wi-Fi device)")
	fs.StringVar(&opts.ssid, "ssid", "LaptopTV", "Wi-Fi name, used only when creating the connection")
	fs.StringVar(&opts.password, "password", "", "Wi-Fi password, used only when creating the connection (8+ chars)")
	fs.StringVar(&opts.tunIface, "tun", "tetherx0", "TetherX TUN interface")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "Print the commands instead of running them")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	switch action {
	case "status":
		return gatewayStatus(ctx, opts, stdout)
	case "on":
		steps, err := gatewayOnSteps(ctx, opts)
		if err != nil {
			return err
		}
		if err := runGatewaySteps(ctx, steps, opts.dryRun, stdout, stderr); err != nil {
			return err
		}
		if !opts.dryRun {
			fmt.Fprintln(stdout, "Gateway on. TVs and consoles can join the Wi-Fi and use TetherX's internet.")
		}
		return nil
	case "off":
		steps := []gatewayStep{{
			desc: "Turn off the shared Wi-Fi (" + opts.conName + ")",
			argv: []string{"nmcli", "connection", "down", opts.conName},
		}}
		if err := runGatewaySteps(ctx, steps, opts.dryRun, stdout, stderr); err != nil {
			return err
		}
		if !opts.dryRun {
			fmt.Fprintln(stdout, "Gateway off. This computer's own TetherX link is unchanged.")
		}
		return nil
	default:
		printGatewayUsage(stderr)
		return fmt.Errorf("unknown gateway action %q", action)
	}
}

func printGatewayUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: tetherx gateway <on|off|status> [options]

Shares this computer's TetherX connection with TVs, consoles and other devices
over a Wi-Fi hotspot made by this computer. Never stops the TetherX daemon.

  on       Start the hotspot, enable forwarding, allow it through UFW
  off      Stop the hotspot only (forwarding and firewall rule are left as is)
  status   Show hotspot, forwarding and TUN state

Options:
  --con NAME        NetworkManager connection (default Hotspot)
  --iface DEV       Wi-Fi interface (default: first Wi-Fi device)
  --ssid NAME       Wi-Fi name when creating the connection (default LaptopTV)
  --password PASS   Wi-Fi password when creating the connection
  --tun DEV         TetherX TUN interface (default tetherx0)
  --dry-run         Print commands without running them
`)
}

func gatewayOnSteps(ctx context.Context, opts gatewayOptions) ([]gatewayStep, error) {
	iface := opts.iface
	if iface == "" {
		iface = detectWifiIface(ctx)
		if iface == "" {
			return nil, errors.New("no Wi-Fi interface found; pass --iface")
		}
	}
	var steps []gatewayStep

	if !nmConnectionExists(ctx, opts.conName) {
		if len(opts.password) < 8 {
			return nil, fmt.Errorf("connection %q does not exist; pass --password (8+ characters) to create it", opts.conName)
		}
		steps = append(steps,
			gatewayStep{
				desc: "Create the shared Wi-Fi " + opts.ssid + " on " + iface + " (2.4 GHz for TVs)",
				argv: []string{"nmcli", "connection", "add", "type", "wifi", "ifname", iface,
					"con-name", opts.conName, "autoconnect", "yes", "ssid", opts.ssid,
					"802-11-wireless.mode", "ap", "802-11-wireless.band", "bg",
					"ipv4.method", "shared", "ipv6.method", "ignore",
					"wifi-sec.key-mgmt", "wpa-psk", "wifi-sec.psk", opts.password},
			})
	}

	if !forwardingOn(iface, opts.tunIface) {
		steps = append(steps,
			gatewayStep{
				desc: "Keep IP forwarding on across reboots",
				root: true,
				argv: []string{"sh", "-c", "echo net.ipv4.ip_forward=1 > /etc/sysctl.d/99-tetherx-gateway.conf"},
			},
			gatewayStep{
				desc: "Turn on IP forwarding now",
				root: true,
				argv: []string{"sysctl", "-w", "net.ipv4.ip_forward=1"},
			})
	}

	if _, err := exec.LookPath("ufw"); err == nil {
		steps = append(steps, gatewayStep{
			desc: "Allow hotspot devices through the firewall to " + opts.tunIface + " (no-op if already allowed)",
			root: true,
			argv: []string{"ufw", "route", "allow", "in", "on", iface, "out", "on", opts.tunIface},
		})
	}

	if !nmConnectionActive(ctx, opts.conName) {
		steps = append(steps, gatewayStep{
			desc: "Start the shared Wi-Fi (" + opts.conName + ")",
			argv: []string{"nmcli", "connection", "up", opts.conName},
		})
	}
	return steps, nil
}

func runGatewaySteps(ctx context.Context, steps []gatewayStep, dryRun bool, stdout, stderr io.Writer) error {
	for _, s := range steps {
		argv := s.argv
		if s.root && !gatewayIsRoot() {
			argv = append([]string{"sudo"}, argv...)
		}
		fmt.Fprintf(stdout, "• %s\n  $ %s\n", s.desc, shellJoin(argv))
		if dryRun {
			continue
		}
		if err := gatewayExec(ctx, argv, stdout, stderr); err != nil {
			return fmt.Errorf("%s: %w", s.desc, err)
		}
	}
	return nil
}

func gatewayStatus(ctx context.Context, opts gatewayOptions, stdout io.Writer) error {
	active := "off"
	if out, err := gatewayOutput(ctx, []string{"nmcli", "-t", "-f", "NAME,DEVICE", "connection", "show", "--active"}); err == nil {
		for _, line := range strings.Split(out, "\n") {
			name, dev, _ := strings.Cut(line, ":")
			if name == opts.conName {
				active = "on (" + dev + ")"
			}
		}
	}
	if !nmConnectionExists(ctx, opts.conName) {
		active = "not set up"
	}
	dev := opts.iface
	if dev == "" {
		dev = detectWifiIface(ctx)
	}
	fwd := "off"
	if forwardingOn(dev, opts.tunIface) {
		fwd = "on"
	}
	tun := "missing (is TetherX connected?)"
	if _, err := gatewayReadFile("/sys/class/net/" + opts.tunIface + "/operstate"); err == nil {
		tun = "present"
	}
	clients := 0
	if out, err := gatewayOutput(ctx, []string{"ip", "-4", "neigh", "show", "nud", "reachable"}); err == nil {
		for _, line := range strings.Split(out, "\n") {
			if dev != "" && strings.Contains(line, " dev "+dev+" ") {
				clients++
			}
		}
	}
	fmt.Fprintf(stdout, "Shared Wi-Fi:   %s\n", active)
	fmt.Fprintf(stdout, "IP forwarding:  %s\n", fwd)
	fmt.Fprintf(stdout, "TetherX TUN:    %s (%s)\n", opts.tunIface, tun)
	fmt.Fprintf(stdout, "Active devices: %d\n", clients)
	return nil
}

func nmConnectionExists(ctx context.Context, name string) bool {
	out, err := gatewayOutput(ctx, []string{"nmcli", "-t", "-f", "NAME", "connection", "show"})
	if err != nil {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == name {
			return true
		}
	}
	return false
}

// nmConnectionActive avoids re-activating a running hotspot, which would drop its clients.
func nmConnectionActive(ctx context.Context, name string) bool {
	out, err := gatewayOutput(ctx, []string{"nmcli", "-t", "-f", "NAME", "connection", "show", "--active"})
	if err != nil {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == name {
			return true
		}
	}
	return false
}

func detectWifiIface(ctx context.Context) string {
	out, err := gatewayOutput(ctx, []string{"nmcli", "-t", "-f", "DEVICE,TYPE", "device"})
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		dev, typ, _ := strings.Cut(line, ":")
		if typ == "wifi" {
			return dev
		}
	}
	return ""
}

// forwardingOn reports whether packets can be forwarded from the hotspot into the TUN:
// either globally, or on both interfaces (NetworkManager shared mode and the TetherX
// daemon set it per interface).
func forwardingOn(wifi, tun string) bool {
	if strings.TrimSpace(readSysctl("/proc/sys/net/ipv4/ip_forward")) == "1" {
		return true
	}
	if wifi == "" || tun == "" {
		return false
	}
	return strings.TrimSpace(readSysctl("/proc/sys/net/ipv4/conf/"+wifi+"/forwarding")) == "1" &&
		strings.TrimSpace(readSysctl("/proc/sys/net/ipv4/conf/"+tun+"/forwarding")) == "1"
}

func readSysctl(path string) string {
	b, err := gatewayReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func shellJoin(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		if a == "" || strings.ContainsAny(a, " \t'\"$>&|;") {
			parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		} else {
			parts[i] = a
		}
	}
	return strings.Join(parts, " ")
}
