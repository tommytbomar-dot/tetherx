// Package control implements TetherX's Unix socket JSON-RPC + HTTP control plane,
// WebSocket live telemetry broadcaster, and embedded single-page Web UI.
package control

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/tetherx/tetherx/internal/budget"
	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/dns"
	"github.com/tetherx/tetherx/internal/failover"
	"github.com/tetherx/tetherx/internal/health"
	"github.com/tetherx/tetherx/internal/latencytest"
	"github.com/tetherx/tetherx/internal/license"
	"github.com/tetherx/tetherx/internal/netstack"
	"github.com/tetherx/tetherx/internal/power"
	"github.com/tetherx/tetherx/internal/qos"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/signal"
	"github.com/tetherx/tetherx/internal/transport"
	"github.com/tetherx/tetherx/internal/transport/adb"
	"github.com/tetherx/tetherx/internal/version"
)

//go:embed ui/index.html
var indexHTML []byte

const (
	defaultWebUIAddr    = "127.0.0.1:17420"
	defaultPushInterval = 1 * time.Second
	maxJSONBodyBytes    = 1 << 20
	// phoneRateStaleAfter drops a phone's rate sample when nobody asked for status for
	// this long, so a one-off request never reports an average over minutes of idle.
	phoneRateStaleAfter = 5 * time.Second
	// socketGroupWarningID is the health warning raised when Options.SocketGroup
	// cannot be applied to the control socket.
	socketGroupWarningID = "control.socket_group"
)

type ctxKey string

const unixConnCtxKey ctxKey = "tetherx_unix_conn"

