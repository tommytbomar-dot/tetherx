package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/control"
	"github.com/tetherx/tetherx/internal/desktopproxy"
	"github.com/tetherx/tetherx/internal/dns"
	"github.com/tetherx/tetherx/internal/license"
	"github.com/tetherx/tetherx/internal/netmgr"
	"github.com/tetherx/tetherx/internal/netstack"
	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/transport"
	"github.com/tetherx/tetherx/internal/transport/aoa"
	"github.com/tetherx/tetherx/internal/transport/wireless"
	"github.com/tetherx/tetherx/packaging"
)

type cliTestLink struct {
	net.Conn
	kind   transport.Kind
	serial string
}

func (l *cliTestLink) Kind() transport.Kind { return l.kind }
func (l *cliTestLink) Serial() string       { return l.serial }

func TestCLIHelpAndCommandsAgainstControlServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. Verify --help prints all subcommands cleanly.
	var outBuf, errBuf bytes.Buffer
	if err := run(ctx, []string{"--help"}, &outBuf, &errBuf); err != nil {
		t.Fatalf("--help failed: %v", err)
	}
	helpText := outBuf.String()
	for _, sub := range []string{"daemon", "up", "down", "pair", "status", "devices", "forward", "logs", "doctor", "setup-linux", "install-desktop", "open"} {
		if !strings.Contains(helpText, sub) {
			t.Fatalf("--help missing subcommand %q:\n%s", sub, helpText)
		}
	}

	// 2. Start a real control.Server + mock session on a temp Unix socket.
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "tetherx.sock")
	cfgPath := filepath.Join(dir, "config.toml")
	cfg := config.Default()
	cfg.Control.WebUIAddr = "127.0.0.1:0"
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	leases, err := config.NewLeaseStore(filepath.Join(dir, "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(leases)

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	go func() {
		var wmu sync.Mutex
		var wbuf bytes.Buffer
		send := func(f proto.Frame) {
			wmu.Lock()
			defer wmu.Unlock()
			wbuf.Reset()
			_ = proto.EncodeFrame(&wbuf, f)
			_, _ = c2.Write(wbuf.Bytes())
		}
		for {
			f, err := proto.DecodeFrame(c2)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, _ := proto.DecodeHello(f.Payload)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:  proto.Version,
					DeviceID: hp.DeviceID,
					Mode:     hp.Mode,
					IPv4:     hp.IPv4,
					IPv6:     hp.IPv6,
					MTU:      hp.MTU,
					Status:   "ok",
				})
				send(ack)
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				send(proto.EncodePing(proto.TypePong, ts))
			case proto.TypeTCPOpen:
				send(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{StatusCode: 0, InitialWindow: proto.InitialWindow}))
			case proto.TypeTCPData:
				send(proto.EncodeTCPWindow(f.StreamID, uint32(len(f.Payload))))
				send(proto.Frame{Type: proto.TypeTCPData, StreamID: f.StreamID, Payload: append([]byte("fwd:"), f.Payload...)})
			case proto.TypeTCPClose:
				flags, _ := proto.DecodeTCPClose(f.Payload)
				send(proto.EncodeTCPClose(f.StreamID, flags))
			case proto.TypeControl:
				cp, _ := proto.DecodeControl(f.Payload)
				ack, _ := proto.EncodeControl(proto.ControlPayload{Mode: cp.Mode, Status: "applied"})
				send(ack)
			}
		}
	}()

	sess := session.New(&cliTestLink{Conn: c1, kind: transport.KindADB, serial: "TETHERX-TEST01"}, session.Options{
		DeviceID:          "TETHERX-TEST01",
		DeviceName:        "Pixel 10 Pro XL",
		Mode:              "both",
		KeepaliveInterval: 100 * time.Millisecond,
		DeadTimeout:       2 * time.Second,
		HandshakeTimeout:  2 * time.Second,
	})
	if err := mgr.Register(sess); err != nil {
		t.Fatal(err)
	}
	go func() { _ = sess.Start(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !sess.Stats().Connected {
		time.Sleep(5 * time.Millisecond)
	}

	dnsSrv, err := dns.NewServer(cfg.DNS, nil)
	if err != nil {
		t.Fatal(err)
	}

	var upCalled, downCalled string
	ctrl := control.NewServer(control.Options{
		WebUIAddr:  "127.0.0.1:0",
		SocketPath: sockPath,
		ConfigPath: cfgPath,
		Config:     cfg,
		Manager:    mgr,
		DNS:        dnsSrv,
		Up: func(_ context.Context, req control.UpRequest) error {
			upCalled = req.Serial + ":" + req.Mode + ":" + req.Transport
			return nil
		},
		Down: func(_ context.Context, serial string) error {
			downCalled = serial
			return nil
		},
		ListDevices: func(_ context.Context) ([]control.DeviceSummary, error) {
			return []control.DeviceSummary{{
				Serial:    "TETHERX-TEST01",
				State:     "device",
				Transport: transport.KindADB,
				Connected: true,
				IPv4:      "10.214.0.10",
			}}, nil
		},
		Logs: func(limit int) []control.LogEntry {
			return []control.LogEntry{{Timestamp: time.Now(), Level: "info", Message: "daemon started"}}
		},
	})
	if err := ctrl.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()

	// 3. Test status --json
	outBuf.Reset()
	errBuf.Reset()
	if err := run(ctx, []string{"status", "--json", "--socket", sockPath}, &outBuf, &errBuf); err != nil {
		t.Fatalf("status --json failed: %v stderr=%s", err, errBuf.String())
	}
	var st control.TelemetryFrame
	if err := json.Unmarshal(outBuf.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal status --json: %v", err)
	}
	if st.Primary != "TETHERX-TEST01" {
		t.Fatalf("expected primary TETHERX-TEST01, got %q", st.Primary)
	}

	// 3b. bond status shows each phone's health, recent drops, and the primary.
	outBuf.Reset()
	if err := run(ctx, []string{"bond", "status", "--socket", sockPath}, &outBuf, &errBuf); err != nil {
		t.Fatalf("bond status failed: %v stderr=%s", err, errBuf.String())
	}
	if out := outBuf.String(); !strings.Contains(out, "Pixel 10 Pro XL") || !strings.Contains(out, "health 100%") ||
		!strings.Contains(out, "0 drops/10m") || !strings.Contains(out, "[primary]") {
		t.Fatalf("bond status output missing health/drops/primary:\n%s", out)
	}

	// 4. Test up, down, devices, logs
	outBuf.Reset()
	if err := run(ctx, []string{"up", "TETHERX-TEST01", "--mode", "forward", "--transport", "adb", "--socket", sockPath}, &outBuf, &errBuf); err != nil {
		t.Fatalf("up failed: %v", err)
	}
	if upCalled != "TETHERX-TEST01:forward:adb" {
		t.Fatalf("unexpected up call: %q", upCalled)
	}

	outBuf.Reset()
	if err := run(ctx, []string{"down", "TETHERX-TEST01", "--socket", sockPath}, &outBuf, &errBuf); err != nil {
		t.Fatalf("down failed: %v", err)
	}
	if downCalled != "TETHERX-TEST01" {
		t.Fatalf("unexpected down call: %q", downCalled)
	}

	outBuf.Reset()
	if err := run(ctx, []string{"devices", "--socket", sockPath}, &outBuf, &errBuf); err != nil {
		t.Fatalf("devices failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "TETHERX-TEST01") {
		t.Fatalf("devices output missing serial: %s", outBuf.String())
	}

	outBuf.Reset()
	if err := run(ctx, []string{"logs", "--socket", sockPath}, &outBuf, &errBuf); err != nil {
		t.Fatalf("logs failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "daemon started") {
		t.Fatalf("logs output missing entry: %s", outBuf.String())
	}

	// 5. Test forward over control tunnel
	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	localPort := probeLn.Addr().(*net.TCPAddr).Port
	_ = probeLn.Close()

	fwdCtx, fwdCancel := context.WithCancel(ctx)
	fwdDone := make(chan error, 1)
	go func() {
		var fOut, fErr bytes.Buffer
		fwdDone <- run(fwdCtx, []string{"forward", "--socket", sockPath, "TETHERX-TEST01", strconv.Itoa(localPort) + ":8022"}, &fOut, &fErr)
	}()

	var fc net.Conn
	listenAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort))
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) {
		fc, err = net.DialTimeout("tcp", listenAddr, 100*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		fwdCancel()
		t.Fatalf("dial forwarded port %s: %v", listenAddr, err)
	}
	_, _ = io.WriteString(fc, "ping")
	buf := make([]byte, 32)
	n, err := fc.Read(buf)
	if err != nil {
		t.Fatalf("read forwarded connection: %v", err)
	}
	if string(buf[:n]) != "fwd:ping" {
		t.Fatalf("forward data mismatch: got %q", string(buf[:n]))
	}
	_ = fc.Close()
	fwdCancel()
	if err := <-fwdDone; err != nil {
		t.Fatalf("forward exited with error: %v", err)
	}

	// 6. Test doctor --recover (including stale netstate.json recovery via --runtime-dir) and setup-linux
	staleNetState := filepath.Join(dir, "netstate.json")
	if err := os.WriteFile(staleNetState, []byte(`{"stale":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Passing --state-dir alone must NOT redirect NetStateFile into StateDir (consistent with cmdDaemon).
	stateOnlyDir := filepath.Join(dir, "state-only")
	if err := os.MkdirAll(stateOnlyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stateOnlyNetState := filepath.Join(stateOnlyDir, "netstate.json")
	if err := os.WriteFile(stateOnlyNetState, []byte(`{"stale":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	outBuf.Reset()
	if err := run(ctx, []string{"doctor", "--recover", "--runtime-dir", dir, "--state-dir", stateOnlyDir, "--socket", sockPath, "--config", cfgPath}, &outBuf, &errBuf); err != nil {
		t.Fatalf("doctor --recover failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "config") || !strings.Contains(outBuf.String(), "restored host routes/DNS") {
		t.Fatalf("doctor output missing expected checks/recovery: %s", outBuf.String())
	}
	if _, err := os.Stat(staleNetState); !os.IsNotExist(err) {
		t.Fatalf("expected stale netstate.json in runtime-dir to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(stateOnlyNetState); err != nil {
		t.Fatalf("expected --state-dir alone not to touch StateDir/netstate.json, stat err=%v", err)
	}
	_ = os.Remove(stateOnlyNetState)

	if !strings.Contains(string(packaging.SystemdService), "RuntimeDirectoryPreserve=yes") {
		t.Fatal("embedded tetherx.service missing RuntimeDirectoryPreserve=yes")
	}

	outBuf.Reset()
	if err := run(ctx, []string{"setup-linux", "--dry-run", "--bin", "/tmp/custom-tetherx"}, &outBuf, &errBuf); err != nil {
		t.Fatalf("setup-linux --dry-run failed: %v", err)
	}
	dryOut := outBuf.String()
	for _, want := range []string{"tetherx.service", "99-tetherx.rules", "49-tetherx.rules", "sudo install -m 0755", "/tmp/custom-tetherx", "18d1", "CAP_NET_ADMIN"} {
		if !strings.Contains(dryOut, want) {
			t.Fatalf("setup-linux --dry-run output missing %q:\n%s", want, dryOut)
		}
	}

	if os.Geteuid() != 0 {
		outBuf.Reset()
		if err := run(ctx, []string{"setup-linux"}, &outBuf, &errBuf); err == nil {
			t.Fatal("expected setup-linux without --dry-run to return privilege error as non-root")
		}
		if !strings.Contains(outBuf.String(), "sudo ") {
			t.Fatalf("expected non-root setup-linux to still print sudo commands:\n%s", outBuf.String())
		}
	}

	// Verify root install path into an isolated RootDir.
	rootDir := t.TempDir()
	fakeBin := filepath.Join(dir, "tetherx-bin")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	outBuf.Reset()
	if err := runSetupLinux(setupLinuxOptions{
		BinPath: fakeBin,
		Euid:    0,
		RootDir: rootDir,
	}, &outBuf); err != nil {
		t.Fatalf("runSetupLinux root install failed: %v", err)
	}
	for _, rel := range []string{
		"usr/local/bin/tetherx",
		"etc/udev/rules.d/99-tetherx.rules",
		"etc/polkit-1/rules.d/49-tetherx.rules",
		"etc/systemd/system/tetherx.service",
	} {
		if _, err := os.Stat(filepath.Join(rootDir, rel)); err != nil {
			t.Fatalf("expected installed file %s: %v", rel, err)
		}
	}

	// Verify runSetupLinux migrates legacy plaintext-DNS / auto-proxy /etc/tetherx/config.toml
	// to encrypted-only DNS + mask_user_agent=true while preserving unrelated custom fields.
	etcCfgPath := filepath.Join(rootDir, "etc/tetherx/config.toml")
	legacyTOML := `
[transport]
preferred = "adb"

[network]
mode = "forward"
mtu = 1420
mask_user_agent = false

[proxy]
socks5_addr = "127.0.0.1:1080"
auto_system_proxy = true

[dns]
mode = "auto"
upstreams = ["https://1.1.1.1/dns-query", "udp://1.1.1.1:53", "9.9.9.9:53"]
`
	if err := os.MkdirAll(filepath.Dir(etcCfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(etcCfgPath, []byte(legacyTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	outBuf.Reset()
	if err := runSetupLinux(setupLinuxOptions{
		BinPath: fakeBin,
		Euid:    0,
		RootDir: rootDir,
	}, &outBuf); err != nil {
		t.Fatalf("runSetupLinux config migration run failed: %v", err)
	}
	migrated, err := config.Load(etcCfgPath)
	if err != nil {
		t.Fatalf("load migrated config: %v", err)
	}
	if migrated.Transport.Preferred != "adb" || migrated.Network.MTU != 1420 {
		t.Fatalf("unrelated user config fields changed during migration: %+v", migrated)
	}
	if !migrated.Network.MaskUserAgent {
		t.Fatalf("expected MaskUserAgent migrated to true, got false")
	}
	if migrated.Proxy.AutoSystemProxy {
		t.Fatalf("expected AutoSystemProxy migrated to false, got true")
	}
	for _, u := range migrated.DNS.Upstreams {
		if strings.HasPrefix(u, "udp://") || strings.HasPrefix(u, "tcp://") || strings.Contains(u, "9.9.9.9") {
			t.Fatalf("expected plaintext DNS upstreams removed, got %v", migrated.DNS.Upstreams)
		}
	}
}

func newMockDesktopProxyForTest(t *testing.T, statePath string) (*desktopproxy.Manager, *map[string]string) {
	t.Helper()
	var mu sync.Mutex
	vals := map[string]string{
		"org.gnome.system.proxy mode":         "'none'",
		"org.gnome.system.proxy ignore-hosts": "['localhost', '127.0.0.0/8', '::1']",
		"org.gnome.system.proxy.http host":    "''",
		"org.gnome.system.proxy.http port":    "8080",
		"org.gnome.system.proxy.https host":   "''",
		"org.gnome.system.proxy.https port":   "0",
		"org.gnome.system.proxy.socks host":   "''",
		"org.gnome.system.proxy.socks port":   "0",
	}
	dp := desktopproxy.New(statePath, func(_ context.Context, name string, args ...string) (string, error) {
		if name != "gsettings" || len(args) < 3 {
			return "", fmt.Errorf("unexpected cmd %s %v", name, args)
		}
		key := args[1] + " " + args[2]
		mu.Lock()
		defer mu.Unlock()
		switch args[0] {
		case "writable":
			return "true\n", nil
		case "get":
			return vals[key] + "\n", nil
		case "set":
			vals[key] = args[3]
			return "", nil
		default:
			return "", fmt.Errorf("unknown gsettings op %s", args[0])
		}
	})
	return dp, &vals
}

func TestDaemonWithMockADBAndProxies(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Ensure daemon test uses an in-memory mock gsettings manager rather than host GNOME.
	origDPFn := newDesktopProxyFn
	var lastDP *desktopproxy.Manager
	newDesktopProxyFn = func(statePath string, _ desktopproxy.RunFunc) *desktopproxy.Manager {
		dp, _ := newMockDesktopProxyForTest(t, statePath)
		lastDP = dp
		return dp
	}
	t.Cleanup(func() { newDesktopProxyFn = origDPFn })

	// Start in-process mock ADB server speaking host:track-devices + localabstract:tetherx.
	adbLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer adbLn.Close()

	go func() {
		for {
			c, err := adbLn.Accept()
			if err != nil {
				return
			}
			go serveMockADBConn(ctx, c)
		}
	}()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	sockPath := filepath.Join(dir, "daemon.sock")
	cfg := config.Default()
	cfg.Proxy.Socks5Addr = "127.0.0.1:0"
	cfg.Proxy.HTTPAddr = "127.0.0.1:0"
	cfg.Proxy.AutoSystemProxy = true
	cfg.Control.WebUIAddr = "127.0.0.1:0"
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	daemonCtx, daemonCancel := context.WithCancel(ctx)
	daemonDone := make(chan error, 1)
	go func() {
		var out, errOut bytes.Buffer
		daemonDone <- run(daemonCtx, []string{"daemon", "--config", cfgPath, "--socket", sockPath, "--runtime-dir", dir, "--state-dir", dir, "--adb", adbLn.Addr().String()}, &out, &errOut)
	}()

	// Poll status until mock ADB device connects over TX v1.
	var st control.TelemetryFrame
	dl := time.Now().Add(5 * time.Second)
	for time.Now().Before(dl) {
		var out, errOut bytes.Buffer
		if err := run(ctx, []string{"status", "--json", "--socket", sockPath}, &out, &errOut); err == nil {
			if json.Unmarshal(out.Bytes(), &st) == nil && st.Primary == "MOCKADB1" && len(st.Sessions) == 1 && st.Sessions[0].Connected {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if st.Primary != "MOCKADB1" {
		daemonCancel()
		t.Fatalf("daemon did not connect MOCKADB1: %+v", st)
	}
	if os.Geteuid() != 0 && !hasCapNetAdmin() {
		if st.TUN.Available || !strings.Contains(st.TUN.Reason, "unprivileged proxy mode") {
			daemonCancel()
			t.Fatalf("expected unprivileged TUN status, got %+v", st.TUN)
		}
		if !st.SystemProxy.Available || !st.SystemProxy.Active {
			daemonCancel()
			t.Fatalf("expected mocked GNOME desktop proxy active in forward mode, got %+v", st.SystemProxy)
		}
	}
	_ = lastDP

	// Verify SOCKS5 proxy bound by daemon works end-to-end.
	sc, err := net.DialTimeout("tcp", st.Proxy.Socks5Addr, 2*time.Second)
	if err != nil {
		daemonCancel()
		t.Fatalf("dial daemon SOCKS5 %q: %v", st.Proxy.Socks5Addr, err)
	}
	_, _ = sc.Write([]byte{0x05, 0x01, 0x00})
	var m [2]byte
	_, _ = io.ReadFull(sc, m[:])
	_, _ = sc.Write([]byte{0x05, 0x01, 0x00, 0x01, 93, 184, 216, 34, 0x00, 0x50})
	var rep [10]byte
	if _, err := io.ReadFull(sc, rep[:]); err != nil || rep[1] != 0x00 {
		_ = sc.Close()
		daemonCancel()
		t.Fatalf("SOCKS5 connect reply failed: %x err=%v", rep, err)
	}
	_, _ = io.WriteString(sc, "hello-daemon")
	rb := make([]byte, 32)
	rn, err := sc.Read(rb)
	_ = sc.Close()
	if err != nil || string(rb[:rn]) != "adb:hello-daemon" {
		daemonCancel()
		t.Fatalf("daemon SOCKS5 echo mismatch: %q err=%v", string(rb[:rn]), err)
	}

	// Verify Web UI POST /api/mode updates TelemetryFrame.Mode persistently with active primary session.
	postMode := func(payload string) control.TelemetryFrame {
		resp, err := http.Post("http://"+st.Proxy.WebUIAddr+"/api/mode", "application/json", strings.NewReader(payload))
		if err != nil {
			daemonCancel()
			t.Fatalf("POST /api/mode %s: %v", payload, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			daemonCancel()
			t.Fatalf("POST /api/mode %s status=%d", payload, resp.StatusCode)
		}
		var out control.TelemetryFrame
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			daemonCancel()
			t.Fatalf("decode POST /api/mode: %v", err)
		}
		return out
	}

	// 1. Toggle primary session to "reverse" via global serial="" (like Web UI header toggle).
	afterRev := postMode(`{"serial":"","mode":"reverse"}`)
	if afterRev.Mode != "reverse" || afterRev.Config.Network.Mode != "reverse" {
		daemonCancel()
		t.Fatalf("expected immediate mode=reverse after POST /api/mode, got mode=%q cfg=%q", afterRev.Mode, afterRev.Config.Network.Mode)
	}
	var statusAfterRev control.TelemetryFrame
	var out, errOut bytes.Buffer
	if err := run(ctx, []string{"status", "--json", "--socket", sockPath}, &out, &errOut); err != nil {
		daemonCancel()
		t.Fatalf("status after reverse failed: %v", err)
	}
	_ = json.Unmarshal(out.Bytes(), &statusAfterRev)
	if statusAfterRev.Mode != "reverse" || statusAfterRev.Primary != "" {
		daemonCancel()
		t.Fatalf("mode snapped back or primary not cleared in reverse: mode=%q primary=%q", statusAfterRev.Mode, statusAfterRev.Primary)
	}
	if statusAfterRev.SystemProxy.Active {
		daemonCancel()
		t.Fatalf("expected desktop proxy disabled in reverse mode, got %+v", statusAfterRev.SystemProxy)
	}

	// 2. Toggle back to "both" via serial="" and verify primary recovers.
	afterBoth := postMode(`{"serial":"","mode":"both"}`)
	if afterBoth.Mode != "both" || afterBoth.Primary != "MOCKADB1" {
		daemonCancel()
		t.Fatalf("expected mode=both and primary=MOCKADB1 after toggle back, got mode=%q primary=%q", afterBoth.Mode, afterBoth.Primary)
	}

	// 3. Explicit per-device mode change on primary session also keeps TelemetryFrame.Mode synchronized.
	afterFwd := postMode(`{"serial":"MOCKADB1","mode":"forward"}`)
	if afterFwd.Mode != "forward" || afterFwd.Config.Network.Mode != "forward" || len(afterFwd.Sessions) == 0 || afterFwd.Sessions[0].Mode != "forward" {
		daemonCancel()
		t.Fatalf("expected synchronized mode=forward, got mode=%q cfg=%q sessions=%+v", afterFwd.Mode, afterFwd.Config.Network.Mode, afterFwd.Sessions)
	}

	daemonCancel()
	if err := <-daemonDone; err != nil {
		t.Fatalf("daemon exited with error: %v", err)
	}
}

func serveMockADBConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	readCmd := func() (string, error) {
		var hdr [4]byte
		if _, err := io.ReadFull(conn, hdr[:]); err != nil {
			return "", err
		}
		n, err := strconv.ParseUint(string(hdr[:]), 16, 16)
		if err != nil {
			return "", err
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(conn, b); err != nil {
			return "", err
		}
		return string(b), nil
	}

	cmd, err := readCmd()
	if err != nil {
		return
	}
	switch cmd {
	case "host:track-devices":
		_, _ = io.WriteString(conn, "OKAY")
		line := "MOCKADB1\tdevice\n"
		_, _ = fmt.Fprintf(conn, "%04x%s", len(line), line)
		var drain [16]byte
		for {
			if _, err := conn.Read(drain[:]); err != nil {
				return
			}
		}
	case "host:transport:MOCKADB1":
		_, _ = io.WriteString(conn, "OKAY")
		sub, err := readCmd()
		if err != nil || sub != "localabstract:tetherx" {
			return
		}
		_, _ = io.WriteString(conn, "OKAY")
		var wmu sync.Mutex
		var wbuf bytes.Buffer
		send := func(f proto.Frame) {
			wmu.Lock()
			defer wmu.Unlock()
			wbuf.Reset()
			_ = proto.EncodeFrame(&wbuf, f)
			_, _ = conn.Write(wbuf.Bytes())
		}
		for {
			f, err := proto.DecodeFrame(conn)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, _ := proto.DecodeHello(f.Payload)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:    proto.Version,
					DeviceID:   hp.DeviceID,
					DeviceName: "MockADB",
					Mode:       hp.Mode,
					IPv4:       hp.IPv4,
					IPv6:       hp.IPv6,
					MTU:        hp.MTU,
					Status:     "ok",
				})
				send(ack)
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				send(proto.EncodePing(proto.TypePong, ts))
			case proto.TypeTCPOpen:
				send(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{StatusCode: 0, InitialWindow: proto.InitialWindow}))
			case proto.TypeTCPData:
				send(proto.EncodeTCPWindow(f.StreamID, uint32(len(f.Payload))))
				send(proto.Frame{Type: proto.TypeTCPData, StreamID: f.StreamID, Payload: append([]byte("adb:"), f.Payload...)})
			case proto.TypeTCPClose:
				flags, _ := proto.DecodeTCPClose(f.Payload)
				send(proto.EncodeTCPClose(f.StreamID, flags))
			case proto.TypeControl:
				cp, _ := proto.DecodeControl(f.Payload)
				ack, _ := proto.EncodeControl(proto.ControlPayload{Mode: cp.Mode, Status: "applied"})
				send(ack)
			}
		}
	}
}

type fakeNetMgrBackend struct {
	defaultV4 *netmgr.RouteSpec
	dnsActive bool
}

func (f *fakeNetMgrBackend) GetDefaultRoute(family int) (*netmgr.RouteSpec, error) {
	if family == 4 && f.defaultV4 != nil {
		cp := *f.defaultV4
		return &cp, nil
	}
	return nil, nil
}
func (f *fakeNetMgrBackend) SetDefaultRoute(r netmgr.RouteSpec) error {
	if r.Family == 4 {
		cp := r
		f.defaultV4 = &cp
	}
	return nil
}
func (f *fakeNetMgrBackend) DeleteRoute(r netmgr.RouteSpec) error {
	if r.Family == 4 && f.defaultV4 != nil && f.defaultV4.LinkName == r.LinkName {
		f.defaultV4 = nil
	}
	return nil
}
func (f *fakeNetMgrBackend) DetectDNSBackend() string { return "resolv.conf" }
func (f *fakeNetMgrBackend) SnapshotDNS(ifName string) (netmgr.DNSSnapshot, error) {
	return netmgr.DNSSnapshot{Backend: "resolv.conf", Interface: ifName, ResolvConfRaw: "nameserver 1.1.1.1\n"}, nil
}
func (f *fakeNetMgrBackend) ApplyDNS(string, []netip.Addr) error { f.dnsActive = true; return nil }
func (f *fakeNetMgrBackend) RestoreDNS(netmgr.DNSSnapshot) error { f.dnsActive = false; return nil }

func TestUpDeviceSyncsGatewayOnExistingSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	dir := t.TempDir()
	leases, err := config.NewLeaseStore(filepath.Join(dir, "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(leases)

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	go func() {
		var wmu sync.Mutex
		var wbuf bytes.Buffer
		send := func(f proto.Frame) {
			wmu.Lock()
			defer wmu.Unlock()
			wbuf.Reset()
			_ = proto.EncodeFrame(&wbuf, f)
			_, _ = c2.Write(wbuf.Bytes())
		}
		for {
			f, err := proto.DecodeFrame(c2)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, _ := proto.DecodeHello(f.Payload)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:  proto.Version,
					DeviceID: hp.DeviceID,
					Mode:     hp.Mode,
					IPv4:     hp.IPv4,
					IPv6:     hp.IPv6,
					MTU:      hp.MTU,
					Status:   "ok",
				})
				send(ack)
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				send(proto.EncodePing(proto.TypePong, ts))
			case proto.TypeControl:
				cp, _ := proto.DecodeControl(f.Payload)
				ack, _ := proto.EncodeControl(proto.ControlPayload{Mode: cp.Mode, Status: "applied"})
				send(ack)
			}
		}
	}()

	sess := session.New(&cliTestLink{Conn: c1, kind: transport.KindADB, serial: "SER1"}, session.Options{
		DeviceID:          "SER1",
		Mode:              "reverse",
		KeepaliveInterval: 100 * time.Millisecond,
		DeadTimeout:       2 * time.Second,
		HandshakeTimeout:  2 * time.Second,
	})
	if err := mgr.Register(sess); err != nil {
		t.Fatal(err)
	}
	go func() { _ = sess.Start(ctx) }()
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && !sess.Stats().Connected {
		time.Sleep(5 * time.Millisecond)
	}
	if !sess.Stats().Connected {
		t.Fatal("session did not connect")
	}

	cfg := config.Default()
	stackCfg, err := buildNetstackConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dnsSrv, err := dns.NewServer(cfg.DNS, nil)
	if err != nil {
		t.Fatal(err)
	}
	stk, err := netstack.New(stackCfg, mgr, dnsSrv)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()

	fb := &fakeNetMgrBackend{defaultV4: &netmgr.RouteSpec{Family: 4, Dst: "0.0.0.0/0", Gateway: "192.168.1.1", LinkName: "wlan0"}}
	nm := netmgr.New(filepath.Join(dir, "netstate.json"), fb)
	d := newDaemonRuntime(cfg, config.Paths{NetStateFile: filepath.Join(dir, "netstate.json")}, mgr, stk, dnsSrv, nm, nil, stackCfg, "")
	d.tunName = "tetherx0"

	// Switch existing session from reverse -> forward via upDevice: gateway must enable.
	if err := d.upDevice(ctx, control.UpRequest{Serial: "SER1", Mode: "forward"}); err != nil {
		t.Fatalf("upDevice(forward) failed: %v", err)
	}
	if !nm.Active() || !fb.dnsActive || fb.defaultV4 == nil || fb.defaultV4.LinkName != "tetherx0" {
		t.Fatalf("expected gateway active on tetherx0 after upDevice(forward), active=%v dns=%v route=%+v", nm.Active(), fb.dnsActive, fb.defaultV4)
	}

	// Switch existing session from forward -> reverse via upDevice: gateway must disable and restore wlan0.
	if err := d.upDevice(ctx, control.UpRequest{Serial: "SER1", Mode: "reverse"}); err != nil {
		t.Fatalf("upDevice(reverse) failed: %v", err)
	}
	if nm.Active() || fb.dnsActive || fb.defaultV4 == nil || fb.defaultV4.LinkName != "wlan0" {
		t.Fatalf("expected gateway disabled and wlan0 restored after upDevice(reverse), active=%v dns=%v route=%+v", nm.Active(), fb.dnsActive, fb.defaultV4)
	}
}

func serveMockAOAPeer(c2 net.Conn) {
	var wmu sync.Mutex
	var wbuf bytes.Buffer
	send := func(f proto.Frame) {
		wmu.Lock()
		defer wmu.Unlock()
		wbuf.Reset()
		_ = proto.EncodeFrame(&wbuf, f)
		_, _ = c2.Write(wbuf.Bytes())
	}
	for {
		f, err := proto.DecodeFrame(c2)
		if err != nil {
			return
		}
		switch f.Type {
		case proto.TypeHello:
			hp, _ := proto.DecodeHello(f.Payload)
			ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
				Version:    proto.Version,
				DeviceID:   hp.DeviceID,
				DeviceName: "MockAOA",
				Mode:       hp.Mode,
				IPv4:       hp.IPv4,
				IPv6:       hp.IPv6,
				MTU:        hp.MTU,
				Status:     "ok",
			})
			send(ack)
		case proto.TypePing:
			ts, _ := proto.DecodePing(f.Payload)
			send(proto.EncodePing(proto.TypePong, ts))
		case proto.TypeControl:
			cp, _ := proto.DecodeControl(f.Payload)
			ack, _ := proto.EncodeControl(proto.ControlPayload{Mode: cp.Mode, Status: "applied"})
			send(ack)
		}
	}
}

func TestDaemonAOAPolicyAndUpWiring(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	dir := t.TempDir()
	leases, err := config.NewLeaseStore(filepath.Join(dir, "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(leases)
	cfg := config.Default() // Preferred="auto", AOAAutoSwitch=false
	stackCfg, err := buildNetstackConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dnsSrv, err := dns.NewServer(cfg.DNS, nil)
	if err != nil {
		t.Fatal(err)
	}
	stk, err := netstack.New(stackCfg, mgr, dnsSrv)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()

	d := newDaemonRuntime(cfg, config.Paths{NetStateFile: filepath.Join(dir, "netstate.json")}, mgr, stk, dnsSrv, nil, nil, stackCfg, "")

	var aoaConnectCalls int
	var aoaMu sync.Mutex
	aoaSupported := false
	d.aoaSupportedFn = func() bool {
		aoaMu.Lock()
		defer aoaMu.Unlock()
		return aoaSupported
	}
	d.aoaConnectFn = func(_ context.Context, serial string) (transport.Link, error) {
		aoaMu.Lock()
		aoaConnectCalls++
		aoaMu.Unlock()
		c1, c2 := net.Pipe()
		go serveMockAOAPeer(c2)
		return &cliTestLink{Conn: c1, kind: transport.KindAOA, serial: serial}, nil
	}

	// 1. Without -tags aoa, explicit up --transport aoa returns clean error.
	if err := d.upDevice(ctx, control.UpRequest{Serial: "USB1", Transport: "aoa"}); err == nil || !strings.Contains(err.Error(), "-tags aoa") {
		t.Fatalf("expected clean -tags aoa error, got %v", err)
	}

	// 2. Enable AOA support; non-AOA USB device with default AOAAutoSwitch=false must NEVER auto-switch.
	aoaMu.Lock()
	aoaSupported = true
	aoaMu.Unlock()

	d.handleAOASnapshot(ctx, []aoa.USBDeviceInfo{
		{Serial: "USB1", VID: 0x18D1, PID: 0x4EE7, InAOA: false},
	}, nil)
	d.wg.Wait()

	aoaMu.Lock()
	calls := aoaConnectCalls
	aoaMu.Unlock()
	if calls != 0 {
		t.Fatalf("expected 0 AOA auto-connects without opt-in, got %d", calls)
	}
	devs, err := d.listDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 1 || devs[0].Serial != "USB1" || devs[0].State != "aoa-opt-in" || devs[0].Connected {
		t.Fatalf("expected USB1 in aoa-opt-in state, got %+v", devs)
	}

	// 3. Explicit up --transport aoa connects over AOA link.
	if err := d.upDevice(ctx, control.UpRequest{Serial: "USB1", Transport: "aoa"}); err != nil {
		t.Fatalf("upDevice(--transport aoa) failed: %v", err)
	}
	sess := d.mgr.BySerial("USB1")
	if sess == nil || sess.Stats().Transport != transport.KindAOA {
		t.Fatalf("expected active KindAOA session for USB1, got %v", sess)
	}
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && !sess.Stats().Connected {
		time.Sleep(5 * time.Millisecond)
	}
	if !sess.Stats().Connected {
		t.Fatal("AOA session did not complete handshake")
	}

	// 4. Removing USB device detaches the AOA session cleanly.
	d.handleAOASnapshot(ctx, nil, nil)
	if d.mgr.BySerial("USB1") != nil {
		t.Fatal("expected USB1 AOA session to detach when removed from USB")
	}

	// 5. Device already enumerated in AOA PID (0x2D00) does NOT auto-claim when AOAAutoSwitch=false,
	// protecting sibling AOA hosts, and connects immediately on explicit --transport aoa.
	d.handleAOASnapshot(ctx, []aoa.USBDeviceInfo{
		{Serial: "USB2", VID: 0x18D1, PID: 0x2D00, InAOA: true},
	}, nil)
	d.wg.Wait()
	if s := d.mgr.BySerial("USB2"); s != nil {
		t.Fatalf("expected USB2 not to auto-claim AOA when AOAAutoSwitch=false, got %v", s)
	}
	if err := d.upDevice(ctx, control.UpRequest{Serial: "USB2", Transport: "aoa"}); err != nil {
		t.Fatalf("upDevice(USB2, --transport aoa) failed: %v", err)
	}
	dl2 := time.Now().Add(2 * time.Second)
	var sess2 *session.Session
	for time.Now().Before(dl2) {
		if s := d.mgr.BySerial("USB2"); s != nil && s.Stats().Connected {
			sess2 = s
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if sess2 == nil || sess2.Stats().Transport != transport.KindAOA {
		t.Fatalf("expected explicit USB2 AOA connect to succeed, got %v", sess2)
	}
	d.closeAllSessions()
	d.wg.Wait()
}

func TestDaemonRapidTransportReplacementDoesNotEvictReplacement(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Mock ADB server supporting host:transport:MOCKADB1 -> localabstract:tetherx.
	adbLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer adbLn.Close()
	go func() {
		for {
			c, err := adbLn.Accept()
			if err != nil {
				return
			}
			go serveMockADBConn(ctx, c)
		}
	}()

	dir := t.TempDir()
	leases, err := config.NewLeaseStore(filepath.Join(dir, "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(leases)
	cfg := config.Default()
	stackCfg, err := buildNetstackConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dnsSrv, err := dns.NewServer(cfg.DNS, nil)
	if err != nil {
		t.Fatal(err)
	}
	stk, err := netstack.New(stackCfg, mgr, dnsSrv)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()

	d := newDaemonRuntime(cfg, config.Paths{NetStateFile: filepath.Join(dir, "netstate.json")}, mgr, stk, dnsSrv, nil, nil, stackCfg, adbLn.Addr().String())
	d.aoaSupportedFn = func() bool { return true }
	d.aoaConnectFn = func(_ context.Context, serial string) (transport.Link, error) {
		c1, c2 := net.Pipe()
		go serveMockAOAPeer(c2)
		return &cliTestLink{Conn: c1, kind: transport.KindAOA, serial: serial}, nil
	}

	waitConnected := func(wantKind transport.Kind) *session.Session {
		t.Helper()
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			if s := mgr.BySerial("MOCKADB1"); s != nil && s.Stats().Connected && s.Stats().Transport == wantKind {
				return s
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for MOCKADB1 connected on %s (got %v)", wantKind, mgr.BySerial("MOCKADB1"))
		return nil
	}

	// Rapidly alternate ADB <-> AOA replacements on the same serial.
	// Previously, old unwinding sess.Start goroutines called mgr.Unregister(serial)
	// without pointer identity and could evict the newly registered replacement session.
	for i := 0; i < 6; i++ {
		if err := d.upDevice(ctx, control.UpRequest{Serial: "MOCKADB1", Transport: "adb"}); err != nil {
			t.Fatalf("iter %d upDevice(adb) failed: %v", i, err)
		}
		waitConnected(transport.KindADB)

		if err := d.upDevice(ctx, control.UpRequest{Serial: "MOCKADB1", Transport: "aoa"}); err != nil {
			t.Fatalf("iter %d upDevice(aoa) failed: %v", i, err)
		}
		waitConnected(transport.KindAOA)
	}

	// Give any unwinding old session goroutines time to finish and verify final replacement stays registered.
	time.Sleep(50 * time.Millisecond)
	final := mgr.BySerial("MOCKADB1")
	if final == nil || final.IsClosed() || final.Stats().Transport != transport.KindAOA {
		t.Fatalf("replacement session evicted or wrong transport: %v", final)
	}

	d.closeAllSessions()
	d.wg.Wait()
}

func TestMakeDNSDialerRoutesThroughPhone(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	dir := t.TempDir()
	leases, err := config.NewLeaseStore(filepath.Join(dir, "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(leases)

	var seenTCP []string
	var seenUDP []string
	var mu sync.Mutex

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	go func() {
		var wmu sync.Mutex
		var wbuf bytes.Buffer
		send := func(f proto.Frame) {
			wmu.Lock()
			defer wmu.Unlock()
			wbuf.Reset()
			_ = proto.EncodeFrame(&wbuf, f)
			_, _ = c2.Write(wbuf.Bytes())
		}
		for {
			f, err := proto.DecodeFrame(c2)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, _ := proto.DecodeHello(f.Payload)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:  proto.Version,
					DeviceID: hp.DeviceID,
					Mode:     hp.Mode,
					IPv4:     hp.IPv4,
					IPv6:     hp.IPv6,
					MTU:      hp.MTU,
					Status:   "ok",
				})
				send(ack)
			case proto.TypePing:
				ts, _ := proto.DecodePing(f.Payload)
				send(proto.EncodePing(proto.TypePong, ts))
			case proto.TypeTCPOpen:
				req, _ := proto.DecodeTCPOpen(f)
				mu.Lock()
				seenTCP = append(seenTCP, netip.AddrPortFrom(req.DstIP, req.DstPort).String())
				mu.Unlock()
				send(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{StatusCode: 0, InitialWindow: proto.InitialWindow}))
			case proto.TypeTCPData:
				send(proto.EncodeTCPWindow(f.StreamID, uint32(len(f.Payload))))
				send(proto.Frame{Type: proto.TypeTCPData, StreamID: f.StreamID, Payload: append([]byte("phone-tcp:"), f.Payload...)})
			case proto.TypeTCPClose:
				flags, _ := proto.DecodeTCPClose(f.Payload)
				send(proto.EncodeTCPClose(f.StreamID, flags))
			case proto.TypeUDPDatagram:
				u, err := proto.DecodeUDPDatagram(f)
				if err == nil {
					mu.Lock()
					seenUDP = append(seenUDP, netip.AddrPortFrom(u.DstIP, u.DstPort).String())
					mu.Unlock()
					req := new(mdns.Msg)
					if uerr := req.Unpack(u.Data); uerr == nil && len(req.Question) > 0 {
						resp := new(mdns.Msg)
						resp.SetReply(req)
						resp.Answer = append(resp.Answer, &mdns.A{
							Hdr: mdns.RR_Header{Name: req.Question[0].Name, Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: 60},
							A:   net.IPv4(198, 51, 100, 77).To4(),
						})
						if wire, perr := resp.Pack(); perr == nil {
							rf, _ := proto.EncodeUDPDatagram(f.StreamID, proto.UDPDatagramPayload{
								SrcPort: u.DstPort,
								DstIP:   u.DstIP,
								DstPort: u.SrcPort,
								Data:    wire,
							})
							send(rf)
						}
					}
				}
			}
		}
	}()

	sess := session.New(&cliTestLink{Conn: c1, kind: transport.KindADB, serial: "DNSDEV1"}, session.Options{
		DeviceID:          "DNSDEV1",
		Mode:              "forward",
		KeepaliveInterval: 100 * time.Millisecond,
		DeadTimeout:       2 * time.Second,
		HandshakeTimeout:  2 * time.Second,
	})
	if err := mgr.Register(sess); err != nil {
		t.Fatal(err)
	}
	go func() { _ = sess.Start(ctx) }()
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && !sess.Stats().Connected {
		time.Sleep(5 * time.Millisecond)
	}

	var ref atomic.Pointer[dns.Server]
	dial := makeDNSDialer(mgr, &ref)

	// 1. Legacy hostname cloudflare-dns.com:443 maps to 1.1.1.1:443 over phone OpenTCP without host DNS.
	tcpConn, err := dial(ctx, "tcp", "cloudflare-dns.com:443")
	if err != nil {
		t.Fatalf("dial cloudflare-dns.com over phone failed: %v", err)
	}
	_, _ = io.WriteString(tcpConn, "doh")
	rb := make([]byte, 32)
	rn, err := tcpConn.Read(rb)
	_ = tcpConn.Close()
	if err != nil || string(rb[:rn]) != "phone-tcp:doh" {
		t.Fatalf("unexpected TCP phone DNS data: %q err=%v", string(rb[:rn]), err)
	}

	// 2. UDP query via dns.Server with phone-routed sessionUDPConn resolves through the phone.
	dnsSrv, err := dns.NewServer(config.DNSConfig{
		Mode:      "udp",
		Upstreams: []string{"udp://1.1.1.1:53"},
	}, dial)
	if err != nil {
		t.Fatal(err)
	}
	ref.Store(dnsSrv)

	q := new(mdns.Msg)
	q.SetQuestion("example.org.", mdns.TypeA)
	resp, stat, err := dnsSrv.Exchange(ctx, q)
	if err != nil || resp == nil || len(resp.Answer) == 0 {
		t.Fatalf("phone UDP DNS exchange failed: resp=%v stat=%+v err=%v", resp, stat, err)
	}
	if a, ok := resp.Answer[0].(*mdns.A); !ok || a.A.String() != "198.51.100.77" {
		t.Fatalf("unexpected DNS answer: %v", resp.Answer[0])
	}

	// 3. Unmapped hostname resolves via phone UDP 1.1.1.1:53 and opens TCP to resolved IP (198.51.100.77).
	customConn, err := dial(ctx, "tcp", "custom-doh.invalid:443")
	if err != nil {
		t.Fatalf("dial custom-doh.invalid via phone failed: %v", err)
	}
	_ = customConn.Close()

	mu.Lock()
	defer mu.Unlock()
	if len(seenTCP) < 2 || seenTCP[0] != "1.1.1.1:443" || seenTCP[1] != "198.51.100.77:443" {
		t.Fatalf("unexpected phone TCP destinations: %v", seenTCP)
	}
	if len(seenUDP) < 2 || seenUDP[0] != "1.1.1.1:53" {
		t.Fatalf("unexpected phone UDP destinations: %v", seenUDP)
	}
}

func TestAutoWakeOnADBPlugInAndCooldown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wakeCalls atomic.Int32
	adbLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer adbLn.Close()

	go func() {
		for {
			c, err := adbLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				readCmd := func() (string, error) {
					var hdr [4]byte
					if _, err := io.ReadFull(conn, hdr[:]); err != nil {
						return "", err
					}
					n, err := strconv.ParseUint(string(hdr[:]), 16, 16)
					if err != nil {
						return "", err
					}
					b := make([]byte, n)
					if _, err := io.ReadFull(conn, b); err != nil {
						return "", err
					}
					return string(b), nil
				}
				cmd, err := readCmd()
				if err != nil {
					return
				}
				if cmd == "host:transport:WAKEDEV1" {
					_, _ = io.WriteString(conn, "OKAY")
					sub, err := readCmd()
					if err != nil {
						return
					}
					if strings.HasPrefix(sub, "shell:am start") {
						wakeCalls.Add(1)
						_, _ = io.WriteString(conn, "OKAY")
						_, _ = io.WriteString(conn, "Starting: Intent\n")
						return
					}
					if sub == "localabstract:tetherx" {
						// Fail abstract socket on first attempt so WakeActivity is triggered,
						// and succeed once wakeCalls >= 1.
						if wakeCalls.Load() == 0 {
							msg := "closed"
							_, _ = fmt.Fprintf(conn, "FAIL%04x%s", len(msg), msg)
							return
						}
						_, _ = io.WriteString(conn, "OKAY")
						var wbuf bytes.Buffer
						for {
							f, err := proto.DecodeFrame(conn)
							if err != nil {
								return
							}
							if f.Type == proto.TypeHello {
								hp, _ := proto.DecodeHello(f.Payload)
								ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
									Version:  proto.Version,
									DeviceID: hp.DeviceID,
									Mode:     hp.Mode,
									IPv4:     hp.IPv4,
									IPv6:     hp.IPv6,
									MTU:      hp.MTU,
									Status:   "ok",
								})
								wbuf.Reset()
								_ = proto.EncodeFrame(&wbuf, ack)
								_, _ = conn.Write(wbuf.Bytes())
							} else if f.Type == proto.TypePing {
								ts, _ := proto.DecodePing(f.Payload)
								wbuf.Reset()
								_ = proto.EncodeFrame(&wbuf, proto.EncodePing(proto.TypePong, ts))
								_, _ = conn.Write(wbuf.Bytes())
							}
						}
					}
				}
			}(c)
		}
	}()

	dir := t.TempDir()
	leases, err := config.NewLeaseStore(filepath.Join(dir, "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(leases)
	cfg := config.Default()
	stackCfg, _ := buildNetstackConfig(cfg)
	dnsSrv, _ := dns.NewServer(cfg.DNS, nil)
	stk, _ := netstack.New(stackCfg, mgr, dnsSrv)
	defer stk.Close()

	d := newDaemonRuntime(cfg, config.Paths{NetStateFile: filepath.Join(dir, "netstate.json")}, mgr, stk, dnsSrv, nil, nil, stackCfg, adbLn.Addr().String())
	d.wakeCooldown = 30 * time.Second

	// Simulate USB plug-in via ADB track-devices snapshot.
	d.handleDeviceSnapshot(ctx, []transport.DeviceEvent{{Serial: "WAKEDEV1", State: "device", Kind: transport.KindADB}}, nil)
	dl := time.Now().Add(4 * time.Second)
	for time.Now().Before(dl) {
		if s := mgr.BySerial("WAKEDEV1"); s != nil && s.Stats().Connected {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if s := mgr.BySerial("WAKEDEV1"); s == nil || !s.Stats().Connected {
		t.Fatalf("expected auto-wake to connect WAKEDEV1, got %v (wakeCalls=%d)", s, wakeCalls.Load())
	}
	if wakeCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 WakeActivity call on plug-in, got %d", wakeCalls.Load())
	}

	// Simulate user running 'tetherx down WAKEDEV1': must suppress auto-reconnect/wake.
	if err := d.downDevice(ctx, "WAKEDEV1"); err != nil {
		t.Fatal(err)
	}
	d.handleDeviceSnapshot(ctx, []transport.DeviceEvent{{Serial: "WAKEDEV1", State: "device", Kind: transport.KindADB}}, nil)
	d.wg.Wait()
	if wakeCalls.Load() != 1 {
		t.Fatalf("expected suppressed device not to wake again, got wakeCalls=%d", wakeCalls.Load())
	}

	// Verify 30s cooldown prevents immediate re-wake in tryConnect when wake=true.
	wakeCalls.Store(0)
	// Force OpenAbstractSocket failure by using an unlistening socket or checking canWakeLocked directly.
	d.devMu.Lock()
	canNow := d.canWakeLocked("WAKEDEV1", time.Now())
	canLater := d.canWakeLocked("WAKEDEV1", time.Now().Add(31*time.Second))
	d.devMu.Unlock()
	if canNow || !canLater {
		t.Fatalf("expected 30s wake cooldown: canNow=%v canLater=%v", canNow, canLater)
	}
}

func TestInstallDesktopOpenDoctorAndSelfTest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. install-desktop --dry-run
	var outBuf, errBuf bytes.Buffer
	if err := run(ctx, []string{"install-desktop", "--dry-run", "--bin", "/usr/local/bin/tetherx"}, &outBuf, &errBuf); err != nil {
		t.Fatalf("install-desktop --dry-run failed: %v", err)
	}
	dry := outBuf.String()
	for _, want := range []string{"tetherx.svg", "tetherx.desktop", "tetherx.service", "Exec=/usr/local/bin/tetherx open", "ExecStart=/usr/local/bin/tetherx daemon"} {
		if !strings.Contains(dry, want) {
			t.Fatalf("install-desktop --dry-run missing %q:\n%s", want, dry)
		}
	}

	// 2. Real install-desktop into isolated temp HOME without touching real /home.
	fakeHome := t.TempDir()
	var ran []string
	outBuf.Reset()
	if err := runInstallDesktop(ctx, installDesktopOptions{
		BinPath: "/opt/bin/tetherx",
		HomeDir: fakeHome,
		RunCmd: func(_ context.Context, name string, args ...string) error {
			ran = append(ran, name+" "+strings.Join(args, " "))
			return nil
		},
	}, &outBuf); err != nil {
		t.Fatalf("runInstallDesktop failed: %v", err)
	}
	for _, rel := range []string{
		".local/share/icons/hicolor/scalable/apps/tetherx.svg",
		".local/share/applications/tetherx.desktop",
		".config/systemd/user/tetherx.service",
	} {
		data, err := os.ReadFile(filepath.Join(fakeHome, rel))
		if err != nil || len(data) == 0 {
			t.Fatalf("expected installed file %s: err=%v len=%d", rel, err, len(data))
		}
	}
	if len(ran) != 3 {
		t.Fatalf("expected 3 desktop/systemd helper commands, got %v", ran)
	}

	// 3. runDoctorChecks recovers stale proxystate.json when GNOME proxy is mocked.
	origDPFn := newDesktopProxyFn
	var mockVals *map[string]string
	newDesktopProxyFn = func(statePath string, _ desktopproxy.RunFunc) *desktopproxy.Manager {
		dp, vals := newMockDesktopProxyForTest(t, statePath)
		mockVals = vals
		return dp
	}
	t.Cleanup(func() { newDesktopProxyFn = origDPFn })

	rtDir := t.TempDir()
	proxySnapPath := filepath.Join(rtDir, "proxystate.json")
	if err := os.WriteFile(proxySnapPath, []byte(`{"version":1,"mode":"'none'","ignore_hosts":"['localhost']","http_host":"''","http_port":"8080","https_host":"''","https_port":"0","socks_host":"''","socks_port":"0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rep := runDoctorChecks(ctx, config.Paths{
		ConfigFile:     filepath.Join(rtDir, "missing-config.toml"),
		SocketFile:     filepath.Join(rtDir, "missing.sock"),
		NetStateFile:   filepath.Join(rtDir, "netstate.json"),
		ProxyStateFile: proxySnapPath,
	}, true)
	if !rep.Recovered {
		t.Fatalf("expected doctor --recover to recover proxystate.json, got %+v", rep)
	}
	if _, err := os.Stat(proxySnapPath); !os.IsNotExist(err) {
		t.Fatalf("expected proxystate.json removed after doctor --recover, err=%v", err)
	}
	if mockVals == nil || (*mockVals)["org.gnome.system.proxy mode"] != "'none'" {
		t.Fatalf("expected GNOME proxy restored to 'none'")
	}

	// 4. runOpen against an active control.Server launches the returned WebUI URL.
	sockPath := filepath.Join(rtDir, "tetherx.sock")
	cfg := config.Default()
	cfg.Control.WebUIAddr = "127.0.0.1:0"
	ctrl := control.NewServer(control.Options{
		WebUIAddr:  "127.0.0.1:0",
		SocketPath: sockPath,
		Config:     cfg,
	})
	if err := ctrl.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()

	var launchedURL string
	outBuf.Reset()
	if err := runOpen(ctx, openOptions{
		SocketPath: sockPath,
		ConfigPath: filepath.Join(rtDir, "missing.toml"),
		LaunchURL: func(_ context.Context, u string) error {
			launchedURL = u
			return nil
		},
	}, &outBuf); err != nil {
		t.Fatalf("runOpen failed: %v", err)
	}
	wantURL := "http://" + ctrl.HTTPAddr()
	if launchedURL != wantURL {
		t.Fatalf("expected launched URL %q, got %q", wantURL, launchedURL)
	}

	// 5. runSelfTest returns clean message when no phone is connected.
	leases, _ := config.NewLeaseStore(filepath.Join(rtDir, "leases.json"))
	mgr := session.NewManager(leases)
	stackCfg, _ := buildNetstackConfig(cfg)
	dnsSrv, _ := dns.NewServer(cfg.DNS, nil)
	stk, _ := netstack.New(stackCfg, mgr, dnsSrv)
	defer stk.Close()
	d := newDaemonRuntime(cfg, config.Paths{NetStateFile: filepath.Join(rtDir, "netstate.json")}, mgr, stk, dnsSrv, nil, nil, stackCfg, "")
	res, err := d.runSelfTest(ctx)
	if err != nil || res.OK || !strings.Contains(res.Error, "No phone") {
		t.Fatalf("unexpected selftest result without phone: res=%+v err=%v", res, err)
	}
}

func TestTunDNSServersAvoidLocalInterfaceIP(t *testing.T) {
	cfg := config.Default()
	stackCfg, err := buildNetstackConfig(cfg)
	if err != nil {
		t.Fatalf("buildNetstackConfig: %v", err)
	}
	got := tunDNSServers(cfg, stackCfg)
	if len(got) != 2 {
		t.Fatalf("expected 2 DNS servers (IPv4+IPv6), got %v", got)
	}
	if got[0] != netip.MustParseAddr("10.214.0.2") || got[0] == stackCfg.GatewayV4 {
		t.Fatalf("expected IPv4 virtual peer DNS 10.214.0.2 (!= %s), got %s", stackCfg.GatewayV4, got[0])
	}
	if got[1] != netip.MustParseAddr("fd7e:7e40::2") || got[1] == stackCfg.GatewayV6 {
		t.Fatalf("expected IPv6 virtual peer DNS fd7e:7e40::2 (!= %s), got %s", stackCfg.GatewayV6, got[1])
	}

	stackCfg.IPv6Mode = "disabled"
	gotNoV6 := tunDNSServers(cfg, stackCfg)
	if len(gotNoV6) != 1 || gotNoV6[0] != netip.MustParseAddr("10.214.0.2") {
		t.Fatalf("expected IPv4-only DNS when IPv6 disabled, got %v", gotNoV6)
	}
}

func TestWirelessPairCLIAndControlAPI(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	fp := wireless.SPKIFingerprint(leaf)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion: tls.VersionTLS13,
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{der},
			PrivateKey:  priv,
			Leaf:        leaf,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				br := bufio.NewReader(conn)
				line, rerr := br.ReadBytes('\n')
				if rerr != nil {
					return
				}
				var req struct {
					Op    string `json:"op"`
					Token string `json:"token"`
				}
				if json.Unmarshal(line, &req) != nil || (req.Op == "pair" && req.Token != "tok123") {
					_, _ = io.WriteString(conn, `{"status":"error","error":"bad token"}`+"\n")
					return
				}
				if req.Op != "pair" && req.Op != "connect" { // an app without pairing v2
					_, _ = io.WriteString(conn, `{"status":"error","error":"unsupported op"}`+"\n")
					return
				}
				_, _ = io.WriteString(conn, `{"status":"ok"}`+"\n")
				if req.Op == "connect" {
					f, ferr := proto.DecodeFrame(br)
					if ferr == nil && f.Type == proto.TypeHello {
						hp, _ := proto.DecodeHello(f.Payload)
						ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
							Version:  proto.Version,
							DeviceID: hp.DeviceID,
							Mode:     hp.Mode,
							Status:   "ok",
						})
						var buf bytes.Buffer
						_ = proto.EncodeFrame(&buf, ack)
						_, _ = conn.Write(buf.Bytes())
					}
					for {
						if _, rerr := br.ReadByte(); rerr != nil {
							return
						}
					}
				}
			}(c)
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	uri := wireless.FormatPairingURI(wireless.PairingInfo{
		DeviceID:    "WIFI-DEV-01",
		Name:        "Pixel Wireless",
		Host:        host,
		Port:        port,
		Fingerprint: fp,
		Token:       "tok123",
		SSID:        "DIRECT-TX-01",
	})

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Control.WebUIAddr = "127.0.0.1:0"
	leases, _ := config.NewLeaseStore(filepath.Join(dir, "leases.json"))
	mgr := session.NewManager(leases)
	stackCfg, _ := buildNetstackConfig(cfg)
	dnsSrv, _ := dns.NewServer(cfg.DNS, nil)
	stk, _ := netstack.New(stackCfg, mgr, dnsSrv)
	defer stk.Close()

	sockPath := filepath.Join(dir, "tetherx.sock")
	paths := config.Paths{
		StateDir:     dir,
		SocketFile:   sockPath,
		ConfigFile:   filepath.Join(dir, "config.toml"),
		NetStateFile: filepath.Join(dir, "netstate.json"),
	}
	d := newDaemonRuntime(cfg, paths, mgr, stk, dnsSrv, nil, nil, stackCfg, "")
	d.licenseStore = license.NewUnlockedForTest()
	defer d.wg.Wait()

	ctrl := control.NewServer(control.Options{
		WebUIAddr:          "127.0.0.1:0",
		SocketPath:         sockPath,
		ConfigPath:         paths.ConfigFile,
		Config:             cfg,
		Manager:            mgr,
		PairWireless:       d.pairWireless,
		ListWirelessPeers:  d.listWirelessPeers,
		RemoveWirelessPeer: d.removeWirelessPeer,
		LicenseStatus:      d.licenseStore.Status,
		ActivateLicense:    d.licenseStore.Activate,
		DeactivateLicense:  d.licenseStore.Deactivate,
	})
	if err := ctrl.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()

	var outBuf, errBuf bytes.Buffer
	if err := run(ctx, []string{"pair", "--socket", sockPath, uri}, &outBuf, &errBuf); err != nil {
		t.Fatalf("tetherx pair failed: %v stderr=%s", err, errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "WIFI-DEV-01") {
		t.Fatalf("unexpected pair output: %q", outBuf.String())
	}

	resp, err := http.Get("http://" + ctrl.HTTPAddr() + "/api/wireless/peers")
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Peers []control.WirelessPeerSummary `json:"peers"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&listed)
	_ = resp.Body.Close()
	if len(listed.Peers) != 1 || listed.Peers[0].DeviceID != "WIFI-DEV-01" {
		t.Fatalf("unexpected listed wireless peers: %+v", listed.Peers)
	}

	reqDel, _ := http.NewRequestWithContext(ctx, http.MethodDelete, "http://"+ctrl.HTTPAddr()+"/api/wireless/peers?id=WIFI-DEV-01", nil)
	delResp, err := http.DefaultClient.Do(reqDel)
	if err != nil {
		t.Fatal(err)
	}
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/wireless/peers status=%d", delResp.StatusCode)
	}
	if got := d.listWirelessPeers(); len(got) != 0 {
		t.Fatalf("expected peer removed, got %+v", got)
	}

	// Verify offline CLI pairing works cleanly when daemon socket is not running.
	offDir := t.TempDir()
	outBuf.Reset()
	if err := run(ctx, []string{"pair", "--socket", filepath.Join(offDir, "missing.sock"), "--state-dir", offDir, uri}, &outBuf, &errBuf); err != nil {
		t.Fatalf("offline tetherx pair failed: %v", err)
	}
	offStore, err := wireless.NewStore(filepath.Join(offDir, "wireless_peers.json"))
	if err != nil || len(offStore.List()) != 1 {
		t.Fatalf("expected persisted offline peer, err=%v list=%v", err, offStore)
	}

	// 6-digit code pairing with an app lacking pairing v2 is refused (the code would go
	// to an unauthenticated host) unless insecure_legacy is set.
	body := fmt.Sprintf(`{"code":"tok123","host":%q,"port":%d}`, host, port)
	respCode, err := http.Post("http://"+ctrl.HTTPAddr()+"/api/wireless/pair", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = respCode.Body.Close()
	if respCode.StatusCode == http.StatusOK {
		t.Fatal("POST /api/wireless/pair code: legacy phone accepted without insecure_legacy")
	}
	body = fmt.Sprintf(`{"code":"tok123","host":%q,"port":%d,"insecure_legacy":true}`, host, port)
	respCode, err = http.Post("http://"+ctrl.HTTPAddr()+"/api/wireless/pair", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = respCode.Body.Close()
	if respCode.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/wireless/pair code status=%d", respCode.StatusCode)
	}

	// Verify /api/config accepts transport.preferred = "wifi".
	wifiCfg := cfg
	wifiCfg.Transport.Preferred = "wifi"
	cfgBytes, _ := json.Marshal(wifiCfg)
	cfgResp, err := http.Post("http://"+ctrl.HTTPAddr()+"/api/config", "application/json", bytes.NewReader(cfgBytes))
	if err != nil {
		t.Fatal(err)
	}
	_ = cfgResp.Body.Close()
	if cfgResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/config with transport=wifi status=%d", cfgResp.StatusCode)
	}
}

func TestLicenseGatingAndActivationAPI(t *testing.T) {
	t.Setenv("TETHERX_LICENSE_KEY", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Control.WebUIAddr = "127.0.0.1:0"

	paths := config.Paths{
		StateDir:     dir,
		SocketFile:   filepath.Join(dir, "tetherx.sock"),
		ConfigFile:   filepath.Join(dir, "config.toml"),
		NetStateFile: filepath.Join(dir, "netstate.json"),
		LicenseFile:  filepath.Join(dir, "license.key"),
	}
	leases, _ := config.NewLeaseStore(filepath.Join(dir, "leases.json"))
	mgr := session.NewManager(leases)
	stackCfg, _ := buildNetstackConfig(cfg)
	dnsSrv, err := dns.NewServer(cfg.DNS, nil)
	if err != nil {
		t.Fatal(err)
	}
	stk, err := netstack.New(stackCfg, mgr, dnsSrv)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()

	d := newDaemonRuntime(cfg, paths, mgr, stk, dnsSrv, nil, nil, stackCfg, "")
	d.licenseStore = license.NewStore(paths.LicenseFile, pub)
	defer d.wg.Wait()

	ctrl := control.NewServer(control.Options{
		WebUIAddr:          "127.0.0.1:0",
		SocketPath:         paths.SocketFile,
		ConfigPath:         paths.ConfigFile,
		Config:             cfg,
		Manager:            mgr,
		PairWireless:       d.pairWireless,
		ListWirelessPeers:  d.listWirelessPeers,
		RemoveWirelessPeer: d.removeWirelessPeer,
		LicenseStatus:      d.licenseStore.Status,
		ActivateLicense:    d.licenseStore.Activate,
		DeactivateLicense:  d.licenseStore.Deactivate,
	})
	if err := ctrl.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()

	baseURL := "http://" + ctrl.HTTPAddr()

	// 1. Starts on Free tier.
	resp, err := http.Get(baseURL + "/api/license")
	if err != nil {
		t.Fatal(err)
	}
	var st license.Status
	_ = json.NewDecoder(resp.Body).Decode(&st)
	_ = resp.Body.Close()
	if st.Active || st.Tier != "free" {
		t.Fatalf("expected free tier initially, got %+v", st)
	}

	// 2. Wireless pairing is gated behind Pro.
	pairResp, err := http.Post(baseURL+"/api/wireless/pair", "application/json", strings.NewReader(`{"code":"123456","host":"127.0.0.1","port":19443}`))
	if err != nil {
		t.Fatal(err)
	}
	pairBody, _ := io.ReadAll(pairResp.Body)
	_ = pairResp.Body.Close()
	if pairResp.StatusCode == http.StatusOK || !strings.Contains(strings.ToLower(string(pairBody)), "pro") {
		t.Fatalf("expected Pro gate on wireless pair, status=%d body=%s", pairResp.StatusCode, string(pairBody))
	}

	// 3. Invalid license key is rejected with 400.
	badResp, err := http.Post(baseURL+"/api/license", "application/json", strings.NewReader(`{"key":"TXPRO-1.bad.sig"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid key, got %d", badResp.StatusCode)
	}

	// 4. Signed license key activates Pro and persists.
	keyStr, err := license.Sign(priv, license.Payload{
		OrderID: "ORD-TEST-1",
		Email:   "buyer@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	actBody, _ := json.Marshal(map[string]string{"key": keyStr})
	actResp, err := http.Post(baseURL+"/api/license", "application/json", bytes.NewReader(actBody))
	if err != nil {
		t.Fatal(err)
	}
	var actSt license.Status
	_ = json.NewDecoder(actResp.Body).Decode(&actSt)
	_ = actResp.Body.Close()
	if actResp.StatusCode != http.StatusOK || !actSt.Active || actSt.Tier != "pro" || actSt.OrderID != "ORD-TEST-1" {
		t.Fatalf("expected active Pro license, status=%d st=%+v", actResp.StatusCode, actSt)
	}

	// 5. Wireless pairing is no longer blocked by license gate once Pro is active.
	_, err = d.pairWireless(ctx, control.WirelessPairRequest{URI: "TXW1://127.0.0.1:1/tok123"})
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "tetherx pro") {
		t.Fatalf("unexpected Pro gate error after activation: %v", err)
	}

	// 6. DELETE /api/license reverts to Free tier.
	delReq, _ := http.NewRequestWithContext(ctx, http.MethodDelete, baseURL+"/api/license", nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	var delSt license.Status
	_ = json.NewDecoder(delResp.Body).Decode(&delSt)
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK || delSt.Active || delSt.Tier != "free" {
		t.Fatalf("expected free tier after deactivate, status=%d st=%+v", delResp.StatusCode, delSt)
	}
}
