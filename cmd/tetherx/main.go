// Command tetherx provides the multicall CLI and daemon for TetherX USB tethering.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "tetherx: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stdout)
		return nil
	}

	switch args[0] {
	case "-h", "--help", "help":
		printUsage(stdout)
		return nil
	case "-v", "--version", "version":
		return cmdVersion(args[1:], stdout, stderr)
	case "daemon":
		return cmdDaemon(ctx, args[1:], stdout, stderr)
	case "up":
		return cmdUp(ctx, args[1:], stdout, stderr)
	case "down":
		return cmdDown(ctx, args[1:], stdout, stderr)
	case "bond":
		return cmdBond(ctx, args[1:], stdout, stderr)
	case "smooth":
		return cmdSmooth(ctx, args[1:], stdout, stderr)
	case "pair":
		return cmdPair(ctx, args[1:], stdout, stderr)
	case "activate":
		return cmdActivate(ctx, args[1:], stdout, stderr)
	case "license":
		return cmdLicense(ctx, args[1:], stdout, stderr)
	case "status":
		return cmdStatus(ctx, args[1:], stdout, stderr)
	case "devices":
		return cmdDevices(ctx, args[1:], stdout, stderr)
	case "forward":
		return cmdForward(ctx, args[1:], stdout, stderr)
	case "logs":
		return cmdLogs(ctx, args[1:], stdout, stderr)
	case "doctor":
		return cmdDoctor(ctx, args[1:], stdout, stderr)
	case "setup-linux":
		return cmdSetupLinux(ctx, args[1:], stdout, stderr)
	case "install-desktop":
		return cmdInstallDesktop(ctx, args[1:], stdout, stderr)
	case "open":
		return cmdOpen(ctx, args[1:], stdout, stderr)
	case "gateway":
		return cmdGateway(ctx, args[1:], stdout, stderr)
	case "data":
		return cmdData(ctx, args[1:], stdout, stderr)
	case "failover":
		return cmdFailover(ctx, args[1:], stdout, stderr)
	case "latency-test", "lag-test":
		return cmdLatencyTest(ctx, args[1:], stdout, stderr)
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `TetherX - Clean-room USB Tethering & Reverse Tethering

Usage:
  tetherx <command> [options]

Commands:
  daemon [--system] [--config PATH]          Run TetherX daemon, proxies, and Web UI
  up [serial] [--mode M] [--transport T]     Connect/wake Android device (M=both|forward|reverse|lan, T=auto|adb|aoa|wifi)
  down [serial]                              Disconnect active device session(s)
  bond [auto|spread|off|status]              [Pro] Use all connected phones (auto: spill over when the primary is saturated)
  smooth [on|off|status]                     Smooth mode: keep calls/games snappy while streaming/downloading
  pair <code | tetherx://pair?...>         [Pro] Pair a phone for No-USB Wireless mode
  activate <TXPRO-1...>                      Activate TetherX Pro offline license key
  license                                    Show active TetherX edition and license status
  status [--json]                            Show active sessions, primary uplink, and throughput
  devices [--json]                           List detected Android devices and transport status
  forward <serial> <localPort:remotePort>    Forward a local TCP port to a device over Virtual LAN
  logs [--limit N] [--follow]                Show recent DNS query/block logs and daemon events
  doctor [--recover]                         Diagnose host networking/ADB/TUN and recover stale state
  setup-linux                                Install/inspect Linux systemd, udev, and PolicyKit setup
  install-desktop [--bin PATH] [--dry-run]   Install desktop app launcher, icon, and user systemd service
  open [--no-browser]                        Start daemon if needed and open TetherX desktop window
  gateway <on|off|status> [--dry-run]        Share this computer's TetherX link with TVs/consoles over Wi-Fi
  data [status|set|reset] [--json]           Data budget: usage per phone / hotspot client, caps, alerts
  failover <on|off|status|test> [--json]     Backup internet when no phone returns (test = dry-run plan)
  latency-test [--duration 20s] [--download-only|--upload-only] [--max-mb N] [--json]
                                             Lag under load: idle vs loaded latency, bufferbloat grade
  version [--json]                           Print version, git revision, dirty flag, and build time

Global / Client Flags:
  --system                                   Use system-wide daemon paths (/run/tetherx/tetherx.sock)
  --socket PATH                              Override control Unix socket path (env TETHERX_SOCKET)
  --api ADDR                                 Use the Web API at ADDR, e.g. 127.0.0.1:17420 (env TETHERX_API)

Without --socket/--api the CLI tries, in order: your user daemon socket
(/run/user/UID/tetherx.sock), the system socket (/run/tetherx/tetherx.sock),
then the Web API at webui_addr from /etc/tetherx/config.toml (default 127.0.0.1:17420).
`)
}