// UpRequest describes parameters for bringing up a device link.
type UpRequest struct {
	Serial    string `json:"serial,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Transport string `json:"transport,omitempty"`
}

// DeviceSummary describes a detected or connected Android device.
type DeviceSummary struct {
	Serial     string         `json:"serial"`
	DeviceName string         `json:"device_name,omitempty"`
	State      string         `json:"state"`
	Transport  transport.Kind `json:"transport"`
	Mode       string         `json:"mode,omitempty"`
	Connected  bool           `json:"connected"`
	Primary    bool           `json:"primary"`
	IPv4       string         `json:"ipv4,omitempty"`
	IPv6       string         `json:"ipv6,omitempty"`
	RTTMs      float64        `json:"rtt_ms"`
	RxBytes    uint64         `json:"rx_bytes"`
	TxBytes    uint64         `json:"tx_bytes"`
}

// TUNInfo reports Linux TUN availability and interface status.
type TUNInfo struct {
	Available bool   `json:"available"`
	Name      string `json:"name,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// SystemProxyInfo reports GNOME desktop proxy availability and activation state.
type SystemProxyInfo struct {
	Available bool   `json:"available"`
	Active    bool   `json:"active"`
	Reason    string `json:"reason,omitempty"`
}

// WirelessPairRequest carries a pairing URI (tetherx://pair?...) or 6-digit code for POST /api/wireless/pair.
type WirelessPairRequest struct {
	URI  string `json:"uri,omitempty"`
	Code string `json:"code,omitempty"`
	Host string `json:"host,omitempty"`
	Port int    `json:"port,omitempty"`
	// InsecureLegacy allows code pairing with phone apps that lack pairing v2 (the code
	// is then sent to an unauthenticated host). QR/URI pairing never needs it.
	InsecureLegacy bool `json:"insecure_legacy,omitempty"`
}

// WirelessPeerSummary describes a paired wireless Android device.
type WirelessPeerSummary struct {
	DeviceID  string `json:"device_id"`
	Name      string `json:"name,omitempty"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	SSID      string `json:"ssid,omitempty"`
	Connected bool   `json:"connected"`
}

// SelfTestResult summarizes a phone-routed DNS + HTTPS connectivity and hotspot-bypass verification.
type SelfTestResult struct {
	OK              bool    `json:"ok"`
	ViaPhone        bool    `json:"via_phone"`
	HotspotBypass   bool    `json:"hotspot_bypass"`
	TTLMode         string  `json:"ttl_mode,omitempty"`
	ExternalIP      string  `json:"external_ip,omitempty"`
	DNSUpstream     string  `json:"dns_upstream,omitempty"`
	DNSEncrypted    bool    `json:"dns_encrypted"`
	DNSLatencyMs    float64 `json:"dns_latency_ms,omitempty"`
	HTTPSLatencyMs  float64 `json:"https_latency_ms,omitempty"`
	Transport       string  `json:"transport,omitempty"`
	PhysicalNet     string  `json:"physical_net,omitempty"`
	UserAgentMasked bool    `json:"user_agent_masked"`
	MaskedUserAgent string  `json:"masked_user_agent,omitempty"`
	Error           string  `json:"error,omitempty"`
}

// SetupTUNResult describes the outcome of installing system-wide TUN privileges and systemd integration.
type SetupTUNResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	Command string `json:"command,omitempty"`
}

// ProxyInfo reports active local proxy and control endpoints.
type ProxyInfo struct {
	Socks5Addr string `json:"socks5_addr,omitempty"`
	HTTPAddr   string `json:"http_addr,omitempty"`
	WebUIAddr  string `json:"webui_addr,omitempty"`
	SocketPath string `json:"socket_path,omitempty"`
}

// PhoneRate is one phone's recent throughput in megabits per second.
type PhoneRate struct {
	RxMbps float64 `json:"rx_mbps"`
	TxMbps float64 `json:"tx_mbps"`
}

// LogEntry captures a daemon event log entry.
type LogEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Level     string    `json:"level"`
	Message   string    `json:"message"`
}

// DoctorCheck describes one diagnostic check item.
type DoctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// DoctorReport summarizes host diagnostics and optional recovery results.
type DoctorReport struct {
	Healthy   bool          `json:"healthy"`
	Recovered bool          `json:"recovered"`
	Checks    []DoctorCheck `json:"checks"`
}

// TelemetryFrame is the JSON payload returned by GET /api/status and streamed on /ws.
type TelemetryFrame struct {
	Timestamp    time.Time           `json:"timestamp"`
	Primary      string              `json:"primary"`
	Mode         string              `json:"mode"`
	RxMbps       float64             `json:"rx_mbps"`
	TxMbps       float64             `json:"tx_mbps"`
	TotalRxBytes uint64              `json:"total_rx_bytes"`
	TotalTxBytes uint64              `json:"total_tx_bytes"`
	RTTMs        float64             `json:"rtt_ms"`
	TUN          TUNInfo             `json:"tun"`
	SystemProxy  SystemProxyInfo     `json:"system_proxy"`
	Proxy        ProxyInfo           `json:"proxy"`
	Sessions     []session.Snapshot  `json:"sessions"`
	Devices      []DeviceSummary     `json:"devices"`
	Flows        []netstack.FlowInfo `json:"flows"`
	// FlowsTotal is how many flows are active; Flows holds at most the busiest
	// maxStatusFlows of them (the full list is at /api/flows).
	FlowsTotal int `json:"flows_total"`
	DNSLogs      []dns.QueryStat     `json:"dns_logs"`
	DNSStats     *dns.Stats          `json:"dns_stats,omitempty"`
	Events       []LogEntry          `json:"events,omitempty"`
	License      license.Status      `json:"license"`
	Config       config.Config       `json:"config"`
	// Bonding is true when new connections are spread across all connected phones;
	// BondLoad counts the open connections each phone carries (by serial).
	Bonding   bool               `json:"bonding"`
	BondLoad  map[string]int     `json:"bond_load,omitempty"`
	BondShare map[string]float64 `json:"bond_share,omitempty"`
	// BondHealth is each connected phone's link health (0..1; 0 = silent or sidelined)
	// and its drops in the last 10 minutes, by serial. Filled with bonding on or off:
	// the primary phone follows it too.
	BondHealth map[string]session.PhoneHealth `json:"bond_health,omitempty"`
	// PhoneRates is each phone's recent throughput, by serial. A phone is left out
	// until two status samples less than 5 s apart exist (the Web UI keeps them fresh).
	PhoneRates map[string]PhoneRate `json:"phone_rates,omitempty"`
	// Warnings lists active user-facing health warnings (crit > warn > info); never null.
	Warnings []health.Warning `json:"warnings"`
	// Version is the daemon's build version (see internal/version).
	Version string `json:"version,omitempty"`
	// Power is the laptop battery / keep-awake state (nil when not wired).
	Power *power.Status `json:"power,omitempty"`
	// Resume is session-resume telemetry: parked sessions/streams and counters.
	Resume *session.ResumeStatus `json:"resume,omitempty"`
	// Failover is the backup-uplink state (nil when not wired).
	Failover *failover.Status `json:"failover,omitempty"`
	// BondMode is "off", "auto" or "spread"; BondWhy says, per phone (by serial),
	// why it does or does not get new connections (e.g. "spill: primary saturated 92%").
	BondMode     string            `json:"bond_mode,omitempty"`
	BondWhy      map[string]string `json:"bond_why,omitempty"`
	BondSpilling bool              `json:"bond_spilling,omitempty"`
	BondSticky   map[string]int    `json:"bond_sticky_sites,omitempty"`
	// Budget is the data-budget summary (nil when not wired; see /api/budget).
	Budget *budget.Summary `json:"budget,omitempty"`
	// QoS is Smooth mode (adaptive anti-bufferbloat shaping); nil when not wired.
	QoS *qos.Status `json:"qos,omitempty"`

	// Signal is the signal coach's view of each reporting phone (by serial): radio
	// quality 0-100, trend, battery heat and placement advice.
	Signal map[string]signal.PhoneStatus `json:"signal,omitempty"`

	// LatencyTest is the lag-under-load test: progress while running, last result.
	LatencyTest *latencytest.Status `json:"latency_test,omitempty"`
}

// Options configures a TetherX control Server.
type Options struct {
	WebUIAddr  string
	SocketPath string
	SocketMode os.FileMode
	// SocketGroup, when set (group name or numeric gid), is applied to the control
	// socket after it is created so members of that group can use the CLI. A failure
	// is reported as a health warning and the socket keeps its default group.
	SocketGroup  string
	ConfigPath   string
	Config       config.Config
	Manager      *session.Manager
	Stack        *netstack.Stack
	DNS          *dns.Server
	ADB          *adb.Client
	PushInterval time.Duration

	GetConfig          func() config.Config
	SaveConfig         func(config.Config) error
	Up                 func(ctx context.Context, req UpRequest) error
	Down               func(ctx context.Context, serial string) error
	ListDevices        func(ctx context.Context) ([]DeviceSummary, error)
	Doctor             func(ctx context.Context, recover bool) (DoctorReport, error)
	Logs               func(limit int) []LogEntry
	TUNStatus          func() TUNInfo
	SystemProxyStatus  func() SystemProxyInfo
	SelfTest           func(ctx context.Context) (SelfTestResult, error)
	SetupTUN           func(ctx context.Context) (SetupTUNResult, error)
	OnModeChange       func(serial, mode string) error
	PairWireless       func(ctx context.Context, req WirelessPairRequest) (WirelessPeerSummary, error)
	ListWirelessPeers  func() []WirelessPeerSummary
	RemoveWirelessPeer func(deviceID string) error
	LicenseStatus      func() license.Status
	ActivateLicense    func(key string) (license.Status, error)
	DeactivateLicense  func() error
	PowerStatus        func() power.Status
	// Budget is the data-budget tracker behind /api/budget (nil = not wired).
	Budget *budget.Tracker
	// ResumeStatus reports session-resume telemetry ("resume" in /api/status).
	ResumeStatus func() session.ResumeStatus
	// QoSStatus reports Smooth mode; SetQoSMode applies a new mode at once (the
	// mode is also saved in [qos] mode through SaveConfig).
	QoSStatus  func() qos.Status
	SetQoSMode func(ctx context.Context, mode string) error
	// FailoverStatus / FailoverPlan back the "failover" status object and
	// /api/failover (nil when not wired).
	FailoverStatus func() failover.Status
	FailoverPlan   func(ctx context.Context) []failover.PlanStep
	// LatencyTest runs /api/latency-test (nil = not wired).
	LatencyTest *latencytest.Runner
}

// Server exposes the TetherX HTTP/WebSocket Web UI and Unix domain socket RPC/HTTP API.
type Server struct {
	opts Options

	cfgMu sync.RWMutex
	cfg   config.Config

	httpLn     net.Listener
	unixLn     net.Listener
	httpSrv    *http.Server
	unixHTTPSv *http.Server
	unixHTTPCh chan net.Conn

	ctx    context.Context
	cancel context.CancelFunc
	stopFn func() bool
	wg     sync.WaitGroup

	closeOnce sync.Once

	rateMu     sync.Mutex
	lastSample time.Time
	lastRx     uint64
	lastTx     uint64
	lastRxMbps float64
	lastTxMbps float64
	phoneLast  map[string]phoneSample

	wsMu          sync.Mutex
	wsClients     map[*wsClient]struct{}
	broadcastWake chan struct{}
	latestPayload atomic.Pointer[[]byte]
}

type wsClient struct {
	notify chan struct{}
}

// NewServer constructs a control Server with opts.
func NewServer(opts Options) *Server {
	if opts.WebUIAddr == "" {
		opts.WebUIAddr = opts.Config.Control.WebUIAddr
	}
	if opts.WebUIAddr == "" {
		opts.WebUIAddr = defaultWebUIAddr
	}
	if opts.PushInterval <= 0 {
		opts.PushInterval = defaultPushInterval
	}
	if opts.SocketMode == 0 {
		opts.SocketMode = 0o600
	}
	return &Server{
		opts:          opts,
		cfg:           opts.Config,
		unixHTTPCh:    make(chan net.Conn, 16),
		wsClients:     make(map[*wsClient]struct{}),
		broadcastWake: make(chan struct{}, 1),
	}
}

// HTTPAddr returns the bound HTTP/WebUI host:port address, or "" if not listening.
func (s *Server) HTTPAddr() string {
	if s.httpLn == nil {
		return ""
	}
	return s.httpLn.Addr().String()
}

// Start binds the HTTP/WS listener and Unix socket synchronously and begins serving
// until Close is called or ctx is canceled.
func (s *Server) Start(ctx context.Context) error {
	s.ctx, s.cancel = context.WithCancel(ctx)

	var err error
	if s.opts.WebUIAddr != "" {
		s.httpLn, err = net.Listen("tcp", s.opts.WebUIAddr)
		if err != nil {
			return fmt.Errorf("control: listen HTTP %q: %w", s.opts.WebUIAddr, err)
		}
	}

	if s.opts.SocketPath != "" {
		if err := s.bindUnixSocket(); err != nil {
			if s.httpLn != nil {
				_ = s.httpLn.Close()
			}
			return err
		}
	}

	mux := s.buildMux()
	if s.httpLn != nil {
		s.httpSrv = &http.Server{
			Handler:           s.hostGuard(mux), // DNS-rebinding defense (hostguard.go)
			ReadHeaderTimeout: 5 * time.Second,
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			_ = s.httpSrv.Serve(s.httpLn)
		}()
	}

	if s.unixLn != nil {
		chanLn := newChanListener(s.unixLn.Addr(), s.unixHTTPCh)
		s.unixHTTPSv = &http.Server{
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
			ConnContext: func(ctx context.Context, _ net.Conn) context.Context {
				return context.WithValue(ctx, unixConnCtxKey, true)
			},
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			_ = s.unixHTTPSv.Serve(chanLn)
		}()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer chanLn.Close()
			s.acceptUnixLoop()
		}()
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.broadcastLoop()
	}()

	s.stopFn = context.AfterFunc(ctx, func() {
		_ = s.Close()
	})

	return nil
}

// Close shuts down the HTTP/WS server, Unix socket, and background workers cleanly.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		if s.stopFn != nil {
			s.stopFn()
		}
		if s.cancel != nil {
			s.cancel()
		}
		if s.unixLn != nil {
			_ = s.unixLn.Close()
		}
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if s.httpSrv != nil {
			_ = s.httpSrv.Shutdown(shutCtx)
		}
		if s.unixHTTPSv != nil {
			_ = s.unixHTTPSv.Shutdown(shutCtx)
		}
		if s.httpLn != nil {
			_ = s.httpLn.Close()
		}
		if s.opts.SocketPath != "" {
			_ = os.Remove(s.opts.SocketPath)
		}
		s.wg.Wait()
	})
	return nil
}

// NotifyChange triggers an immediate telemetry snapshot push to connected WebSocket clients.
func (s *Server) NotifyChange() {
	select {
	case s.broadcastWake <- struct{}{}:
	default:
	}
}

func (s *Server) bindUnixSocket() error {
	sock := s.opts.SocketPath
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		return fmt.Errorf("control: mkdir %q: %w", filepath.Dir(sock), err)
	}
	if _, err := os.Stat(sock); err == nil {
		probe, dialErr := net.DialTimeout("unix", sock, 150*time.Millisecond)
		if dialErr == nil {
			_ = probe.Close()
			return fmt.Errorf("control: socket %q already in use by active daemon", sock)
		}
		_ = os.Remove(sock)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return fmt.Errorf("control: listen unix %q: %w", sock, err)
	}
	if err := os.Chmod(sock, s.opts.SocketMode); err != nil {
		_ = ln.Close()
		return fmt.Errorf("control: chmod unix %q: %w", sock, err)
	}
	s.applySocketGroup(sock)
	s.unixLn = ln
	return nil
}

// applySocketGroup hands the control socket to Options.SocketGroup. It never fails
// the daemon: a bad group name or missing privilege becomes a health warning.
func (s *Server) applySocketGroup(sock string) {
	name := strings.TrimSpace(s.opts.SocketGroup)
	if name == "" {
		health.Clear(socketGroupWarningID)
		return
	}
	gid, err := lookupGroupID(name)
	if err == nil {
		err = os.Chown(sock, -1, gid)
	}
	if err != nil {
		health.Set(socketGroupWarningID, health.Warn,
			fmt.Sprintf("Control socket group %q not applied", name),
			fmt.Sprintf("%s keeps its default group, so members of %q cannot use the tetherx CLI over it: %v", sock, name, err),
			fmt.Sprintf("sudo groupadd -f %s   # and make sure the daemon user belongs to it", name))
		return
	}
	health.Clear(socketGroupWarningID)
}

func lookupGroupID(name string) (int, error) {
	if gid, err := strconv.Atoi(name); err == nil {
		return gid, nil
	}
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(g.Gid)
}

func (s *Server) acceptUnixLoop() {
	for {
		conn, err := s.unixLn.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			s.dispatchUnixConn(c)
		}(conn)
	}
}

func (s *Server) dispatchUnixConn(conn net.Conn) {
	stop := context.AfterFunc(s.ctx, func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(conn)
	first, err := br.Peek(1)
	_ = conn.SetReadDeadline(time.Time{})
	if !stop() {
		_ = conn.Close()
		return
	}
	if err != nil {
		_ = conn.Close()
		return
	}
	if first[0] == '{' || first[0] == ' ' || first[0] == '\t' {
		s.serveJSONRPC(br, conn)
		return
	}
	pc := &peekedConn{Conn: conn, br: br}
	select {
	case s.unixHTTPCh <- pc:
	case <-s.ctx.Done():
		_ = conn.Close()
	}
}

func (s *Server) buildMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/devices", s.handleDevices)
	mux.HandleFunc("/api/primary", s.handlePrimary)
	mux.HandleFunc("/api/bonding", s.handleBonding)
	mux.HandleFunc("/api/qos", s.handleQoS)
	mux.HandleFunc("/api/mode", s.handleMode)
	mux.HandleFunc("/api/up", s.handleUp)
	mux.HandleFunc("/api/down", s.handleDown)
	mux.HandleFunc("/api/flows", s.handleFlows)
	mux.HandleFunc("/api/logs", s.handleLogs)
	mux.HandleFunc("/api/dns/logs", s.handleDNSLogs)
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/doctor", s.handleDoctor)
	mux.HandleFunc("/api/selftest", s.handleSelfTest)
	mux.HandleFunc("/api/setup-tun", s.handleSetupTUN)
	mux.HandleFunc("/api/tunnel", s.handleTunnel)
	mux.HandleFunc("/api/wireless/pair", s.handleWirelessPair)
	mux.HandleFunc("/api/wireless/peers", s.handleWirelessPeers)
	mux.HandleFunc("/api/license", s.handleLicense)
	mux.HandleFunc("/api/budget", s.handleBudget)
	mux.HandleFunc("/api/budget/reset", s.handleBudgetReset)
	mux.HandleFunc("/api/failover", s.handleFailover)
	mux.HandleFunc("/api/latency-test", s.handleLatencyTest)
	mux.HandleFunc("/ws", s.handleWS)
	return mux
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(indexHTML)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.buildTelemetry(r.Context()))
}

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.collectDevices(r.Context()))
}

func (s *Server) handlePrimary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !allowLocalMutationOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	var req struct {
		Serial string `json:"serial"`
	}
	if err := decodeJSONBody(r.Body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.setPrimary(req.Serial); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.buildTelemetry(r.Context()))
}

// handleBonding turns phone bonding on or off ({"enabled": bool}) and saves it to the config.
func (s *Server) handleBonding(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !allowLocalMutationOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	var req struct {
		Enabled *bool  `json:"enabled"`
		Mode    string `json:"mode"`
	}
	if err := decodeJSONBody(r.Body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg := s.currentConfig()
	switch {
	case req.Mode != "":
		mode, err := session.ParseBondMode(req.Mode)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		cfg.Network.Bonding = mode != session.BondOff
		cfg.Network.BondingMode = string(mode)
	case req.Enabled != nil:
		// Legacy on/off: keeps the chosen mode; turning on from "off" means auto.
		cfg.Network.Bonding = *req.Enabled
		if *req.Enabled && cfg.Network.EffectiveBondingMode() == "off" {
			cfg.Network.BondingMode = string(session.BondAuto)
		}
	default:
		writeJSONError(w, http.StatusBadRequest, `missing "enabled" or "mode"`)
		return
	}
	if err := s.updateConfig(cfg); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.opts.Manager != nil {
		s.opts.Manager.SetBondMode(session.BondMode(cfg.Network.EffectiveBondingMode()))
	}
	writeJSON(w, http.StatusOK, s.buildTelemetry(r.Context()))
}

func (s *Server) handleMode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !allowLocalMutationOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	var req struct {
		Serial string `json:"serial"`
		Mode   string `json:"mode"`
	}
	if err := decodeJSONBody(r.Body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.setMode(req.Serial, req.Mode); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.buildTelemetry(r.Context()))
}

func (s *Server) handleUp(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !allowLocalMutationOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	var req UpRequest
	if err := decodeJSONBody(r.Body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.opts.Up == nil {
		writeJSONError(w, http.StatusNotImplemented, "up handler unavailable")
		return
	}
	if err := s.opts.Up(r.Context(), req); err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.NotifyChange()
	writeJSON(w, http.StatusOK, s.buildTelemetry(r.Context()))
}

func (s *Server) handleDown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !allowLocalMutationOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	var req struct {
		Serial string `json:"serial"`
	}
	if err := decodeJSONBody(r.Body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.downDevice(r.Context(), req.Serial); err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.NotifyChange()
	writeJSON(w, http.StatusOK, s.buildTelemetry(r.Context()))
}

func (s *Server) handleFlows(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var flows []netstack.FlowInfo
	if s.opts.Stack != nil {
		flows = s.opts.Stack.ActiveFlows()
	}
	writeJSON(w, http.StatusOK, flows)
}

func (s *Server) handleDNSLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	limit := parseLimitParam(r, 100)
	var logs []dns.QueryStat
	if s.opts.DNS != nil {
		logs = s.opts.DNS.RecentQueries(limit)
	}
	writeJSON(w, http.StatusOK, logs)
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	limit := parseLimitParam(r, 100)
	var dnsLogs []dns.QueryStat
	if s.opts.DNS != nil {
		dnsLogs = s.opts.DNS.RecentQueries(limit)
	}
	var events []LogEntry
	if s.opts.Logs != nil {
		events = s.opts.Logs(limit)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"dns":    dnsLogs,
		"events": events,
	})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.currentConfig())
	case http.MethodPost, http.MethodPut:
		if !allowLocalMutationOrigin(r) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		var cfg config.Config
		if err := decodeJSONBody(r.Body, &cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := s.updateConfig(cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, s.currentConfig())
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleLicense(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		st := license.Status{
			Tier:        "free",
			Active:      false,
			Source:      "none",
			CheckoutURL: license.DefaultCheckoutURL,
		}
		if s.opts.LicenseStatus != nil {
			st = s.opts.LicenseStatus()
		}
		writeJSON(w, http.StatusOK, st)
	case http.MethodPost:
		if !allowLocalMutationOrigin(r) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		if s.opts.ActivateLicense == nil {
			writeJSONError(w, http.StatusNotImplemented, "license activation unavailable")
			return
		}
		var req struct {
			Key string `json:"key"`
		}
		if err := decodeJSONBody(r.Body, &req); err != nil || strings.TrimSpace(req.Key) == "" {
			writeJSONError(w, http.StatusBadRequest, "license key is required")
			return
		}
		st, err := s.opts.ActivateLicense(req.Key)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.NotifyChange()
		writeJSON(w, http.StatusOK, st)
	case http.MethodDelete:
		if !allowLocalMutationOrigin(r) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		if s.opts.DeactivateLicense != nil {
			if err := s.opts.DeactivateLicense(); err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		s.NotifyChange()
		st := license.Status{
			Tier:        "free",
			Active:      false,
			Source:      "none",
			CheckoutURL: license.DefaultCheckoutURL,
		}
		if s.opts.LicenseStatus != nil {
			st = s.opts.LicenseStatus()
		}
		writeJSON(w, http.StatusOK, st)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !allowLocalMutationOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	var req struct {
		Recover bool `json:"recover"`
	}
	_ = decodeJSONBody(r.Body, &req)
	if s.opts.Doctor == nil {
		writeJSON(w, http.StatusOK, DoctorReport{Healthy: true, Recovered: false})
		return
	}
	rep, err := s.opts.Doctor(r.Context(), req.Recover)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleSelfTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !allowLocalMutationOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	if s.opts.SelfTest == nil {
		writeJSONError(w, http.StatusNotImplemented, "selftest handler unavailable")
		return
	}
	res, err := s.opts.SelfTest(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSetupTUN(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !allowLocalMutationOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	if s.opts.SetupTUN == nil {
		writeJSONError(w, http.StatusNotImplemented, "setup-tun handler unavailable")
		return
	}
	res, err := s.opts.SetupTUN(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleWirelessPair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !allowLocalMutationOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	if s.opts.PairWireless == nil {
		writeJSONError(w, http.StatusNotImplemented, "wireless pairing handler unavailable")
		return
	}
	var req WirelessPairRequest
	if err := decodeJSONBody(r.Body, &req); err != nil || (strings.TrimSpace(req.URI) == "" && strings.TrimSpace(req.Code) == "") {
		writeJSONError(w, http.StatusBadRequest, "6-digit pairing code or pairing URI is required")
		return
	}
	peer, err := s.opts.PairWireless(r.Context(), req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.NotifyChange()
	writeJSON(w, http.StatusOK, peer)
}

func (s *Server) handleWirelessPeers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		var peers []WirelessPeerSummary
		if s.opts.ListWirelessPeers != nil {
			peers = s.opts.ListWirelessPeers()
		}
		if peers == nil {
			peers = []WirelessPeerSummary{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"peers": peers})
	case http.MethodDelete:
		if !allowLocalMutationOrigin(r) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		if s.opts.RemoveWirelessPeer == nil {
			writeJSONError(w, http.StatusNotImplemented, "wireless remove handler unavailable")
			return
		}
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			writeJSONError(w, http.StatusBadRequest, "id query parameter is required")
			return
		}
		if err := s.opts.RemoveWirelessPeer(id); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.NotifyChange()
		writeJSON(w, http.StatusOK, map[string]any{"removed": id})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleTunnel(w http.ResponseWriter, r *http.Request) {
	isUnix, _ := r.Context().Value(unixConnCtxKey).(bool)
	if !isUnix {
		http.Error(w, "tunnel endpoint requires local Unix control socket", http.StatusForbidden)
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "tetherx-tunnel") {
		http.Error(w, "missing Upgrade: tetherx-tunnel", http.StatusUpgradeRequired)
		return
	}
	if s.opts.Manager == nil {
		http.Error(w, "session manager unavailable", http.StatusServiceUnavailable)
		return
	}
	serial := r.URL.Query().Get("serial")
	dstStr := r.URL.Query().Get("dst")
	dst, err := netip.ParseAddrPort(dstStr)
	if err != nil {
		http.Error(w, "invalid dst addr:port", http.StatusBadRequest)
		return
	}
	var sess *session.Session
	if serial != "" {
		sess = s.opts.Manager.BySerial(serial)
	} else {
		sess = s.opts.Manager.PrimaryForward()
	}
	if sess == nil || sess.IsClosed() {
		http.Error(w, "target device session not connected", http.StatusNotFound)
		return
	}

	dialCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	remote, err := sess.OpenTCP(dialCtx, dst)
	cancel()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		_ = remote.Close()
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	clientConn, brw, err := hijacker.Hijack()
	if err != nil {
		_ = remote.Close()
		return
	}
	defer clientConn.Close()
	defer remote.Close()

	if _, err := io.WriteString(clientConn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tetherx-tunnel\r\n\r\n"); err != nil {
		return
	}

	stop := context.AfterFunc(s.ctx, func() {
		_ = clientConn.Close()
		_ = remote.Close()
	})
	defer stop()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if brw.Reader.Buffered() > 0 {
			_, _ = io.CopyN(remote, brw.Reader, int64(brw.Reader.Buffered()))
		}
		_, _ = io.Copy(remote, clientConn)
		if cw, ok := remote.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = remote.Close()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(clientConn, remote)
		if cw, ok := clientConn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = clientConn.Close()
		}
	}()
	wg.Wait()
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: []string{"127.0.0.1:*", "localhost:*", "[::1]:*"},
	})
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	client := &wsClient{notify: make(chan struct{}, 1)}
	s.wsMu.Lock()
	s.wsClients[client] = struct{}{}
	s.wsMu.Unlock()
	defer func() {
		s.wsMu.Lock()
		delete(s.wsClients, client)
		s.wsMu.Unlock()
	}()

	wsCtx := conn.CloseRead(s.ctx)

	initial, err := json.Marshal(s.buildTelemetry(wsCtx))
	if err == nil {
		if werr := conn.Write(wsCtx, websocket.MessageText, initial); werr != nil {
			return
		}
	}

	for {
		select {
		case <-wsCtx.Done():
			return
		case <-client.notify:
			ptr := s.latestPayload.Load()
			if ptr == nil {
				continue
			}
			wCtx, cancel := context.WithTimeout(wsCtx, 2*time.Second)
			werr := conn.Write(wCtx, websocket.MessageText, *ptr)
			cancel()
			if werr != nil {
				return
			}
		}
	}
}

func (s *Server) broadcastLoop() {
	ticker := time.NewTicker(s.opts.PushInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		case <-s.broadcastWake:
		}

		s.wsMu.Lock()
		clientCount := len(s.wsClients)
		s.wsMu.Unlock()
		if clientCount == 0 {
			continue
		}

		raw, err := json.Marshal(s.buildTelemetry(s.ctx))
		if err != nil {
			continue
		}
		s.latestPayload.Store(&raw)

		s.wsMu.Lock()
		for cl := range s.wsClients {
			select {
			case cl.notify <- struct{}{}:
			default:
			}
		}
		s.wsMu.Unlock()
	}
}

func (s *Server) setPrimary(serial string) error {
	if s.opts.Manager == nil {
		return errors.New("session manager unavailable")
	}
	if err := s.opts.Manager.SetPrimary(serial); err != nil {
		return err
	}
	s.NotifyChange()
	return nil
}

func (s *Server) setMode(serial, mode string) error {
	switch mode {
	case "both", "forward", "reverse", "lan":
	default:
		return fmt.Errorf("unsupported mode %q", mode)
	}
	if s.opts.OnModeChange != nil {
		if err := s.opts.OnModeChange(serial, mode); err != nil {
			return err
		}
		if serial == "" {
			s.cfgMu.Lock()
			s.cfg.Network.Mode = mode
			s.cfgMu.Unlock()
		}
		s.NotifyChange()
		return nil
	}
	syncCfgMode := serial == ""
	if s.opts.Manager != nil {
		if serial != "" {
			if p := s.opts.Manager.PrimaryForward(); (p != nil && p.Serial() == serial) || len(s.opts.Manager.All()) <= 1 {
				syncCfgMode = true
			}
			sess := s.opts.Manager.BySerial(serial)
			if sess == nil {
				return fmt.Errorf("device %q not connected", serial)
			}
			if err := sess.UpdateMode(mode); err != nil {
				return err
			}
		} else {
			for _, sess := range s.opts.Manager.All() {
				if err := sess.UpdateMode(mode); err != nil {
					return err
				}
			}
		}
	} else {
		syncCfgMode = true
	}
	if syncCfgMode {
		s.cfgMu.Lock()
		s.cfg.Network.Mode = mode
		s.cfgMu.Unlock()
	}
	s.NotifyChange()
	return nil
}

func (s *Server) downDevice(ctx context.Context, serial string) error {
	if s.opts.Down != nil {
		return s.opts.Down(ctx, serial)
	}
	if s.opts.Manager == nil {
		return nil
	}
	if serial != "" {
		if sess := s.opts.Manager.BySerial(serial); sess != nil {
			_ = sess.Close()
		}
		s.opts.Manager.Unregister(serial)
		return nil
	}
	for _, sess := range s.opts.Manager.All() {
		_ = sess.Close()
		s.opts.Manager.Unregister(sess.Serial())
	}
	return nil
}

func (s *Server) currentConfig() config.Config {
	if s.opts.GetConfig != nil {
		return s.opts.GetConfig()
	}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg
}

func (s *Server) updateConfig(cfg config.Config) error {
	if cfg.Transport.Preferred == "" {
		cfg.Transport.Preferred = "auto"
	}
	switch cfg.Transport.Preferred {
	case "auto", "adb", "aoa", "wifi":
	default:
		return fmt.Errorf("invalid transport.preferred %q", cfg.Transport.Preferred)
	}
	if cfg.Network.Mode == "" {
		cfg.Network.Mode = "forward"
	}
	switch cfg.Network.Mode {
	case "both", "forward", "reverse", "lan":
	default:
		return fmt.Errorf("invalid network.mode %q", cfg.Network.Mode)
	}
	if cfg.Network.IPv6Mode == "" {
		cfg.Network.IPv6Mode = "auto"
	}
	qosMode, err := qos.ParseMode(cfg.QoS.Mode)
	if err != nil {
		return err
	}
	cfg.QoS.Mode = qosMode
	switch cfg.Network.IPv6Mode {
	case "auto", "v4-only", "off":
	default:
		return fmt.Errorf("invalid network.ipv6_mode %q", cfg.Network.IPv6Mode)
	}
	if cfg.Network.MTU == 0 {
		cfg.Network.MTU = 1500
	}
	if cfg.Network.BondingMode != "" {
		if _, err := session.ParseBondMode(cfg.Network.BondingMode); err != nil {
			return fmt.Errorf("invalid network.bonding_mode: %w", err)
		}
	}
	if err := cfg.Failover.Validate(); err != nil {
		return err
	}
	if cfg.Network.MTU < 1280 || cfg.Network.MTU > 4096 {
		return fmt.Errorf("invalid network.mtu %d (expected 1280..4096)", cfg.Network.MTU)
	}
	if cfg.Devices == nil {
		cfg.Devices = make(map[string]config.DeviceConfig)
	}

	if s.opts.SaveConfig != nil {
		if err := s.opts.SaveConfig(cfg); err != nil {
			return err
		}
	} else if s.opts.ConfigPath != "" {
		if err := config.Save(s.opts.ConfigPath, cfg); err != nil {
			return err
		}
	}
	s.cfgMu.Lock()
	s.cfg = cfg
	s.cfgMu.Unlock()
	s.NotifyChange()
	return nil
}

func (s *Server) collectDevices(ctx context.Context) []DeviceSummary {
	if s.opts.ListDevices != nil {
		if list, err := s.opts.ListDevices(ctx); err == nil {
			return list
		}
	}
	if s.opts.Manager == nil {
		return nil
	}
	var primarySerial string
	if p := s.opts.Manager.PrimaryForward(); p != nil {
		primarySerial = p.Serial()
	}
	sessions := s.opts.Manager.All()
	out := make([]DeviceSummary, 0, len(sessions))
	for _, sess := range sessions {
		snap := sess.Stats()
		out = append(out, DeviceSummary{
			Serial:     snap.Serial,
			DeviceName: snap.DeviceName,
			State:      "device",
			Transport:  snap.Transport,
			Mode:       snap.Mode,
			Connected:  snap.Connected,
			Primary:    snap.Serial == primarySerial,
			IPv4:       addrString(snap.IPv4),
			IPv6:       addrString(snap.IPv6),
			RTTMs:      snap.RTTMs,
			RxBytes:    snap.RxBytes,
			TxBytes:    snap.TxBytes,
		})
	}
	return out
}

func (s *Server) buildTelemetry(ctx context.Context) TelemetryFrame {
	cfg := s.currentConfig()
	now := time.Now()

	var primarySerial string
	var primaryRTT float64
	var snaps []session.Snapshot
	var totalRx, totalTx uint64

	if s.opts.Manager != nil {
		if p := s.opts.Manager.PrimaryForward(); p != nil {
			primarySerial = p.Serial()
			primaryRTT = p.Stats().RTTMs
		}
		for _, sess := range s.opts.Manager.All() {
			st := sess.Stats()
			snaps = append(snaps, st)
			totalRx += st.RxBytes
			totalTx += st.TxBytes
			if primarySerial == "" && st.Connected {
				primaryRTT = st.RTTMs
			}
		}
	}

	rxMbps, txMbps := s.sampleThroughput(now, totalRx, totalTx)
	phoneRates := s.samplePhoneRates(now, snaps)

	var (
		bonding    bool
		bondLoad   map[string]int
		bondShare  map[string]float64
		bondHealth map[string]session.PhoneHealth
		bondStatus session.BondStatus
	)
	if s.opts.Manager != nil {
		bonding = s.opts.Manager.Bonding()
		bondLoad = s.opts.Manager.BondLoad()
		bondShare = s.opts.Manager.BondShares()
		bondHealth = s.opts.Manager.BondHealth()
		bondStatus = s.opts.Manager.BondStatus()
	}
	var sigStatus map[string]signal.PhoneStatus
	if s.opts.Manager != nil {
		sigStatus = s.opts.Manager.SignalStatus() // before health.List: sets signal warnings
	}

	var flows []netstack.FlowInfo
	if s.opts.Stack != nil {
		flows = s.opts.Stack.ActiveFlows()
	}
	flowsTotal := len(flows)
	flows = topFlows(flows, maxStatusFlows)
	var dnsLogs []dns.QueryStat
	var dnsStats *dns.Stats
	if s.opts.DNS != nil {
		dnsLogs = s.opts.DNS.RecentQueries(100)
		st := s.opts.DNS.Stats()
		dnsStats = &st
	}
	var events []LogEntry
	if s.opts.Logs != nil {
		events = s.opts.Logs(50)
	}
	tun := TUNInfo{Available: false, Reason: "unprivileged proxy mode"}
	if s.opts.TUNStatus != nil {
		tun = s.opts.TUNStatus()
	}
	var sysProxy SystemProxyInfo
	if s.opts.SystemProxyStatus != nil {
		sysProxy = s.opts.SystemProxyStatus()
	}
	licStatus := license.Status{
		Tier:        "free",
		Active:      false,
		Source:      "none",
		CheckoutURL: license.DefaultCheckoutURL,
	}
	if s.opts.LicenseStatus != nil {
		licStatus = s.opts.LicenseStatus()
	}

	return TelemetryFrame{
		Timestamp:    now,
		Primary:      primarySerial,
		Mode:         cfg.Network.Mode,
		RxMbps:       rxMbps,
		TxMbps:       txMbps,
		TotalRxBytes: totalRx,
		TotalTxBytes: totalTx,
		RTTMs:        primaryRTT,
		TUN:          tun,
		SystemProxy:  sysProxy,
		Proxy: ProxyInfo{
			Socks5Addr: cfg.Proxy.Socks5Addr,
			HTTPAddr:   cfg.Proxy.HTTPAddr,
			WebUIAddr:  s.HTTPAddr(),
			SocketPath: s.opts.SocketPath,
		},
		Sessions:   snaps,
		Devices:    s.collectDevices(ctx),
		Flows:      flows,
		FlowsTotal: flowsTotal,
		DNSLogs:    dnsLogs,
		DNSStats:   dnsStats,
		Events:     events,
		License:    licStatus,
		Config:     cfg,
		Bonding:    bonding,
		BondLoad:   bondLoad,
		BondShare:  bondShare,
		BondHealth: bondHealth,
		PhoneRates: phoneRates,
		Warnings:   health.List(),
		Version:    version.Version,
		Power:      s.powerStatus(),
		Resume:     s.resumeStatus(),
		Failover:   s.failoverStatus(),

		BondMode:     string(bondStatus.Mode),
		BondWhy:      bondStatus.Why,
		BondSpilling: bondStatus.Spilling,
		BondSticky:   bondStatus.Sticky,
		Budget:       s.budgetSummary(),
		QoS:          s.qosStatus(),

		Signal: sigStatus,

		LatencyTest: s.latencyStatus(),
	}
}

func (s *Server) qosStatus() *qos.Status {
	if s.opts.QoSStatus == nil {
		return nil
	}
	st := s.opts.QoSStatus()
	return &st
}

// handleQoS serves GET /api/qos (Smooth mode status) and POST /api/qos {"mode":"auto"|"off"}.
func (s *Server) handleQoS(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		if !allowLocalMutationOrigin(r) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		var req struct {
			Mode string `json:"mode"`
		}
		if err := decodeJSONBody(r.Body, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if strings.TrimSpace(req.Mode) == "" {
			writeJSONError(w, http.StatusBadRequest, `missing "mode" (off or auto)`)
			return
		}
		mode, err := qos.ParseMode(req.Mode)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		cfg := s.currentConfig()
		cfg.QoS.Mode = mode
		if err := s.updateConfig(cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if s.opts.SetQoSMode != nil {
			if err := s.opts.SetQoSMode(r.Context(), mode); err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		s.NotifyChange()
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st := s.qosStatus()
	if st == nil {
		st = &qos.Status{Mode: s.currentConfig().QoS.Mode, State: qos.StateUnavailable}
	}
	writeJSON(w, http.StatusOK, st)
}

type phoneSample struct {
	at     time.Time
	rx, tx uint64
	rate   PhoneRate
	valid  bool
}

// samplePhoneRates turns each session's byte counters into a recent per-phone rate,
// using the same >= 200 ms window as the aggregate rate. A baseline older than
// phoneRateStaleAfter is restarted instead of averaged, and phones without a fresh
// rate are left out of the result.
func (s *Server) samplePhoneRates(now time.Time, snaps []session.Snapshot) map[string]PhoneRate {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.phoneLast == nil {
		s.phoneLast = make(map[string]phoneSample)
	}
	var out map[string]PhoneRate
	seen := make(map[string]bool, len(snaps))
	for _, st := range snaps {
		seen[st.Serial] = true
		prev, ok := s.phoneLast[st.Serial]
		dt := now.Sub(prev.at)
		if !ok || st.RxBytes < prev.rx || st.TxBytes < prev.tx || dt > phoneRateStaleAfter {
			s.phoneLast[st.Serial] = phoneSample{at: now, rx: st.RxBytes, tx: st.TxBytes}
			continue
		}
		if dt >= 200*time.Millisecond {
			secs := dt.Seconds()
			prev = phoneSample{
				at: now, rx: st.RxBytes, tx: st.TxBytes, valid: true,
				rate: PhoneRate{
					RxMbps: float64(st.RxBytes-prev.rx) * 8 / (secs * 1e6),
					TxMbps: float64(st.TxBytes-prev.tx) * 8 / (secs * 1e6),
				},
			}
			s.phoneLast[st.Serial] = prev
		}
		if prev.valid {
			if out == nil {
				out = make(map[string]PhoneRate, len(snaps))
			}
			out[st.Serial] = prev.rate
		}
	}
	for serial := range s.phoneLast {
		if !seen[serial] {
			delete(s.phoneLast, serial)
		}
	}
	return out
}

func (s *Server) sampleThroughput(now time.Time, totalRx, totalTx uint64) (float64, float64) {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()

	if s.lastSample.IsZero() || totalRx < s.lastRx || totalTx < s.lastTx {
		s.lastSample = now
		s.lastRx = totalRx
		s.lastTx = totalTx
		return s.lastRxMbps, s.lastTxMbps
	}
	dt := now.Sub(s.lastSample)
	if dt >= 200*time.Millisecond {
		secs := dt.Seconds()
		s.lastRxMbps = float64(totalRx-s.lastRx) * 8 / (secs * 1e6)
		s.lastTxMbps = float64(totalTx-s.lastTx) * 8 / (secs * 1e6)
		s.lastSample = now
		s.lastRx = totalRx
		s.lastTx = totalTx
	}
	return s.lastRxMbps, s.lastTxMbps
}

// --- JSON-RPC 2.0 over Unix socket ---

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *Server) serveJSONRPC(br *bufio.Reader, conn net.Conn) {
	defer conn.Close()
	stop := context.AfterFunc(s.ctx, func() { _ = conn.Close() })
	defer stop()

	dec := json.NewDecoder(io.LimitReader(br, 4*maxJSONBodyBytes))
	enc := json.NewEncoder(conn)

	for {
		var req rpcRequest
		if err := dec.Decode(&req); err != nil {
			return
		}
		res, rpcErr := s.dispatchRPC(s.ctx, req.Method, req.Params)
		resp := rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
			Error:   rpcErr,
		}
		if err := enc.Encode(resp); err != nil {
			return
		}
	}
}

func (s *Server) dispatchRPC(ctx context.Context, method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "status":
		return s.buildTelemetry(ctx), nil
	case "devices":
		return s.collectDevices(ctx), nil
	case "primary":
		var p struct {
			Serial string `json:"serial"`
		}
		if err := unmarshalOptional(params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: err.Error()}
		}
		if err := s.setPrimary(p.Serial); err != nil {
			return nil, &rpcError{Code: -32000, Message: err.Error()}
		}
		return s.buildTelemetry(ctx), nil
	case "mode":
		var p struct {
			Serial string `json:"serial"`
			Mode   string `json:"mode"`
		}
		if err := unmarshalOptional(params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: err.Error()}
		}
		if err := s.setMode(p.Serial, p.Mode); err != nil {
			return nil, &rpcError{Code: -32000, Message: err.Error()}
		}
		return s.buildTelemetry(ctx), nil
	case "up":
		var p UpRequest
		if err := unmarshalOptional(params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: err.Error()}
		}
		if s.opts.Up == nil {
			return nil, &rpcError{Code: -32001, Message: "up handler unavailable"}
		}
		if err := s.opts.Up(ctx, p); err != nil {
			return nil, &rpcError{Code: -32000, Message: err.Error()}
		}
		return s.buildTelemetry(ctx), nil
	case "down":
		var p struct {
			Serial string `json:"serial"`
		}
		if err := unmarshalOptional(params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: err.Error()}
		}
		if err := s.downDevice(ctx, p.Serial); err != nil {
			return nil, &rpcError{Code: -32000, Message: err.Error()}
		}
		return s.buildTelemetry(ctx), nil
	case "flows":
		if s.opts.Stack == nil {
			return []netstack.FlowInfo{}, nil
		}
		return s.opts.Stack.ActiveFlows(), nil
	case "logs":
		var p struct {
			Limit int `json:"limit"`
		}
		_ = unmarshalOptional(params, &p)
		if p.Limit <= 0 {
			p.Limit = 100
		}
		var dnsLogs []dns.QueryStat
		if s.opts.DNS != nil {
			dnsLogs = s.opts.DNS.RecentQueries(p.Limit)
		}
		var events []LogEntry
		if s.opts.Logs != nil {
			events = s.opts.Logs(p.Limit)
		}
		return map[string]any{"dns": dnsLogs, "events": events}, nil
	case "config.get":
		return s.currentConfig(), nil
	case "config.set":
		var cfg config.Config
		if err := unmarshalOptional(params, &cfg); err != nil {
			return nil, &rpcError{Code: -32602, Message: err.Error()}
		}
		if err := s.updateConfig(cfg); err != nil {
			return nil, &rpcError{Code: -32000, Message: err.Error()}
		}
		return s.currentConfig(), nil
	case "doctor":
		var p struct {
			Recover bool `json:"recover"`
		}
		_ = unmarshalOptional(params, &p)
		if s.opts.Doctor == nil {
			return DoctorReport{Healthy: true}, nil
		}
		rep, err := s.opts.Doctor(ctx, p.Recover)
		if err != nil {
			return nil, &rpcError{Code: -32000, Message: err.Error()}
		}
		return rep, nil
	case "selftest":
		if s.opts.SelfTest == nil {
			return nil, &rpcError{Code: -32001, Message: "selftest handler unavailable"}
		}
		res, err := s.opts.SelfTest(ctx)
		if err != nil {
			return nil, &rpcError{Code: -32000, Message: err.Error()}
		}
		return res, nil
	default:
		return nil, &rpcError{Code: -32601, Message: fmt.Sprintf("method %q not found", method)}
	}
}

func unmarshalOptional(raw json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

// --- Helpers & Unix HTTP Multiplexer ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSONBody(r io.Reader, dst any) error {
	if r == nil {
		return errors.New("empty request body")
	}
	return json.NewDecoder(io.LimitReader(r, maxJSONBodyBytes)).Decode(dst)
}

func parseLimitParam(r *http.Request, def int) int {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	if n > 500 {
		return 500
	}
	return n
}

func allowLocalMutationOrigin(r *http.Request) bool {
	if isUnix, _ := r.Context().Value(unixConnCtxKey).(bool); isUnix {
		return true
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return slices.Contains([]string{"127.0.0.1", "localhost", "::1"}, host)
}

func addrString(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

type peekedConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *peekedConn) Read(p []byte) (int, error) {
	if c.br.Buffered() > 0 {
		return c.br.Read(p)
	}
	return c.Conn.Read(p)
}

type chanListener struct {
	addr   net.Addr
	ch     <-chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener(addr net.Addr, ch <-chan net.Conn) *chanListener {
	return &chanListener{
		addr:   addr,
		ch:     ch,
		closed: make(chan struct{}),
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case <-l.closed:
		return nil, net.ErrClosed
	case c, ok := <-l.ch:
		if !ok {
			return nil, net.ErrClosed
		}
		return c, nil
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return l.addr }
