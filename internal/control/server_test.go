package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	mdns "github.com/miekg/dns"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/dns"
	"github.com/tetherx/tetherx/internal/netstack"
	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/transport"
)

type testLink struct {
	net.Conn
	kind   transport.Kind
	serial string
}

func (l *testLink) Kind() transport.Kind { return l.kind }
func (l *testLink) Serial() string       { return l.serial }

func startMockSession(t *testing.T, ctx context.Context, mgr *session.Manager, serial string, kind transport.Kind) *session.Session {
	t.Helper()
	c1, c2 := net.Pipe()
	pcLink := &testLink{Conn: c1, kind: kind, serial: serial}
	peerLink := &testLink{Conn: c2, kind: kind, serial: serial}
	t.Cleanup(func() {
		_ = pcLink.Close()
		_ = peerLink.Close()
	})

	go func() {
		var wbuf bytes.Buffer
		for {
			f, err := proto.DecodeFrame(peerLink)
			if err != nil {
				return
			}
			switch f.Type {
			case proto.TypeHello:
				hp, _ := proto.DecodeHello(f.Payload)
				ack, _ := proto.EncodeHello(proto.TypeHelloAck, proto.HelloPayload{
					Version:      proto.Version,
					DeviceID:     hp.DeviceID,
					DeviceName:   "Pixel-" + serial,
					Capabilities: []string{"forward", "reverse", "lan", "ipv6"},
					Mode:         hp.Mode,
					IPv4:         hp.IPv4,
					IPv6:         hp.IPv6,
					MTU:          hp.MTU,
					Status:       "ok",
				})
				wbuf.Reset()
				_ = proto.EncodeFrame(&wbuf, ack)
				_, _ = peerLink.Write(wbuf.Bytes())
			case proto.TypePing:
				ts, err := proto.DecodePing(f.Payload)
				if err == nil {
					wbuf.Reset()
					_ = proto.EncodeFrame(&wbuf, proto.EncodePing(proto.TypePong, ts))
					_, _ = peerLink.Write(wbuf.Bytes())
				}
			case proto.TypeControl:
				cp, err := proto.DecodeControl(f.Payload)
				if err == nil {
					ack, _ := proto.EncodeControl(proto.ControlPayload{Mode: cp.Mode, Status: "applied"})
					wbuf.Reset()
					_ = proto.EncodeFrame(&wbuf, ack)
					_, _ = peerLink.Write(wbuf.Bytes())
				}
			}
		}
	}()

	sess := session.New(pcLink, session.Options{
		DeviceID:          serial,
		DeviceName:        "Pixel-" + serial,
		Mode:              "both",
		KeepaliveInterval: 50 * time.Millisecond,
		DeadTimeout:       2 * time.Second,
		HandshakeTimeout:  2 * time.Second,
	})
	if err := mgr.Register(sess); err != nil {
		t.Fatal(err)
	}
	go func() { _ = sess.Start(ctx) }()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sess.Stats().Connected {
			return sess
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("session %s not connected", serial)
	return nil
}

func TestControlAPIStatusAndWebSocketTelemetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dir := t.TempDir()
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

	blPath := filepath.Join(dir, "block.txt")
	if err := os.WriteFile(blPath, []byte("0.0.0.0 ads.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dnsSrv, err := dns.NewServer(config.DNSConfig{
		Mode:           "auto",
		Upstreams:      []string{"udp://127.0.0.1:1"},
		BlocklistPaths: []string{blPath},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	q := new(mdns.Msg)
	q.SetQuestion("ads.test.", mdns.TypeA)
	_, _, _ = dnsSrv.Exchange(ctx, q)

	stk, err := netstack.New(netstack.Config{MTU: 1500, IPv6Mode: "auto"}, mgr, dnsSrv)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()

	startMockSession(t, ctx, mgr, "dev-1", transport.KindADB)
	startMockSession(t, ctx, mgr, "dev-2", transport.KindAOA)

	sockPath := filepath.Join(dir, "tetherx.sock")
	srv := NewServer(Options{
		WebUIAddr:    "127.0.0.1:0",
		SocketPath:   sockPath,
		ConfigPath:   cfgPath,
		Config:       cfg,
		Manager:      mgr,
		Stack:        stk,
		DNS:          dnsSrv,
		PushInterval: 40 * time.Millisecond,
		SystemProxyStatus: func() SystemProxyInfo {
			return SystemProxyInfo{Available: true, Active: true, Reason: "GNOME desktop proxy ready"}
		},
		SelfTest: func(_ context.Context) (SelfTestResult, error) {
			return SelfTestResult{
				OK:             true,
				ViaPhone:       true,
				HotspotBypass:  true,
				TTLMode:        "native_android_ttl64_non_dun",
				ExternalIP:     "203.0.113.42",
				DNSUpstream:    "https://1.1.1.1/dns-query",
				DNSLatencyMs:   12.5,
				HTTPSLatencyMs: 34.2,
				Transport:      "adb",
				PhysicalNet:    "non-dun",
			}, nil
		},
		SetupTUN: func(_ context.Context) (SetupTUNResult, error) {
			return SetupTUNResult{
				OK:      false,
				Message: "run sudo setup-linux",
				Command: "sudo tetherx setup-linux",
			}, nil
		},
	})
	mgr.SetOnChange(srv.NotifyChange)

	if err := srv.Start(ctx); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer srv.Close()

	baseURL := "http://" + srv.HTTPAddr()

	// 1. GET / serves self-contained HTML with zero external CDN links.
	resp, err := http.Get(baseURL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	htmlBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status=%d", resp.StatusCode)
	}
	htmlStr := string(htmlBytes)
	if !strings.Contains(htmlStr, "TetherX") {
		t.Fatal("GET / missing TetherX branding")
	}
	if strings.Contains(htmlStr, "https://") || strings.Contains(htmlStr, "http://cdn") {
		t.Fatal("GET / must not reference external CDN scripts/styles")
	}

	// 2. GET /api/status returns primary dev-1 and both sessions.
	resp, err = http.Get(baseURL + "/api/status")
	if err != nil {
		t.Fatalf("GET /api/status: %v", err)
	}
	var st TelemetryFrame
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		resp.Body.Close()
		t.Fatalf("decode /api/status: %v", err)
	}
	resp.Body.Close()
	if st.Primary != "dev-1" || len(st.Sessions) != 2 {
		t.Fatalf("unexpected /api/status: primary=%q sessions=%d", st.Primary, len(st.Sessions))
	}
	if !st.SystemProxy.Available || !st.SystemProxy.Active {
		t.Fatalf("unexpected system_proxy status: %+v", st.SystemProxy)
	}
	if len(st.DNSLogs) == 0 || !st.DNSLogs[0].Blocked {
		t.Fatalf("expected blocked DNS query in /api/status logs, got %+v", st.DNSLogs)
	}

	// 3. POST /api/primary switches primary uplink to dev-2.
	postResp, err := http.Post(baseURL+"/api/primary", "application/json", strings.NewReader(`{"serial":"dev-2"}`))
	if err != nil {
		t.Fatalf("POST /api/primary: %v", err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/primary status=%d", postResp.StatusCode)
	}
	if got := mgr.PrimaryForward(); got == nil || got.Serial() != "dev-2" {
		t.Fatalf("expected primary dev-2 after POST /api/primary, got %v", got)
	}

	// 4. WebSocket /ws delivers live telemetry JSON frame reflecting primary dev-2.
	wsURL := "ws://" + srv.HTTPAddr() + "/ws"
	wsConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer wsConn.Close(websocket.StatusNormalClosure, "done")

	var wsFrame TelemetryFrame
	if err := wsjson.Read(ctx, wsConn, &wsFrame); err != nil {
		t.Fatalf("wsjson.Read: %v", err)
	}
	if wsFrame.Primary != "dev-2" || len(wsFrame.Sessions) != 2 {
		t.Fatalf("unexpected WS telemetry frame: primary=%q sessions=%d", wsFrame.Primary, len(wsFrame.Sessions))
	}

	// 5. Unix socket JSON-RPC works.
	uc, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		t.Fatalf("dial unix socket: %v", err)
	}
	defer uc.Close()
	_, _ = io.WriteString(uc, `{"jsonrpc":"2.0","id":1,"method":"status"}`+"\n")
	line, err := bufio.NewReader(uc).ReadString('\n')
	if err != nil {
		t.Fatalf("read JSON-RPC response: %v", err)
	}
	var rpcResp struct {
		ID     int             `json:"id"`
		Result *TelemetryFrame `json:"result"`
		Error  any             `json:"error"`
	}
	if err := json.Unmarshal([]byte(line), &rpcResp); err != nil || rpcResp.Error != nil || rpcResp.Result == nil {
		t.Fatalf("unexpected JSON-RPC response %q err=%v", line, err)
	}
	if rpcResp.Result.Primary != "dev-2" {
		t.Fatalf("JSON-RPC primary mismatch: got %q", rpcResp.Result.Primary)
	}

	// 6. HTTP over Unix socket works too.
	uClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return net.Dial("unix", sockPath)
			},
		},
	}
	uResp, err := uClient.Get("http://unix/api/status")
	if err != nil {
		t.Fatalf("HTTP over unix socket: %v", err)
	}
	uResp.Body.Close()
	if uResp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP over unix status=%d", uResp.StatusCode)
	}

	// 7. POST /api/mode updates primary session mode and global TelemetryFrame.Mode.
	modeResp, err := http.Post(baseURL+"/api/mode", "application/json", strings.NewReader(`{"serial":"dev-2","mode":"forward"}`))
	if err != nil {
		t.Fatalf("POST /api/mode: %v", err)
	}
	var modeFrame TelemetryFrame
	if err := json.NewDecoder(modeResp.Body).Decode(&modeFrame); err != nil {
		modeResp.Body.Close()
		t.Fatalf("decode /api/mode: %v", err)
	}
	modeResp.Body.Close()
	if modeResp.StatusCode != http.StatusOK || modeFrame.Mode != "forward" {
		t.Fatalf("POST /api/mode status=%d mode=%q", modeResp.StatusCode, modeFrame.Mode)
	}
	if got := mgr.BySerial("dev-2").Stats().Mode; got != "forward" {
		t.Fatalf("expected dev-2 mode forward, got %q", got)
	}

	// 8. POST /api/config validates MTU and persists valid changes.
	badCfg := cfg
	badCfg.Network.MTU = 500
	badBody, _ := json.Marshal(badCfg)
	badResp, err := http.Post(baseURL+"/api/config", "application/json", bytes.NewReader(badBody))
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid MTU, got %d", badResp.StatusCode)
	}

	goodCfg := cfg
	goodCfg.Network.MTU = 1420
	goodBody, _ := json.Marshal(goodCfg)
	goodResp, err := http.Post(baseURL+"/api/config", "application/json", bytes.NewReader(goodBody))
	if err != nil {
		t.Fatal(err)
	}
	goodResp.Body.Close()
	if goodResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for valid config, got %d", goodResp.StatusCode)
	}
	persisted, err := config.Load(cfgPath)
	if err != nil || persisted.Network.MTU != 1420 {
		t.Fatalf("config not persisted: mtu=%d err=%v", persisted.Network.MTU, err)
	}

	// 8b. POST /api/bonding turns bonding on, saves it, and reports it in telemetry.
	bondResp, err := http.Post(baseURL+"/api/bonding", "application/json", strings.NewReader(`{"enabled":true}`))
	if err != nil {
		t.Fatal(err)
	}
	var bondFrame TelemetryFrame
	_ = json.NewDecoder(bondResp.Body).Decode(&bondFrame)
	bondResp.Body.Close()
	if bondResp.StatusCode != http.StatusOK || !bondFrame.Bonding || !mgr.Bonding() || bondFrame.BondMode != "auto" {
		t.Fatalf("POST /api/bonding on: status=%d frame.bonding=%v mgr=%v", bondResp.StatusCode, bondFrame.Bonding, mgr.Bonding())
	}
	// Per-phone health and recent drops ride along in telemetry (bond_health).
	for _, serial := range []string{"dev-1", "dev-2"} {
		if h, ok := bondFrame.BondHealth[serial]; !ok || h.Health != 1 || h.Drops != 0 {
			t.Fatalf("bond_health[%s] = %+v (present=%v), want health 1, 0 drops", serial, h, ok)
		}
	}
	if persisted, err = config.Load(cfgPath); err != nil || !persisted.Network.Bonding || persisted.Network.MTU != 1420 {
		t.Fatalf("bonding not persisted (or clobbered config): bonding=%v mtu=%d err=%v", persisted.Network.Bonding, persisted.Network.MTU, err)
	}
	// {"mode": ...} picks the policy; telemetry reports it.
	modeResp, err = http.Post(baseURL+"/api/bonding", "application/json", strings.NewReader(`{"mode":"spread"}`))
	if err != nil {
		t.Fatal(err)
	}
	var bondModeFrame TelemetryFrame
	_ = json.NewDecoder(modeResp.Body).Decode(&bondModeFrame)
	modeResp.Body.Close()
	if modeResp.StatusCode != http.StatusOK || bondModeFrame.BondMode != "spread" || mgr.BondMode() != session.BondSpread {
		t.Fatalf("POST /api/bonding mode=spread: status=%d bond_mode=%q", modeResp.StatusCode, bondModeFrame.BondMode)
	}
	if badResp, err := http.Post(baseURL+"/api/bonding", "application/json", strings.NewReader(`{"mode":"fast"}`)); err != nil || badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad mode accepted: %v %v", badResp, err)
	} else {
		badResp.Body.Close()
	}
	missingResp, err := http.Post(baseURL+"/api/bonding", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	missingResp.Body.Close()
	if missingResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for /api/bonding without enabled, got %d", missingResp.StatusCode)
	}
	offResp, err := http.Post(baseURL+"/api/bonding", "application/json", strings.NewReader(`{"enabled":false}`))
	if err != nil {
		t.Fatal(err)
	}
	offResp.Body.Close()
	if mgr.Bonding() {
		t.Fatal("bonding still on after POST /api/bonding off")
	}

	// 9. CSRF Origin guard rejects foreign web origins on POST and TCP /api/tunnel.
	csrfReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/primary", strings.NewReader(`{"serial":"dev-1"}`))
	csrfReq.Header.Set("Origin", "https://evil.example")
	csrfResp, err := http.DefaultClient.Do(csrfReq)
	if err != nil {
		t.Fatal(err)
	}
	csrfResp.Body.Close()
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign Origin, got %d", csrfResp.StatusCode)
	}

	tunReq, _ := http.NewRequest(http.MethodGet, baseURL+"/api/tunnel?serial=dev-1&dst=10.214.0.10:80", nil)
	tunReq.Header.Set("Connection", "Upgrade")
	tunReq.Header.Set("Upgrade", "tetherx-tunnel")
	tunResp, err := http.DefaultClient.Do(tunReq)
	if err != nil {
		t.Fatal(err)
	}
	tunResp.Body.Close()
	if tunResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for TCP /api/tunnel, got %d", tunResp.StatusCode)
	}

	// 10. POST /api/selftest and POST /api/setup-tun return JSON and enforce CSRF Origin guard.
	selfReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/selftest", nil)
	selfReq.Header.Set("Origin", "https://evil.example")
	selfForbidden, err := http.DefaultClient.Do(selfReq)
	if err != nil {
		t.Fatal(err)
	}
	selfForbidden.Body.Close()
	if selfForbidden.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign Origin /api/selftest, got %d", selfForbidden.StatusCode)
	}

	selfResp, err := http.Post(baseURL+"/api/selftest", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /api/selftest: %v", err)
	}
	var selfRes SelfTestResult
	if err := json.NewDecoder(selfResp.Body).Decode(&selfRes); err != nil {
		selfResp.Body.Close()
		t.Fatalf("decode /api/selftest: %v", err)
	}
	selfResp.Body.Close()
	if selfResp.StatusCode != http.StatusOK || !selfRes.OK || !selfRes.ViaPhone || !selfRes.HotspotBypass || selfRes.ExternalIP != "203.0.113.42" {
		t.Fatalf("unexpected /api/selftest response: status=%d res=%+v", selfResp.StatusCode, selfRes)
	}

	setupReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/setup-tun", nil)
	setupReq.Header.Set("Origin", "https://evil.example")
	setupForbidden, err := http.DefaultClient.Do(setupReq)
	if err != nil {
		t.Fatal(err)
	}
	setupForbidden.Body.Close()
	if setupForbidden.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign Origin /api/setup-tun, got %d", setupForbidden.StatusCode)
	}

	setupResp, err := http.Post(baseURL+"/api/setup-tun", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /api/setup-tun: %v", err)
	}
	var setupRes SetupTUNResult
	if err := json.NewDecoder(setupResp.Body).Decode(&setupRes); err != nil {
		setupResp.Body.Close()
		t.Fatalf("decode /api/setup-tun: %v", err)
	}
	setupResp.Body.Close()
	if setupResp.StatusCode != http.StatusOK || setupRes.Command != "sudo tetherx setup-linux" {
		t.Fatalf("unexpected /api/setup-tun response: status=%d res=%+v", setupResp.StatusCode, setupRes)
	}

	uClient.CloseIdleConnections()
}
