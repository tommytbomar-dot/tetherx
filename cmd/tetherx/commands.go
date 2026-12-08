package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"text/tabwriter"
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
	"github.com/tetherx/tetherx/internal/proxy"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/transport"
	"github.com/tetherx/tetherx/internal/transport/adb"
	"github.com/tetherx/tetherx/internal/transport/aoa"
	"github.com/tetherx/tetherx/internal/transport/wireless"
	"github.com/tetherx/tetherx/internal/tun"
	"github.com/tetherx/tetherx/packaging"
)

const (
	companionComponent = "dev.tetherx.app/.MainActivity"
	defaultTUNName     = "tetherx0"
	autoWakeCooldown   = 30 * time.Second
)

var newDesktopProxyFn = desktopproxy.New

// --- Daemon ---

func cmdDaemon(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)
	system := fs.Bool("system", false, "Use system daemon paths (/etc/tetherx, /run/tetherx)")
	cfgPathFlag := fs.String("config", "", "Override config.toml path")
	sockFlag := fs.String("socket", "", "Override control Unix socket path")
	runtimeDirFlag := fs.String("runtime-dir", "", "Override runtime directory (socket & netstate.json)")
	stateDirFlag := fs.String("state-dir", "", "Override state directory (leases.json)")
	webuiFlag := fs.String("webui", "", "Override Web UI listen address")
	adbFlag := fs.String("adb", "", "Override ADB server address (default 127.0.0.1:5037)")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	paths := config.RuntimePaths(*system)
	if *runtimeDirFlag != "" {
		paths.RuntimeDir = *runtimeDirFlag
		paths.SocketFile = filepath.Join(paths.RuntimeDir, "tetherx.sock")
		paths.NetStateFile = filepath.Join(paths.RuntimeDir, "netstate.json")
		paths.ProxyStateFile = filepath.Join(paths.RuntimeDir, "proxystate.json")
	}
	if *stateDirFlag != "" {
		paths.StateDir = *stateDirFlag
		paths.LeasesFile = filepath.Join(paths.StateDir, "leases.json")
	}
	if *cfgPathFlag != "" {
		paths.ConfigFile = *cfgPathFlag
	}
	if *sockFlag != "" {
		paths.SocketFile = *sockFlag
	}

	cfg, err := loadOrCreateConfig(paths.ConfigFile)
	if err != nil {
		return err
	}
	if *webuiFlag != "" {
		cfg.Control.WebUIAddr = *webuiFlag
	}

	if err := os.MkdirAll(paths.RuntimeDir, 0o755); err != nil {
		return fmt.Errorf("create runtime dir %q: %w", paths.RuntimeDir, err)
	}
	if err := os.MkdirAll(paths.StateDir, 0o755); err != nil {
		return fmt.Errorf("create state dir %q: %w", paths.StateDir, err)
	}

	nm := netmgr.New(paths.NetStateFile, nil)
	recoveredStale, recErr := nm.RecoverIfStale()

	dp := newDesktopProxyFn(paths.ProxyStateFile, nil)
	recoveredProxy, proxyRecErr := dp.RecoverIfStale()

	leases, err := config.NewLeaseStore(paths.LeasesFile)
	if err != nil {
		return err
	}
	mgr := session.NewManager(leases)
	var dnsSrvRef atomic.Pointer[dns.Server]
	dnsDial := makeDNSDialer(mgr, &dnsSrvRef)
	dnsSrv, err := dns.NewServer(cfg.DNS, dnsDial)
	if err != nil {
		return err
	}
	dnsSrvRef.Store(dnsSrv)

	stackCfg, err := buildNetstackConfig(cfg)
	if err != nil {
		return err
	}
	stk, err := netstack.New(stackCfg, mgr, dnsSrv)
	if err != nil {
		return err
	}
	defer stk.Close()

	d := newDaemonRuntime(cfg, paths, mgr, stk, dnsSrv, nm, dp, stackCfg, *adbFlag)
	if recErr != nil {
		d.logf("warn", "stale netstate recovery failed: %v", recErr)
	} else if recoveredStale {
		d.logf("info", "recovered stale host route/DNS snapshot from %s", paths.NetStateFile)
	}
	if proxyRecErr != nil {
		d.logf("warn", "stale proxystate recovery failed: %v", proxyRecErr)
	} else if recoveredProxy {
		d.logf("info", "recovered stale GNOME desktop proxy snapshot from %s", paths.ProxyStateFile)
	}

	daemonCtx, daemonCancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		daemonCancel()
		d.closeAllSessions()
		d.cleanupTUNAndGateway()
		wg.Wait()
		d.wg.Wait()
	}()

	d.initTUN(&wg)

	if err := d.startProxies(daemonCtx, &wg); err != nil {
		return err
	}

	sockMode := os.FileMode(0o600)
	if *system {
		sockMode = 0o660
	}
	liveCfg := d.getConfig()
	ctrlSrv := control.NewServer(control.Options{
		WebUIAddr:   liveCfg.Control.WebUIAddr,
		SocketPath:  paths.SocketFile,
		SocketMode:  sockMode,
		ConfigPath:  paths.ConfigFile,
		Config:      liveCfg,
		Manager:     mgr,
		Stack:       stk,
		DNS:         dnsSrv,
		ADB:         d.adb,
		GetConfig:   d.getConfig,
		SaveConfig:  d.saveConfig,
		Up:          d.upDevice,
		Down:        d.downDevice,
		ListDevices: d.listDevices,
		Doctor: func(c context.Context, rec bool) (control.DoctorReport, error) {
			return runDoctorChecks(c, paths, rec), nil
		},
		Logs:              d.recentLogs,
		TUNStatus:         d.getTUNStatus,
		SystemProxyStatus: d.getSystemProxyStatus,
		SelfTest:          d.runSelfTest,
		SetupTUN:          d.setupTUN,
		OnModeChange:       d.changeMode,
		PairWireless:       d.pairWireless,
		ListWirelessPeers:  d.listWirelessPeers,
		RemoveWirelessPeer: d.removeWirelessPeer,
		LicenseStatus:      d.licenseStatus,
		ActivateLicense:    d.activateLicense,
		DeactivateLicense:  d.deactivateLicense,
	})
	mgr.SetOnChange(func() {
		dnsSrv.CloseIdleConnections()
		d.syncGateway()
		ctrlSrv.NotifyChange()
	})

	if err := ctrlSrv.Start(daemonCtx); err != nil {
		return err
	}
	defer ctrlSrv.Close()

	d.devMu.Lock()
	d.runCtx = daemonCtx
	d.devMu.Unlock()

	d.logf("info", "daemon started (webui=http://%s socks5=%s http=%s socket=%s tun=%v)",
		ctrlSrv.HTTPAddr(), liveCfg.Proxy.Socks5Addr, liveCfg.Proxy.HTTPAddr, paths.SocketFile, d.getTUNStatus().Available)
	fmt.Fprintf(stdout, "TetherX daemon running:\n  Web UI:      http://%s\n  SOCKS5:      %s\n  HTTP Proxy:  %s\n  ControlSock: %s\n",
		ctrlSrv.HTTPAddr(), liveCfg.Proxy.Socks5Addr, liveCfg.Proxy.HTTPAddr, paths.SocketFile)

	wg.Add(1)
	go func() {
		defer wg.Done()
		d.adbSupervisorLoop(daemonCtx, ctrlSrv)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		d.wirelessSupervisorLoop(daemonCtx, ctrlSrv)
	}()

	if d.isAOASupported() && (strings.EqualFold(liveCfg.Transport.Preferred, "aoa") || liveCfg.Transport.AOAAutoSwitch) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d.aoaSupervisorLoop(daemonCtx, ctrlSrv)
		}()
	} else if d.isAOASupported() {
		d.logf("info", "USB AOA probing disabled under default transport=auto (aoa_auto_switch=false)")
	}

	<-daemonCtx.Done()
	d.logf("info", "daemon shutting down")
	return nil
}

type daemonRuntime struct {
	paths     config.Paths
	mgr       *session.Manager
	stk       *netstack.Stack
	dnsSrv    *dns.Server
	adb       *adb.Client
	netMgr    *netmgr.Manager
	deskProxy *desktopproxy.Manager
	stackCfg  netstack.Config

	cfgMu sync.RWMutex
	cfg   config.Config

	tunMu   sync.RWMutex
	tunDev  *tun.Device
	tunName string
	tunInfo control.TUNInfo
	gwMu    sync.Mutex

	proxyMu       sync.Mutex
	socks5Proxies []*proxy.SOCKS5
	httpProxies   []*proxy.HTTPConnect

	devMu            sync.Mutex
	observed         map[string]transport.DeviceEvent
	adbObserved      map[string]transport.DeviceEvent
	aoaObserved      map[string]aoa.USBDeviceInfo
	wirelessObserved map[string]wireless.Peer
	promptedAOA      map[string]bool
	suppressed       map[string]bool
	desiredMode      map[string]string
	connecting       map[string]bool
	lastWake         map[string]time.Time
	wakeCooldown     time.Duration
	runCtx           context.Context
	wirelessStore    *wireless.Store
	licenseStore     *license.Store
	wirelessGen      uint64

	aoaSupportedFn func() bool
	aoaConnectFn   func(ctx context.Context, serial string) (transport.Link, error)
	aoaScanFn      func(ctx context.Context) ([]aoa.USBDeviceInfo, error)

	logMu sync.Mutex
	logs  []control.LogEntry

	wg sync.WaitGroup
}

func newDaemonRuntime(cfg config.Config, paths config.Paths, mgr *session.Manager, stk *netstack.Stack, dnsSrv *dns.Server, nm *netmgr.Manager, dp *desktopproxy.Manager, stackCfg netstack.Config, adbAddr string) *daemonRuntime {
	var wStore *wireless.Store
	if strings.TrimSpace(paths.StateDir) != "" {
		if st, err := wireless.NewStore(filepath.Join(paths.StateDir, "wireless_peers.json")); err == nil {
			wStore = st
		}
	}
	licStore := license.NewStore(paths.LicenseFile, nil)
	return &daemonRuntime{
		paths:            paths,
		mgr:              mgr,
		stk:              stk,
		dnsSrv:           dnsSrv,
		adb:              adb.NewClient(adbAddr),
		netMgr:           nm,
		deskProxy:        dp,
		stackCfg:         stackCfg,
		cfg:              cfg,
		tunInfo:          control.TUNInfo{Available: false, Reason: "initializing"},
		observed:         make(map[string]transport.DeviceEvent),
		adbObserved:      make(map[string]transport.DeviceEvent),
		aoaObserved:      make(map[string]aoa.USBDeviceInfo),
		wirelessObserved: make(map[string]wireless.Peer),
		wirelessStore:    wStore,
		licenseStore:     licStore,
		promptedAOA:      make(map[string]bool),
		suppressed:       make(map[string]bool),
		desiredMode:      make(map[string]string),
		connecting:       make(map[string]bool),
		lastWake:         make(map[string]time.Time),
		wakeCooldown:     autoWakeCooldown,
		aoaSupportedFn:   aoa.Supported,
		aoaConnectFn:     aoa.Connect,
		aoaScanFn:        aoa.Scan,
	}
}

func (d *daemonRuntime) initTUN(wg *sync.WaitGroup) {
	dev, err := tun.Open(defaultTUNName, d.stackCfg.MTU)
	if err != nil {
		d.setTUNStatus(control.TUNInfo{
			Available: false,
			Reason:    fmt.Sprintf("unprivileged proxy mode (%v)", err),
		})
		d.logf("info", "TUN %s unavailable (%v); continuing in unprivileged proxy + Reverse Tether mode", defaultTUNName, err)
		return
	}

	v4Prefix := netip.PrefixFrom(d.stackCfg.GatewayV4, d.stackCfg.SubnetV4.Bits())
	var v6Prefix netip.Prefix
	if d.stackCfg.IPv6Mode == "" || d.stackCfg.IPv6Mode == "auto" {
		v6Prefix = netip.PrefixFrom(d.stackCfg.GatewayV6, d.stackCfg.SubnetV6.Bits())
	}
	if err := dev.Configure(v4Prefix, v6Prefix); err != nil {
		_ = dev.Close()
		d.setTUNStatus(control.TUNInfo{
			Available: false,
			Reason:    fmt.Sprintf("TUN configuration failed (%v)", err),
		})
		d.logf("warn", "TUN %s configure failed (%v); continuing in unprivileged proxy mode", defaultTUNName, err)
		return
	}

	d.tunMu.Lock()
	d.tunDev = dev
	d.tunName = dev.Name()
	d.tunInfo = control.TUNInfo{
		Available: true,
		Name:      dev.Name(),
		Reason:    "ready (waiting for forward device)",
	}
	d.tunMu.Unlock()

	d.stk.AttachTUN(dev)
	d.logf("info", "TUN interface %s configured (v4=%s v6=%s mtu=%d)", dev.Name(), v4Prefix, v6Prefix, dev.MTU())

	wg.Add(1)
	go func() {
		defer wg.Done()
		bufSize := d.stackCfg.MTU + 128
		if bufSize < 65536 {
			bufSize = 65536
		}
		buf := make([]byte, bufSize)
		for {
			n, rerr := dev.Read(buf)
			if rerr != nil {
				return
			}
			d.stk.InjectForwardPacket(buf[:n])
		}
	}()
}

func (d *daemonRuntime) syncGateway() {
	d.tunMu.RLock()
	tunName := d.tunName
	if tunName == "" && d.tunDev != nil {
		tunName = d.tunDev.Name()
	}
	d.tunMu.RUnlock()

	d.gwMu.Lock()
	defer d.gwMu.Unlock()

	hasForward := d.mgr.PrimaryForward() != nil
	if tunName != "" && d.netMgr != nil {
		if hasForward && !d.netMgr.Active() {
			dnsServers := tunDNSServers(d.getConfig(), d.stackCfg)
			if err := d.netMgr.EnableGateway(tunName, dnsServers); err != nil {
				d.logf("warn", "enable gateway on %s failed: %v", tunName, err)
				d.setTUNStatus(control.TUNInfo{
					Available: true,
					Name:      tunName,
					Reason:    fmt.Sprintf("gateway error (%v)", err),
				})
			} else {
				d.setTUNStatus(control.TUNInfo{
					Available: true,
					Name:      tunName,
					Reason:    "gateway active",
				})
				d.logf("info", "system-wide Forward Tether gateway enabled on %s", tunName)
			}
		} else if !hasForward && d.netMgr.Active() {
			if err := d.netMgr.DisableGateway(); err != nil {
				d.logf("warn", "disable gateway on %s failed: %v", tunName, err)
			} else {
				d.setTUNStatus(control.TUNInfo{
					Available: true,
					Name:      tunName,
					Reason:    "ready (waiting for forward device)",
				})
				d.logf("info", "system-wide Forward Tether gateway disabled; host routes restored")
			}
		}
	}

	if d.deskProxy != nil {
		tunActive := d.netMgr != nil && d.netMgr.Active()
		cfg := d.getConfig()
		if !tunActive && hasForward && cfg.Proxy.AutoSystemProxy {
			httpHost, httpPort := parseProxyHostPort(cfg.Proxy.HTTPAddr)
			socksHost, socksPort := parseProxyHostPort(cfg.Proxy.Socks5Addr)
			if httpPort > 0 || socksPort > 0 {
				wasActive := d.deskProxy.Active()
				ignoreHosts := []string{"localhost", "127.0.0.0/8", "::1", "10.214.0.0/24", "fd7e:7e40::/64"}
				if err := d.deskProxy.Enable(httpHost, httpPort, socksHost, socksPort, ignoreHosts); err != nil {
					d.logf("warn", "enable GNOME desktop proxy failed: %v", err)
				} else if !wasActive && d.deskProxy.Active() {
					d.logf("info", "GNOME desktop proxy enabled (http=%s:%d socks=%s:%d)", httpHost, httpPort, socksHost, socksPort)
				}
			}
		} else if d.deskProxy.Active() {
			if err := d.deskProxy.Disable(); err != nil {
				d.logf("warn", "disable GNOME desktop proxy failed: %v", err)
			} else {
				d.logf("info", "GNOME desktop proxy disabled; prior desktop proxy restored")
			}
		}
	}
}

func parseProxyHostPort(addr string) (string, int) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", 0
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p <= 0 {
		return "", 0
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return host, p
}

func (d *daemonRuntime) cleanupTUNAndGateway() {
	d.gwMu.Lock()
	if d.deskProxy != nil {
		if err := d.deskProxy.Disable(); err != nil {
			d.logf("warn", "GNOME desktop proxy cleanup failed: %v", err)
		}
	}
	if d.netMgr != nil {
		if err := d.netMgr.DisableGateway(); err != nil {
			d.logf("warn", "gateway cleanup failed: %v", err)
		}
	}
	d.gwMu.Unlock()

	d.stk.AttachTUN(nil)

	d.tunMu.Lock()
	dev := d.tunDev
	d.tunDev = nil
	d.tunName = ""
	if dev != nil {
		d.tunInfo = control.TUNInfo{Available: false, Reason: "stopped"}
	}
	d.tunMu.Unlock()

	if dev != nil {
		_ = dev.Close()
	}
}

func (d *daemonRuntime) setTUNStatus(info control.TUNInfo) {
	d.tunMu.Lock()
	d.tunInfo = info
	d.tunMu.Unlock()
}

func (d *daemonRuntime) getTUNStatus() control.TUNInfo {
	d.tunMu.RLock()
	defer d.tunMu.RUnlock()
	return d.tunInfo
}

func (d *daemonRuntime) getSystemProxyStatus() control.SystemProxyInfo {
	if d.deskProxy == nil {
		return control.SystemProxyInfo{Available: false, Reason: "disabled"}
	}
	avail, active, reason := d.deskProxy.Status()
	return control.SystemProxyInfo{
		Available: avail,
		Active:    active,
		Reason:    reason,
	}
}

func (d *daemonRuntime) getConfig() config.Config {
	d.cfgMu.RLock()
	defer d.cfgMu.RUnlock()
	return d.cfg
}

func (d *daemonRuntime) saveConfig(cfg config.Config) error {
	if err := config.Save(d.paths.ConfigFile, cfg); err != nil {
		return err
	}
	d.cfgMu.Lock()
	d.cfg = cfg
	d.cfgMu.Unlock()
	if d.stk != nil {
		d.stk.SetUserAgentMask(cfg.Network.MaskUserAgent, cfg.Network.UserAgent)
	}
	d.proxyMu.Lock()
	for _, p := range d.socks5Proxies {
		p.SetUserAgentMask(cfg.Network.MaskUserAgent, cfg.Network.UserAgent)
	}
	for _, p := range d.httpProxies {
		p.SetUserAgentMask(cfg.Network.MaskUserAgent, cfg.Network.UserAgent)
	}
	d.proxyMu.Unlock()
	d.syncGateway()
	d.logf("info", "configuration saved to %s", d.paths.ConfigFile)
	return nil
}

func (d *daemonRuntime) logf(level, format string, args ...any) {
	entry := control.LogEntry{
		Timestamp: time.Now(),
		Level:     level,
		Message:   fmt.Sprintf(format, args...),
	}
	d.logMu.Lock()
	d.logs = append(d.logs, entry)
	if len(d.logs) > 200 {
		d.logs = d.logs[len(d.logs)-200:]
	}
	d.logMu.Unlock()
}

func (d *daemonRuntime) recentLogs(limit int) []control.LogEntry {
	d.logMu.Lock()
	defer d.logMu.Unlock()
	if len(d.logs) == 0 {
		return nil
	}
	n := len(d.logs)
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]control.LogEntry, n)
	for i := 0; i < n; i++ {
		out[i] = d.logs[len(d.logs)-1-i]
	}
	return out
}

func (d *daemonRuntime) startProxies(ctx context.Context, wg *sync.WaitGroup) error {
	cfg := d.getConfig()
	v4Sub, _ := netip.ParsePrefix(cfg.Network.SubnetV4)
	v6Sub, _ := netip.ParsePrefix(cfg.Network.SubnetV6)

	if cfg.Proxy.Socks5Addr != "" {
		ln, err := net.Listen("tcp", cfg.Proxy.Socks5Addr)
		if err != nil {
			return fmt.Errorf("listen SOCKS5 %q: %w", cfg.Proxy.Socks5Addr, err)
		}
		d.cfgMu.Lock()
		d.cfg.Proxy.Socks5Addr = ln.Addr().String()
		d.cfgMu.Unlock()
		s5 := proxy.NewSOCKS5(ln.Addr().String(), d.mgr.PrimaryForward, d.dnsSrv)
		s5.SetManager(d.mgr)
		s5.SetSubnets(v4Sub, v6Sub)
		s5.SetIPv6Mode(cfg.Network.IPv6Mode)
		s5.SetUserAgentMask(cfg.Network.MaskUserAgent, cfg.Network.UserAgent)
		d.proxyMu.Lock()
		d.socks5Proxies = append(d.socks5Proxies, s5)
		d.proxyMu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer ln.Close()
			_ = s5.Serve(ctx, ln)
		}()
	}

	if cfg.Proxy.HTTPAddr != "" {
		ln, err := net.Listen("tcp", cfg.Proxy.HTTPAddr)
		if err != nil {
			return fmt.Errorf("listen HTTP proxy %q: %w", cfg.Proxy.HTTPAddr, err)
		}
		d.cfgMu.Lock()
		d.cfg.Proxy.HTTPAddr = ln.Addr().String()
		d.cfgMu.Unlock()
		hc := proxy.NewHTTPConnect(ln.Addr().String(), d.mgr.PrimaryForward, d.dnsSrv)
		hc.SetManager(d.mgr)
		hc.SetSubnets(v4Sub, v6Sub)
		hc.SetIPv6Mode(cfg.Network.IPv6Mode)
		hc.SetUserAgentMask(cfg.Network.MaskUserAgent, cfg.Network.UserAgent)
		d.proxyMu.Lock()
		d.httpProxies = append(d.httpProxies, hc)
		d.proxyMu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer ln.Close()
			_ = hc.Serve(ctx, ln)
		}()
	}

	// Optional per-device proxy listeners supporting both SOCKS5 and HTTP CONNECT.
	for serial, devCfg := range cfg.Devices {
		if devCfg.DeviceProxyPort <= 0 {
			continue
		}
		devSerial := serial
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(devCfg.DeviceProxyPort))
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("listen device proxy %s (%s): %w", devSerial, addr, err)
		}
		sel := func() *session.Session {
			return d.mgr.BySerial(devSerial)
		}
		devS5 := proxy.NewSOCKS5(addr, sel, d.dnsSrv)
		devS5.SetManager(d.mgr)
		devS5.SetSubnets(v4Sub, v6Sub)
		devS5.SetIPv6Mode(cfg.Network.IPv6Mode)
		devS5.SetUserAgentMask(cfg.Network.MaskUserAgent, cfg.Network.UserAgent)
		devHC := proxy.NewHTTPConnect(addr, sel, d.dnsSrv)
		devHC.SetManager(d.mgr)
		devHC.SetSubnets(v4Sub, v6Sub)
		devHC.SetIPv6Mode(cfg.Network.IPv6Mode)
		devHC.SetUserAgentMask(cfg.Network.MaskUserAgent, cfg.Network.UserAgent)
		d.proxyMu.Lock()
		d.socks5Proxies = append(d.socks5Proxies, devS5)
		d.httpProxies = append(d.httpProxies, devHC)
		d.proxyMu.Unlock()

		wg.Add(1)
		go func() {
			defer wg.Done()
			d.serveDualDeviceProxy(ctx, ln, devS5, devHC)
		}()
	}

	return nil
}

func (d *daemonRuntime) serveDualDeviceProxy(ctx context.Context, ln net.Listener, s5 *proxy.SOCKS5, hc *proxy.HTTPConnect) {
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	defer ln.Close()

	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			br := bufio.NewReader(c)
			first, err := br.Peek(1)
			_ = c.SetReadDeadline(time.Time{})
			if err != nil {
				_ = c.Close()
				return
			}
			pc := &bufioConn{Conn: c, br: br}
			if first[0] == 0x05 {
				s5.HandleConn(ctx, pc)
			} else {
				hc.HandleConn(ctx, pc)
			}
		}(conn)
	}
}

func (d *daemonRuntime) adbSupervisorLoop(ctx context.Context, ctrlSrv *control.Server) {
	d.devMu.Lock()
	d.runCtx = ctx
	d.devMu.Unlock()

	backoff := 1 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		ch, err := d.adb.TrackDevices(ctx)
		if err != nil {
			d.logf("warn", "adb track-devices unavailable: %v", err)
			t := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			if backoff < 10*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = 1 * time.Second
		for events := range ch {
			d.handleDeviceSnapshot(ctx, events, ctrlSrv)
		}
	}
}

type connectCandidate struct {
	serial    string
	transport string
	wake      bool
}

func (d *daemonRuntime) isAOASupported() bool {
	if d.aoaSupportedFn != nil {
		return d.aoaSupportedFn()
	}
	return aoa.Supported()
}

func (d *daemonRuntime) aoaConnect(ctx context.Context, serial string) (transport.Link, error) {
	if d.aoaConnectFn != nil {
		return d.aoaConnectFn(ctx, serial)
	}
	return aoa.Connect(ctx, serial)
}

func (d *daemonRuntime) aoaSupervisorLoop(ctx context.Context, ctrlSrv *control.Server) {
	d.devMu.Lock()
	if d.runCtx == nil {
		d.runCtx = ctx
	}
	d.devMu.Unlock()

	w, err := aoa.NewWatcher()
	if err != nil {
		d.logf("warn", "usb aoa watcher unavailable: %v", err)
		return
	}

	if uw, ok := w.(interface {
		USBDevices(context.Context) (<-chan []aoa.USBDeviceInfo, error)
	}); ok {
		ch, err := uw.USBDevices(ctx)
		if err != nil {
			d.logf("warn", "usb aoa scan unavailable: %v", err)
			return
		}
		for devs := range ch {
			d.handleAOASnapshot(ctx, devs, ctrlSrv)
		}
		return
	}

	ch, err := w.Events(ctx)
	if err != nil {
		d.logf("warn", "usb aoa events unavailable: %v", err)
		return
	}
	for events := range ch {
		infos := make([]aoa.USBDeviceInfo, 0, len(events))
		for _, ev := range events {
			infos = append(infos, aoa.USBDeviceInfo{
				Serial: ev.Serial,
				InAOA:  ev.State == "aoa",
			})
		}
		d.handleAOASnapshot(ctx, infos, ctrlSrv)
	}
}

func (d *daemonRuntime) handleDeviceSnapshot(ctx context.Context, events []transport.DeviceEvent, ctrlSrv *control.Server) {
	present := make(map[string]transport.DeviceEvent, len(events))
	for _, ev := range events {
		present[ev.Serial] = ev
	}

	cfg := d.getConfig()
	var disconnected []*session.Session

	d.devMu.Lock()
	for serial := range d.adbObserved {
		if ev, ok := present[serial]; !ok || ev.State != "device" {
			if sess := d.mgr.BySerial(serial); sess != nil && sess.Stats().Transport == transport.KindADB {
				disconnected = append(disconnected, sess)
			}
			if _, inAOA := d.aoaObserved[serial]; !inAOA {
				delete(d.suppressed, serial)
				delete(d.promptedAOA, serial)
			}
		}
	}
	d.adbObserved = present
	d.observed = d.mergeObservedLocked(cfg)
	candidates, optInPrompts, toClose := d.reconcileLocked(cfg)
	d.devMu.Unlock()

	d.applySnapshotActions(ctx, append(disconnected, toClose...), candidates, optInPrompts, ctrlSrv)
}

func (d *daemonRuntime) handleAOASnapshot(ctx context.Context, devs []aoa.USBDeviceInfo, ctrlSrv *control.Server) {
	present := make(map[string]aoa.USBDeviceInfo, len(devs))
	for _, dev := range devs {
		present[dev.Serial] = dev
	}

	cfg := d.getConfig()
	var disconnected []*session.Session

	d.devMu.Lock()
	for serial := range d.aoaObserved {
		if _, ok := present[serial]; !ok {
			if sess := d.mgr.BySerial(serial); sess != nil && sess.Stats().Transport == transport.KindAOA {
				disconnected = append(disconnected, sess)
			}
			if adbEv, okADB := d.adbObserved[serial]; !okADB || adbEv.State != "device" {
				delete(d.suppressed, serial)
			}
			delete(d.promptedAOA, serial)
		}
	}
	d.aoaObserved = present
	d.observed = d.mergeObservedLocked(cfg)
	candidates, optInPrompts, toClose := d.reconcileLocked(cfg)
	d.devMu.Unlock()

	d.applySnapshotActions(ctx, append(disconnected, toClose...), candidates, optInPrompts, ctrlSrv)
}

func (d *daemonRuntime) wirelessSupervisorLoop(ctx context.Context, ctrlSrv *control.Server) {
	if d.wirelessStore == nil {
		return
	}
	scanOnce := func() {
		d.devMu.Lock()
		gen := d.wirelessGen
		d.devMu.Unlock()

		peers := d.wirelessStore.List()
		present := make(map[string]wireless.Peer, len(peers))
		for _, peer := range peers {
			if s := d.mgr.BySerial(peer.DeviceID); s != nil && !s.IsClosed() && s.Stats().Transport == transport.KindWireless {
				present[peer.DeviceID] = peer
				continue
			}
			if host, ok := wireless.ProbeAndResolveHost(ctx, peer); ok {
				if host != peer.Host {
					peer.Host = host
					_ = d.wirelessStore.Upsert(peer)
				}
				present[peer.DeviceID] = peer
			}
		}
		d.handleWirelessSnapshot(ctx, present, gen, ctrlSrv)
	}

	scanOnce()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			scanOnce()
		}
	}
}

func (d *daemonRuntime) handleWirelessSnapshot(ctx context.Context, present map[string]wireless.Peer, gen uint64, ctrlSrv *control.Server) {
	cfg := d.getConfig()
	var disconnected []*session.Session

	d.devMu.Lock()
	if d.wirelessGen != gen {
		d.devMu.Unlock()
		return
	}
	for serial := range d.wirelessObserved {
		if _, ok := present[serial]; !ok {
			if sess := d.mgr.BySerial(serial); sess != nil && sess.Stats().Transport == transport.KindWireless {
				disconnected = append(disconnected, sess)
			}
			if _, okADB := d.adbObserved[serial]; !okADB {
				if _, okAOA := d.aoaObserved[serial]; !okAOA {
					delete(d.suppressed, serial)
				}
			}
		}
	}
	d.wirelessObserved = present
	d.observed = d.mergeObservedLocked(cfg)
	candidates, optInPrompts, toClose := d.reconcileLocked(cfg)
	d.devMu.Unlock()

	d.applySnapshotActions(ctx, append(disconnected, toClose...), candidates, optInPrompts, ctrlSrv)
}

func (d *daemonRuntime) pairWireless(ctx context.Context, req control.WirelessPairRequest) (control.WirelessPeerSummary, error) {
	if !d.isProUnlocked() {
		return control.WirelessPeerSummary{}, fmt.Errorf("Wireless Mode requires TetherX Pro ($9.99 lifetime) — activate in the dashboard, run 'tetherx activate <key>', or visit %s", license.DefaultCheckoutURL)
	}
	if d.wirelessStore == nil {
		return control.WirelessPeerSummary{}, errors.New("wireless store unavailable")
	}
	rawURI := strings.TrimSpace(req.URI)
	rawCode := strings.TrimSpace(req.Code)

	var (
		peer wireless.Peer
		err  error
	)
	if strings.HasPrefix(strings.ToLower(rawURI), "tetherx://") {
		info, perr := wireless.ParsePairingURI(rawURI)
		if perr != nil {
			return control.WirelessPeerSummary{}, perr
		}
		peer, err = wireless.Pair(ctx, info, d.wirelessStore)
	} else {
		code := rawCode
		if code == "" {
			code = rawURI
		}
		port := req.Port
		if port <= 0 {
			port = wireless.DefaultPort
		}
		peer, err = wireless.PairWithCode(ctx, strings.TrimSpace(req.Host), port, code, d.wirelessStore)
	}
	if err != nil {
		return control.WirelessPeerSummary{}, err
	}
	d.logf("info", "paired wireless phone %s (%s:%d)", peer.DeviceID, peer.Host, peer.Port)

	runCtx := ctx
	d.devMu.Lock()
	if d.runCtx != nil {
		runCtx = d.runCtx
	}
	d.wirelessGen++
	delete(d.suppressed, peer.DeviceID)
	d.wirelessObserved[peer.DeviceID] = peer
	d.observed = d.mergeObservedLocked(d.getConfig())
	usbActive := d.hasActiveUSBSessionLocked()
	preferWifi := strings.EqualFold(d.getConfig().Transport.Preferred, string(transport.KindWireless))
	d.devMu.Unlock()

	if usbActive && !preferWifi {
		d.logf("info", "paired wireless phone %s (%s:%d) — will connect automatically when USB is unplugged", peer.DeviceID, peer.Host, peer.Port)
	} else if existing := d.mgr.BySerial(peer.DeviceID); existing == nil || existing.IsClosed() {
		d.wg.Add(1)
		go func() {
			defer d.wg.Done()
			_ = d.tryConnect(runCtx, peer.DeviceID, "", string(transport.KindWireless), false)
		}()
	}
	return control.WirelessPeerSummary{
		DeviceID:  peer.DeviceID,
		Name:      peer.Name,
		Host:      peer.Host,
		Port:      peer.Port,
		SSID:      peer.SSID,
		Connected: d.mgr.BySerial(peer.DeviceID) != nil,
	}, nil
}

func (d *daemonRuntime) listWirelessPeers() []control.WirelessPeerSummary {
	if d.wirelessStore == nil {
		return nil
	}
	peers := d.wirelessStore.List()
	out := make([]control.WirelessPeerSummary, 0, len(peers))
	for _, p := range peers {
		sess := d.mgr.BySerial(p.DeviceID)
		out = append(out, control.WirelessPeerSummary{
			DeviceID:  p.DeviceID,
			Name:      p.Name,
			Host:      p.Host,
			Port:      p.Port,
			SSID:      p.SSID,
			Connected: sess != nil && !sess.IsClosed() && sess.Stats().Transport == transport.KindWireless,
		})
	}
	return out
}

func (d *daemonRuntime) removeWirelessPeer(deviceID string) error {
	if d.wirelessStore == nil {
		return nil
	}
	if err := d.wirelessStore.Remove(deviceID); err != nil {
		return err
	}
	if sess := d.mgr.BySerial(deviceID); sess != nil && !sess.IsClosed() && sess.Stats().Transport == transport.KindWireless {
		_ = sess.Close()
	}
	d.devMu.Lock()
	d.wirelessGen++
	delete(d.wirelessObserved, deviceID)
	d.observed = d.mergeObservedLocked(d.getConfig())
	d.devMu.Unlock()
	return nil
}

func (d *daemonRuntime) isProUnlocked() bool {
	if d.licenseStore == nil {
		return true
	}
	return d.licenseStore.IsPro()
}

func (d *daemonRuntime) licenseStatus() license.Status {
	if d.licenseStore == nil {
		return license.NewUnlockedForTest().Status()
	}
	return d.licenseStore.Status()
}

func (d *daemonRuntime) activateLicense(key string) (license.Status, error) {
	if d.licenseStore == nil {
		return license.Status{}, errors.New("license store unavailable")
	}
	st, err := d.licenseStore.Activate(key)
	if err != nil {
		return license.Status{}, err
	}
	d.logf("info", "TetherX Pro activated (order=%s)", valueOrDash(st.OrderID))
	return st, nil
}

func (d *daemonRuntime) deactivateLicense() error {
	if d.licenseStore == nil {
		return nil
	}
	return d.licenseStore.Deactivate()
}

func (d *daemonRuntime) applySnapshotActions(ctx context.Context, disconnected []*session.Session, candidates []connectCandidate, optInPrompts []string, ctrlSrv *control.Server) {
	for _, sess := range disconnected {
		if sess != nil {
			serial := sess.Serial()
			_ = sess.Close()
			d.logf("info", "device %s detached", serial)
		}
	}
	for _, serial := range optInPrompts {
		d.logf("info", "device %s detected over USB; AOA opt-in available (MTP preserved; enable aoa_auto_switch or run 'tetherx up %s --transport aoa')", serial, serial)
	}
	if ctrlSrv != nil {
		ctrlSrv.NotifyChange()
	}

	for _, cand := range candidates {
		c := cand
		d.wg.Add(1)
		go func() {
			defer d.wg.Done()
			_ = d.tryConnect(ctx, c.serial, "", c.transport, c.wake)
		}()
	}
}

func (d *daemonRuntime) probedDeviceLocked(serial string) transport.ProbedDevice {
	probed := transport.ProbedDevice{Serial: serial}
	if ev, ok := d.adbObserved[serial]; ok {
		probed.ADBState = ev.State
	}
	if u, ok := d.aoaObserved[serial]; ok {
		probed.USBVid = u.VID
		probed.USBPid = u.PID
		if u.InAOA {
			probed.AOAProtocol = 1
		}
	}
	if _, ok := d.wirelessObserved[serial]; ok {
		probed.WirelessReachable = true
	}
	return probed
}

func (d *daemonRuntime) mergeObservedLocked(cfg config.Config) map[string]transport.DeviceEvent {
	merged := make(map[string]transport.DeviceEvent, len(d.adbObserved)+len(d.aoaObserved)+len(d.wirelessObserved))
	for serial, ev := range d.adbObserved {
		merged[serial] = ev
	}
	for serial, u := range d.aoaObserved {
		if ev, ok := merged[serial]; ok && ev.State == "device" {
			continue
		}
		state := "usb"
		if u.InAOA {
			state = "aoa"
		} else if transport.SelectAction(cfg, d.probedDeviceLocked(serial)) == transport.ActionPromptAOAOptIn {
			state = "aoa-opt-in"
		}
		if _, ok := merged[serial]; !ok || u.InAOA {
			merged[serial] = transport.DeviceEvent{
				Serial: serial,
				State:  state,
				Kind:   transport.KindAOA,
			}
		}
	}
	for serial := range d.wirelessObserved {
		if ev, ok := merged[serial]; !ok || (ev.State != "device" && ev.State != "aoa") {
			merged[serial] = transport.DeviceEvent{
				Serial: serial,
				State:  "wireless",
				Kind:   transport.KindWireless,
			}
		}
	}
	return merged
}

func (d *daemonRuntime) hasActiveUSBSessionLocked() bool {
	for _, s := range d.mgr.All() {
		if s == nil || s.IsClosed() {
			continue
		}
		k := s.Stats().Transport
		if k == transport.KindADB || k == transport.KindAOA {
			return true
		}
	}
	return false
}

func (d *daemonRuntime) reconcileLocked(cfg config.Config) ([]connectCandidate, []string, []*session.Session) {
	seen := make(map[string]struct{}, len(d.adbObserved)+len(d.aoaObserved)+len(d.wirelessObserved))
	for serial := range d.adbObserved {
		seen[serial] = struct{}{}
	}
	for serial := range d.aoaObserved {
		seen[serial] = struct{}{}
	}
	for serial := range d.wirelessObserved {
		seen[serial] = struct{}{}
	}
	serials := make([]string, 0, len(seen))
	for serial := range seen {
		serials = append(serials, serial)
	}
	slices.Sort(serials)

	usbActive := d.hasActiveUSBSessionLocked()
	proUnlocked := d.isProUnlocked()
	activeCount := 0
	for _, s := range d.mgr.All() {
		if s != nil && !s.IsClosed() {
			activeCount++
		}
	}
	var candidates []connectCandidate
	var optInPrompts []string
	var toClose []*session.Session
	for _, serial := range serials {
		if d.suppressed[serial] || d.connecting[serial] {
			continue
		}
		probed := d.probedDeviceLocked(serial)
		action := transport.SelectAction(cfg, probed)
		alreadyActive := false
		if s := d.mgr.BySerial(serial); s != nil && !s.IsClosed() {
			// Seamless USB upgrade: if currently connected over Wi-Fi and USB ADB becomes ready,
			// close the wireless link cleanly outside devMu so USB takes over without manual action.
			if s.Stats().Transport == transport.KindWireless && (action == transport.ActionUseADB || action == transport.ActionStartAOA) {
				toClose = append(toClose, s)
			} else {
				continue
			}
			alreadyActive = true
		}
		if !proUnlocked && !alreadyActive && activeCount+len(candidates) >= 1 {
			continue
		}
		switch action {
		case transport.ActionUseADB:
			candidates = append(candidates, connectCandidate{
				serial:    serial,
				transport: "adb",
				wake:      d.canWakeLocked(serial, time.Now()),
			})
		case transport.ActionStartAOA:
			if d.isAOASupported() {
				candidates = append(candidates, connectCandidate{serial: serial, transport: "aoa"})
			}
		case transport.ActionUseWireless:
			if !proUnlocked {
				continue
			}
			if usbActive && strings.EqualFold(cfg.Transport.Preferred, "auto") {
				continue
			}
			if strings.EqualFold(cfg.Transport.Preferred, string(transport.KindWireless)) {
				for _, s := range d.mgr.All() {
					if s != nil && !s.IsClosed() && s.Stats().Transport != transport.KindWireless {
						toClose = append(toClose, s)
					}
				}
			}
			candidates = append(candidates, connectCandidate{serial: serial, transport: "wifi"})
		case transport.ActionPromptAOAOptIn:
			if _, hasUSB := d.aoaObserved[serial]; hasUSB && !d.promptedAOA[serial] {
				d.promptedAOA[serial] = true
				optInPrompts = append(optInPrompts, serial)
			}
		case transport.ActionWaitADBAuth:
			// Wait for explicit ADB authorization; do not touch MTP.
		}
	}
	return candidates, optInPrompts, toClose
}

func (d *daemonRuntime) upDevice(ctx context.Context, req control.UpRequest) error {
	if req.Mode != "" {
		if err := validateMode(req.Mode); err != nil {
			return err
		}
	}
	if req.Transport != "" {
		switch req.Transport {
		case "auto", "adb", "aoa", "wifi":
		default:
			return fmt.Errorf("unsupported transport %q (expected auto, adb, aoa, or wifi)", req.Transport)
		}
	}
	effTransport := req.Transport
	if effTransport == "" {
		effTransport = d.getConfig().Transport.Preferred
	}
	if effTransport == "aoa" && !d.isAOASupported() {
		return errors.New("USB AOA transport requires building with -tags aoa")
	}

	serial := strings.TrimSpace(req.Serial)
	if serial == "" {
		serial = d.pickDefaultSerial(effTransport)
	}
	if serial == "" && effTransport == "aoa" && d.isAOASupported() && d.aoaScanFn != nil {
		if devs, err := d.aoaScanFn(ctx); err == nil && len(devs) > 0 {
			serial = devs[0].Serial
		}
	}
	if serial == "" {
		if effTransport == "aoa" {
			return errors.New("no Android USB device found for AOA transport")
		}
		return errors.New("no authorized Android device found over ADB")
	}

	d.devMu.Lock()
	delete(d.suppressed, serial)
	delete(d.lastWake, serial)
	if req.Mode != "" {
		d.desiredMode[serial] = req.Mode
	}
	runCtx := d.runCtx
	d.devMu.Unlock()
	if runCtx == nil {
		runCtx = ctx
	}

	if existing := d.mgr.BySerial(serial); existing != nil && !existing.IsClosed() {
		if req.Transport != "" && req.Transport != "auto" && string(existing.Stats().Transport) != req.Transport {
			_ = existing.Close()
		} else {
			if req.Mode != "" {
				return d.applySessionMode(serial, req.Mode, existing)
			}
			return nil
		}
	}
	return d.tryConnect(runCtx, serial, req.Mode, req.Transport, true)
}

func (d *daemonRuntime) pickDefaultSerial(transportPref string) string {
	d.devMu.Lock()
	defer d.devMu.Unlock()

	if transportPref == "wifi" {
		var wifiSerials []string
		for serial := range d.wirelessObserved {
			wifiSerials = append(wifiSerials, serial)
		}
		slices.Sort(wifiSerials)
		if len(wifiSerials) > 0 {
			return wifiSerials[0]
		}
	}
	if transportPref == "aoa" {
		var usbSerials []string
		for serial := range d.aoaObserved {
			usbSerials = append(usbSerials, serial)
		}
		slices.Sort(usbSerials)
		if len(usbSerials) > 0 {
			return usbSerials[0]
		}
	}

	var authorized []string
	for serial, ev := range d.observed {
		if ev.State == "device" || ev.State == "aoa" || ev.State == "wireless" {
			authorized = append(authorized, serial)
		}
	}
	slices.Sort(authorized)
	if len(authorized) > 0 {
		return authorized[0]
	}

	if transportPref == "wifi" {
		var wifiSerials []string
		for serial := range d.wirelessObserved {
			wifiSerials = append(wifiSerials, serial)
		}
		slices.Sort(wifiSerials)
		if len(wifiSerials) > 0 {
			return wifiSerials[0]
		}
	}
	if transportPref == "aoa" {
		var any []string
		for serial := range d.observed {
			any = append(any, serial)
		}
		slices.Sort(any)
		if len(any) > 0 {
			return any[0]
		}
	}
	return ""
}

func (d *daemonRuntime) tryConnect(sessionCtx context.Context, serial, mode, transportPref string, wake bool) error {
	d.devMu.Lock()
	if d.connecting[serial] {
		d.devMu.Unlock()
		return nil
	}
	d.connecting[serial] = true
	if mode == "" {
		mode = d.desiredMode[serial]
	}
	probed := d.probedDeviceLocked(serial)
	d.devMu.Unlock()

	defer func() {
		d.devMu.Lock()
		delete(d.connecting, serial)
		d.devMu.Unlock()
	}()

	cfg := d.getConfig()
	if mode == "" {
		mode = cfg.Network.Mode
	}

	effCfg := cfg
	if transportPref != "" {
		effCfg.Transport.Preferred = transportPref
		if devCfg, ok := effCfg.Devices[serial]; ok {
			cloned := make(map[string]config.DeviceConfig, len(effCfg.Devices))
			for k, v := range effCfg.Devices {
				cloned[k] = v
			}
			devCfg.Transport = transportPref
			cloned[serial] = devCfg
			effCfg.Devices = cloned
		}
	}

	action := transport.SelectAction(effCfg, probed)
	if wake && action == transport.ActionWaitADBAuth && probed.ADBState == "" {
		// Explicit 'tetherx up <serial>' with ADB preference when not yet in observed map: allow ADB dial attempt.
		action = transport.ActionUseADB
	}

	var link transport.Link
	var err error

	switch action {
	case transport.ActionStartAOA:
		if !d.isAOASupported() {
			return errors.New("USB AOA transport requires building with -tags aoa")
		}
		dialCtx, dialCancel := context.WithTimeout(sessionCtx, 8*time.Second)
		link, err = d.aoaConnect(dialCtx, serial)
		dialCancel()
	case transport.ActionUseADB:
		dialCtx, dialCancel := context.WithTimeout(sessionCtx, 2*time.Second)
		link, err = d.adb.OpenAbstractSocket(dialCtx, serial, "tetherx")
		dialCancel()

		if err != nil && wake {
			d.devMu.Lock()
			canWake := d.canWakeLocked(serial, time.Now())
			if canWake {
				d.lastWake[serial] = time.Now()
			}
			d.devMu.Unlock()
			if canWake {
				d.logf("info", "waking companion app on %s", serial)
				wakeCtx, wakeCancel := context.WithTimeout(sessionCtx, 4*time.Second)
				_ = d.adb.WakeActivity(wakeCtx, serial, companionComponent)
				wakeCancel()

				deadline := time.Now().Add(4 * time.Second)
				for time.Now().Before(deadline) {
					if sessionCtx.Err() != nil {
						return sessionCtx.Err()
					}
					tryCtx, tryCancel := context.WithTimeout(sessionCtx, time.Second)
					link, err = d.adb.OpenAbstractSocket(tryCtx, serial, "tetherx")
					tryCancel()
					if err == nil {
						break
					}
					time.Sleep(300 * time.Millisecond)
				}
			}
		}
	case transport.ActionUseWireless:
		if d.wirelessStore == nil {
			return errors.New("wireless store unavailable")
		}
		peer, ok := d.wirelessStore.Get(serial)
		if !ok {
			return fmt.Errorf("wireless peer %q is not paired", serial)
		}
		dialCtx, dialCancel := context.WithTimeout(sessionCtx, 5*time.Second)
		link, err = wireless.Dial(dialCtx, peer)
		dialCancel()
	case transport.ActionWaitADBAuth:
		return fmt.Errorf("device %s is waiting for ADB authorization (%s)", serial, valueOrDash(probed.ADBState))
	case transport.ActionPromptAOAOptIn:
		return fmt.Errorf("device %s requires AOA opt-in to protect MTP (enable aoa_auto_switch or pass --transport aoa)", serial)
	}
	if err != nil {
		return err
	}

	gwV4, _ := gatewayIPFromPrefix(cfg.Network.SubnetV4, 1)
	var dnsAddrs []string
	if gwV4.IsValid() {
		dnsAddrs = append(dnsAddrs, gwV4.String())
	}

	sessOpts := session.Options{
		DeviceID: serial,
		Mode:     mode,
		MTU:      cfg.Network.MTU,
		DNS:      dnsAddrs,
	}
	if link.Kind() == transport.KindWireless {
		sessOpts.KeepaliveInterval = 3 * time.Second
		sessOpts.DeadTimeout = 10 * time.Second
	}
	sess := session.New(link, sessOpts)
	if err := d.mgr.Register(sess); err != nil {
		_ = link.Close()
		return err
	}
	d.logf("info", "session connected: %s (%s, ipv4=%s)", serial, link.Kind(), sess.IPv4())

	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		err := sess.Start(sessionCtx)
		d.logf("info", "session closed: %s (%v)", serial, err)
	}()
	return nil
}

func (d *daemonRuntime) downDevice(_ context.Context, serial string) error {
	d.devMu.Lock()
	if serial != "" {
		d.suppressed[serial] = true
	} else {
		for ser := range d.observed {
			d.suppressed[ser] = true
		}
	}
	d.devMu.Unlock()

	if serial != "" {
		if sess := d.mgr.BySerial(serial); sess != nil {
			_ = sess.Close()
		}
		d.logf("info", "session stopped by user: %s", serial)
		return nil
	}
	for _, sess := range d.mgr.All() {
		_ = sess.Close()
	}
	d.logf("info", "all sessions stopped by user")
	return nil
}

func validateMode(mode string) error {
	switch mode {
	case "both", "forward", "reverse", "lan":
		return nil
	default:
		return fmt.Errorf("unsupported mode %q", mode)
	}
}

func (d *daemonRuntime) applySessionMode(serial, mode string, sess *session.Session) error {
	isPrimaryOrSole := len(d.mgr.All()) <= 1
	if !isPrimaryOrSole {
		if p := d.mgr.PrimaryForward(); p != nil && p.Serial() == serial {
			isPrimaryOrSole = true
		}
	}
	if err := sess.UpdateMode(mode); err != nil {
		return err
	}
	d.devMu.Lock()
	d.desiredMode[serial] = mode
	d.devMu.Unlock()
	if isPrimaryOrSole {
		d.cfgMu.Lock()
		d.cfg.Network.Mode = mode
		d.cfgMu.Unlock()
	}
	d.syncGateway()
	return nil
}

func (d *daemonRuntime) changeMode(serial, mode string) error {
	if err := validateMode(mode); err != nil {
		return err
	}

	if serial != "" {
		sess := d.mgr.BySerial(serial)
		if sess == nil {
			return fmt.Errorf("device %q is not connected", serial)
		}
		return d.applySessionMode(serial, mode, sess)
	}

	for _, sess := range d.mgr.All() {
		if err := sess.UpdateMode(mode); err != nil {
			return err
		}
	}
	d.devMu.Lock()
	for k := range d.desiredMode {
		d.desiredMode[k] = mode
	}
	for _, sess := range d.mgr.All() {
		d.desiredMode[sess.Serial()] = mode
	}
	d.devMu.Unlock()

	d.cfgMu.Lock()
	d.cfg.Network.Mode = mode
	d.cfgMu.Unlock()
	d.syncGateway()
	return nil
}

func (d *daemonRuntime) listDevices(_ context.Context) ([]control.DeviceSummary, error) {
	var primarySerial string
	if p := d.mgr.PrimaryForward(); p != nil {
		primarySerial = p.Serial()
	}

	d.devMu.Lock()
	obsCopy := make(map[string]transport.DeviceEvent, len(d.observed))
	for k, v := range d.observed {
		obsCopy[k] = v
	}
	d.devMu.Unlock()

	seen := make(map[string]bool)
	var out []control.DeviceSummary
	for _, sess := range d.mgr.All() {
		st := sess.Stats()
		seen[st.Serial] = true
		state := "device"
		if ev, ok := obsCopy[st.Serial]; ok {
			state = ev.State
		}
		out = append(out, control.DeviceSummary{
			Serial:     st.Serial,
			DeviceName: st.DeviceName,
			State:      state,
			Transport:  st.Transport,
			Mode:       st.Mode,
			Connected:  st.Connected,
			Primary:    st.Serial == primarySerial,
			IPv4:       fmtAddr(st.IPv4),
			IPv6:       fmtAddr(st.IPv6),
			RTTMs:      st.RTTMs,
			RxBytes:    st.RxBytes,
			TxBytes:    st.TxBytes,
		})
	}
	for serial, ev := range obsCopy {
		if seen[serial] {
			continue
		}
		out = append(out, control.DeviceSummary{
			Serial:    serial,
			State:     ev.State,
			Transport: ev.Kind,
			Connected: false,
		})
	}
	slices.SortFunc(out, func(a, b control.DeviceSummary) int {
		return strings.Compare(a.Serial, b.Serial)
	})
	return out, nil
}

func (d *daemonRuntime) closeAllSessions() {
	for _, sess := range d.mgr.All() {
		_ = sess.Close()
	}
}

// --- Client Subcommands ---

func cmdUp(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(stderr)
	system := fs.Bool("system", false, "Target system daemon socket")
	sockFlag := fs.String("socket", "", "Override control Unix socket path")
	mode := fs.String("mode", "", "Session mode: both, forward, reverse, lan")
	transportFlag := fs.String("transport", "", "Preferred transport: auto, adb, aoa, wifi")
	pos, err := parseFlexibleFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	var serial string
	if len(pos) > 0 {
		serial = pos[0]
	}

	client := newUnixHTTPClient(resolveSocketPath(*system, *sockFlag))
	var frame control.TelemetryFrame
	if err := doUnixJSON(ctx, client, http.MethodPost, "/api/up", control.UpRequest{
		Serial:    serial,
		Mode:      *mode,
		Transport: *transportFlag,
	}, &frame); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Connected (primary=%s, sessions=%d, mode=%s)\n", valueOrDash(frame.Primary), len(frame.Sessions), frame.Mode)
	return nil
}

func cmdDown(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("down", flag.ContinueOnError)
	fs.SetOutput(stderr)
	system := fs.Bool("system", false, "Target system daemon socket")
	sockFlag := fs.String("socket", "", "Override control Unix socket path")
	pos, err := parseFlexibleFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	var serial string
	if len(pos) > 0 {
		serial = pos[0]
	}

	client := newUnixHTTPClient(resolveSocketPath(*system, *sockFlag))
	var frame control.TelemetryFrame
	if err := doUnixJSON(ctx, client, http.MethodPost, "/api/down", map[string]string{"serial": serial}, &frame); err != nil {
		return err
	}
	if serial == "" {
		fmt.Fprintln(stdout, "Disconnected all active TetherX sessions.")
	} else {
		fmt.Fprintf(stdout, "Disconnected %s.\n", serial)
	}
	return nil
}

func cmdPair(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	fs.SetOutput(stderr)
	system := fs.Bool("system", false, "Target system daemon socket")
	sockFlag := fs.String("socket", "", "Override control Unix socket path")
	stateDirFlag := fs.String("state-dir", "", "Override state directory when pairing offline")
	hostFlag := fs.String("host", "", "Optional phone IP address for 6-digit code pairing")
	pos, err := parseFlexibleFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(pos) == 0 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: tetherx pair <6-digit-code | tetherx://pair?...>")
	}
	arg := strings.TrimSpace(pos[0])
	req := control.WirelessPairRequest{Host: strings.TrimSpace(*hostFlag)}
	if strings.HasPrefix(strings.ToLower(arg), "tetherx://") {
		req.URI = arg
	} else {
		req.Code = arg
	}

	sockPath := resolveSocketPath(*system, *sockFlag)
	client := newUnixHTTPClient(sockPath)
	var peer control.WirelessPeerSummary
	if err := doUnixJSON(ctx, client, http.MethodPost, "/api/wireless/pair", req, &peer); err == nil {
		fmt.Fprintf(stdout, "Paired wireless device %s (%s:%d)\n", peer.DeviceID, peer.Host, peer.Port)
		return nil
	} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) && !strings.Contains(err.Error(), "no such file") && !strings.Contains(err.Error(), "connection refused") {
		return err
	}

	paths := config.RuntimePaths(*system)
	if *stateDirFlag != "" {
		paths.StateDir = *stateDirFlag
	}
	store, err := wireless.NewStore(filepath.Join(paths.StateDir, "wireless_peers.json"))
	if err != nil {
		return err
	}
	var saved wireless.Peer
	if req.URI != "" {
		info, err := wireless.ParsePairingURI(req.URI)
		if err != nil {
			return err
		}
		saved, err = wireless.Pair(ctx, info, store)
		if err != nil {
			return err
		}
	} else {
		saved, err = wireless.PairWithCode(ctx, req.Host, wireless.DefaultPort, req.Code, store)
		if err != nil {
			return err
		}
	}
	fmt.Fprintf(stdout, "Paired wireless device %s (%s:%d)\n", saved.DeviceID, saved.Host, saved.Port)
	return nil
}

func cmdActivate(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("activate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	system := fs.Bool("system", false, "Target system daemon license store")
	sockFlag := fs.String("socket", "", "Override control Unix socket path")
	cfgFlag := fs.String("config", "", "Override config directory (stores license.key)")
	pos, err := parseFlexibleFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(pos) == 0 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: tetherx activate <TXPRO-1...>")
	}
	key := strings.TrimSpace(pos[0])

	sockPath := resolveSocketPath(*system, *sockFlag)
	client := newUnixHTTPClient(sockPath)
	var st license.Status
	if err := doUnixJSON(ctx, client, http.MethodPost, "/api/license", map[string]string{"key": key}, &st); err == nil {
		fmt.Fprintf(stdout, "TetherX Pro activated (order=%s, email=%s)\n", valueOrDash(st.OrderID), valueOrDash(st.Email))
		return nil
	} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) && !strings.Contains(err.Error(), "no such file") && !strings.Contains(err.Error(), "connection refused") {
		return err
	}

	paths := config.RuntimePaths(*system)
	if *cfgFlag != "" {
		paths.LicenseFile = filepath.Join(*cfgFlag, "license.key")
	}
	st, err = license.NewStore(paths.LicenseFile, nil).Activate(key)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "TetherX Pro activated offline at %s (order=%s, email=%s)\n", paths.LicenseFile, valueOrDash(st.OrderID), valueOrDash(st.Email))
	return nil
}

func cmdLicense(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("license", flag.ContinueOnError)
	fs.SetOutput(stderr)
	system := fs.Bool("system", false, "Target system daemon license store")
	sockFlag := fs.String("socket", "", "Override control Unix socket path")
	deactivate := fs.Bool("deactivate", false, "Remove local license key and revert to Free tier")
	asJSON := fs.Bool("json", false, "Print raw JSON license status")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	sockPath := resolveSocketPath(*system, *sockFlag)
	client := newUnixHTTPClient(sockPath)
	var st license.Status
	if *deactivate {
		if err := doUnixJSON(ctx, client, http.MethodDelete, "/api/license", nil, &st); err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(err.Error(), "no such file") || strings.Contains(err.Error(), "connection refused") {
				_ = license.NewStore(config.RuntimePaths(*system).LicenseFile, nil).Deactivate()
				fmt.Fprintln(stdout, "TetherX license removed (reverted to Free tier).")
				return nil
			}
			return err
		}
		fmt.Fprintln(stdout, "TetherX license removed (reverted to Free tier).")
		return nil
	}

	if err := doUnixJSON(ctx, client, http.MethodGet, "/api/license", nil, &st); err != nil {
		st = license.NewStore(config.RuntimePaths(*system).LicenseFile, nil).Status()
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	}
	if st.Active {
		fmt.Fprintf(stdout, "Edition: Pro (active, source=%s, order=%s, email=%s)\n", st.Source, valueOrDash(st.OrderID), valueOrDash(st.Email))
	} else {
		fmt.Fprintf(stdout, "Edition: Free — upgrade to Pro ($9.99 lifetime) at %s\n", st.CheckoutURL)
	}
	return nil
}

func cmdStatus(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	system := fs.Bool("system", false, "Target system daemon socket")
	sockFlag := fs.String("socket", "", "Override control Unix socket path")
	asJSON := fs.Bool("json", false, "Print raw JSON status")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	client := newUnixHTTPClient(resolveSocketPath(*system, *sockFlag))
	var frame control.TelemetryFrame
	if err := doUnixJSON(ctx, client, http.MethodGet, "/api/status", nil, &frame); err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(frame)
	}

	fmt.Fprintf(stdout, "Primary: %s  Mode: %s  Rx: %.2f Mbps  Tx: %.2f Mbps  RTT: %.2f ms\n",
		valueOrDash(frame.Primary), frame.Mode, frame.RxMbps, frame.TxMbps, frame.RTTMs)
	fmt.Fprintf(stdout, "Proxies: SOCKS5=%s  HTTP=%s  WebUI=http://%s  TUN=%v\n",
		valueOrDash(frame.Proxy.Socks5Addr), valueOrDash(frame.Proxy.HTTPAddr), valueOrDash(frame.Proxy.WebUIAddr), frame.TUN.Available)
	if len(frame.Sessions) == 0 {
		fmt.Fprintln(stdout, "No active device sessions.")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SERIAL\tNAME\tTRANSPORT\tMODE\tIPV4\tIPV6\tRTT(ms)\tRX\tTX")
	for _, s := range frame.Sessions {
		mark := ""
		if s.Serial == frame.Primary {
			mark = "*"
		}
		fmt.Fprintf(tw, "%s%s\t%s\t%s\t%s\t%s\t%s\t%.2f\t%d\t%d\n",
			s.Serial, mark, valueOrDash(s.DeviceName), strings.ToUpper(string(s.Transport)),
			s.Mode, fmtAddr(s.IPv4), fmtAddr(s.IPv6), s.RTTMs, s.RxBytes, s.TxBytes)
	}
	return tw.Flush()
}

func cmdDevices(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("devices", flag.ContinueOnError)
	fs.SetOutput(stderr)
	system := fs.Bool("system", false, "Target system daemon socket")
	sockFlag := fs.String("socket", "", "Override control Unix socket path")
	asJSON := fs.Bool("json", false, "Print raw JSON")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	client := newUnixHTTPClient(resolveSocketPath(*system, *sockFlag))
	var devices []control.DeviceSummary
	if err := doUnixJSON(ctx, client, http.MethodGet, "/api/devices", nil, &devices); err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(devices)
	}
	if len(devices) == 0 {
		fmt.Fprintln(stdout, "No Android devices detected.")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SERIAL\tSTATE\tTRANSPORT\tCONNECTED\tPRIMARY\tIPV4\tMODE")
	for _, d := range devices {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%v\t%v\t%s\t%s\n",
			d.Serial, d.State, strings.ToUpper(string(d.Transport)), d.Connected, d.Primary, valueOrDash(d.IPv4), valueOrDash(d.Mode))
	}
	return tw.Flush()
}

func cmdForward(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forward", flag.ContinueOnError)
	fs.SetOutput(stderr)
	system := fs.Bool("system", false, "Target system daemon socket")
	sockFlag := fs.String("socket", "", "Override control Unix socket path")
	pos, err := parseFlexibleFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(pos) != 2 {
		return errors.New("usage: tetherx forward <serial> <localPort:remotePort>")
	}
	serial := pos[0]
	localPort, remoteIPStr, remotePort, err := parseForwardSpec(pos[1])
	if err != nil {
		return err
	}

	sockPath := resolveSocketPath(*system, *sockFlag)
	client := newUnixHTTPClient(sockPath)
	var frame control.TelemetryFrame
	if err := doUnixJSON(ctx, client, http.MethodGet, "/api/status", nil, &frame); err != nil {
		return err
	}

	var targetIP netip.Addr
	if remoteIPStr != "" {
		targetIP, err = netip.ParseAddr(remoteIPStr)
		if err != nil {
			return fmt.Errorf("invalid remote IP %q: %w", remoteIPStr, err)
		}
	} else {
		for _, s := range frame.Sessions {
			if s.Serial == serial && s.IPv4.IsValid() {
				targetIP = s.IPv4
				break
			}
		}
		if !targetIP.IsValid() {
			return fmt.Errorf("device %q has no active session / virtual LAN IP", serial)
		}
	}
	dst := netip.AddrPortFrom(targetIP, remotePort)

	listenAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(localPort)))
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", listenAddr, err)
	}
	defer ln.Close()

	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()

	fmt.Fprintf(stdout, "Forwarding %s -> %s (%s)\n", listenAddr, dst, serial)

	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func(local net.Conn) {
			defer wg.Done()
			tunnelOverControlSocket(ctx, sockPath, serial, dst, local)
		}(c)
	}
}

func tunnelOverControlSocket(ctx context.Context, sockPath, serial string, dst netip.AddrPort, local net.Conn) {
	defer local.Close()
	d := net.Dialer{Timeout: 5 * time.Second}
	uConn, err := d.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return
	}
	defer uConn.Close()

	q := url.Values{}
	q.Set("serial", serial)
	q.Set("dst", dst.String())
	reqLine := fmt.Sprintf("GET /api/tunnel?%s HTTP/1.1\r\nHost: unix\r\nConnection: Upgrade\r\nUpgrade: tetherx-tunnel\r\n\r\n", q.Encode())
	if _, err := io.WriteString(uConn, reqLine); err != nil {
		return
	}
	br := bufio.NewReader(uConn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		return
	}

	stop := context.AfterFunc(ctx, func() {
		_ = local.Close()
		_ = uConn.Close()
	})
	defer stop()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(uConn, local)
		if cw, ok := uConn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		if br.Buffered() > 0 {
			_, _ = io.CopyN(local, br, int64(br.Buffered()))
		}
		_, _ = io.Copy(local, uConn)
		if cw, ok := local.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	wg.Wait()
}

func cmdLogs(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(stderr)
	system := fs.Bool("system", false, "Target system daemon socket")
	sockFlag := fs.String("socket", "", "Override control Unix socket path")
	limit := fs.Int("limit", 50, "Maximum log entries to display")
	follow := fs.Bool("follow", false, "Continuously poll for new logs")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	client := newUnixHTTPClient(resolveSocketPath(*system, *sockFlag))
	printOnce := func() error {
		var payload struct {
			DNS    []dns.QueryStat    `json:"dns"`
			Events []control.LogEntry `json:"events"`
		}
		if err := doUnixJSON(ctx, client, http.MethodGet, fmt.Sprintf("/api/logs?limit=%d", *limit), nil, &payload); err != nil {
			return err
		}
		for _, ev := range payload.Events {
			fmt.Fprintf(stdout, "[%s] %-5s %s\n", ev.Timestamp.Format(time.RFC3339), strings.ToUpper(ev.Level), ev.Message)
		}
		for _, q := range payload.DNS {
			tag := q.Rcode
			if q.Blocked {
				tag = "BLOCKED"
			} else if q.Cached {
				tag = "CACHED"
			}
			fmt.Fprintf(stdout, "[%s] DNS %-5s %-32s %-8s %s (%.2f ms)\n",
				q.Timestamp.Format("15:04:05"), q.Type, q.Name, tag, q.Upstream, q.LatencyMs)
		}
		return nil
	}

	if err := printOnce(); err != nil {
		return err
	}
	if !*follow {
		return nil
	}
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			fmt.Fprintln(stdout, "---")
			if err := printOnce(); err != nil {
				return err
			}
		}
	}
}

func cmdDoctor(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	system := fs.Bool("system", false, "Inspect system-wide paths")
	recoverFlag := fs.Bool("recover", false, "Clean stale socket/netstate recovery markers")
	sockFlag := fs.String("socket", "", "Override control Unix socket path")
	cfgFlag := fs.String("config", "", "Override config.toml path")
	runtimeDirFlag := fs.String("runtime-dir", "", "Override runtime directory (socket & netstate.json)")
	stateDirFlag := fs.String("state-dir", "", "Override state directory")
	netstateFlag := fs.String("netstate", "", "Override netstate.json path")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	paths := config.RuntimePaths(*system)
	if *runtimeDirFlag != "" {
		paths.RuntimeDir = *runtimeDirFlag
		paths.SocketFile = filepath.Join(paths.RuntimeDir, "tetherx.sock")
		paths.NetStateFile = filepath.Join(paths.RuntimeDir, "netstate.json")
		paths.ProxyStateFile = filepath.Join(paths.RuntimeDir, "proxystate.json")
	}
	if *stateDirFlag != "" {
		paths.StateDir = *stateDirFlag
		paths.LeasesFile = filepath.Join(paths.StateDir, "leases.json")
	}
	if *sockFlag != "" {
		paths.SocketFile = *sockFlag
	}
	if *cfgFlag != "" {
		paths.ConfigFile = *cfgFlag
	}
	if *netstateFlag != "" {
		paths.NetStateFile = *netstateFlag
	}

	rep := runDoctorChecks(ctx, paths, *recoverFlag)
	for _, c := range rep.Checks {
		fmt.Fprintf(stdout, "[%-4s] %-14s %s\n", strings.ToUpper(c.Status), c.Name, c.Detail)
	}
	if *recoverFlag && rep.Recovered {
		fmt.Fprintln(stdout, "Recovery cleanup completed.")
	}
	if !rep.Healthy {
		return errors.New("doctor detected failed checks")
	}
	return nil
}

func runDoctorChecks(_ context.Context, paths config.Paths, recover bool) control.DoctorReport {
	var checks []control.DoctorCheck
	healthy := true
	recovered := false

	// 1. Config check
	if _, err := os.Stat(paths.ConfigFile); errors.Is(err, os.ErrNotExist) {
		checks = append(checks, control.DoctorCheck{Name: "config", Status: "ok", Detail: fmt.Sprintf("%s not yet created (defaults apply)", paths.ConfigFile)})
	} else if _, err := config.Load(paths.ConfigFile); err != nil {
		healthy = false
		checks = append(checks, control.DoctorCheck{Name: "config", Status: "fail", Detail: err.Error()})
	} else {
		checks = append(checks, control.DoctorCheck{Name: "config", Status: "ok", Detail: paths.ConfigFile})
	}

	// 2. Stale netstate.json check
	if _, err := os.Stat(paths.NetStateFile); err == nil {
		if recover {
			nm := netmgr.New(paths.NetStateFile, nil)
			if did, rerr := nm.RecoverIfStale(); rerr == nil && did {
				recovered = true
				checks = append(checks, control.DoctorCheck{Name: "netstate", Status: "ok", Detail: fmt.Sprintf("restored host routes/DNS and removed stale %s", paths.NetStateFile)})
			} else if rerr != nil {
				healthy = false
				checks = append(checks, control.DoctorCheck{Name: "netstate", Status: "fail", Detail: rerr.Error()})
			} else {
				checks = append(checks, control.DoctorCheck{Name: "netstate", Status: "ok", Detail: "no stale route/DNS snapshot"})
			}
		} else {
			checks = append(checks, control.DoctorCheck{Name: "netstate", Status: "warn", Detail: fmt.Sprintf("stale %s exists (run doctor --recover)", paths.NetStateFile)})
		}
	} else {
		checks = append(checks, control.DoctorCheck{Name: "netstate", Status: "ok", Detail: "no stale route/DNS snapshot"})
	}

	// 2b. Stale proxystate.json check
	if paths.ProxyStateFile != "" {
		if _, err := os.Stat(paths.ProxyStateFile); err == nil {
			if recover {
				dp := newDesktopProxyFn(paths.ProxyStateFile, nil)
				if !dp.Available() {
					checks = append(checks, control.DoctorCheck{Name: "proxystate", Status: "warn", Detail: fmt.Sprintf("stale %s exists but GNOME gsettings unavailable", paths.ProxyStateFile)})
				} else if did, perr := dp.RecoverIfStale(); perr == nil && did {
					recovered = true
					checks = append(checks, control.DoctorCheck{Name: "proxystate", Status: "ok", Detail: fmt.Sprintf("restored GNOME desktop proxy and removed stale %s", paths.ProxyStateFile)})
				} else if perr != nil {
					healthy = false
					checks = append(checks, control.DoctorCheck{Name: "proxystate", Status: "fail", Detail: perr.Error()})
				} else {
					checks = append(checks, control.DoctorCheck{Name: "proxystate", Status: "ok", Detail: "no stale GNOME proxy snapshot"})
				}
			} else {
				checks = append(checks, control.DoctorCheck{Name: "proxystate", Status: "warn", Detail: fmt.Sprintf("stale %s exists (run doctor --recover)", paths.ProxyStateFile)})
			}
		} else {
			checks = append(checks, control.DoctorCheck{Name: "proxystate", Status: "ok", Detail: "no stale GNOME proxy snapshot"})
		}
	}

	// 3. Control Unix socket check
	if paths.SocketFile == "" {
		checks = append(checks, control.DoctorCheck{Name: "daemon", Status: "ok", Detail: "uses local HTTP control API (127.0.0.1:17420)"})
	} else if _, err := os.Stat(paths.SocketFile); err == nil {
		conn, dialErr := net.DialTimeout("unix", paths.SocketFile, 150*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			checks = append(checks, control.DoctorCheck{Name: "daemon", Status: "ok", Detail: fmt.Sprintf("active at %s", paths.SocketFile)})
		} else if recover {
			if rerr := os.Remove(paths.SocketFile); rerr == nil {
				recovered = true
				checks = append(checks, control.DoctorCheck{Name: "daemon", Status: "ok", Detail: fmt.Sprintf("cleaned stale socket %s", paths.SocketFile)})
			} else {
				checks = append(checks, control.DoctorCheck{Name: "daemon", Status: "warn", Detail: rerr.Error()})
			}
		} else {
			checks = append(checks, control.DoctorCheck{Name: "daemon", Status: "warn", Detail: fmt.Sprintf("stale socket %s (run doctor --recover)", paths.SocketFile)})
		}
	} else {
		checks = append(checks, control.DoctorCheck{Name: "daemon", Status: "warn", Detail: "daemon not running"})
	}

	// 4. TUN interface / native proxy check
	if runtime.GOOS != "linux" {
		checks = append(checks, control.DoctorCheck{Name: "tun", Status: "ok", Detail: fmt.Sprintf("%s uses native Desktop Auto-Proxy + SOCKS5/HTTP", runtime.GOOS)})
	} else if _, err := os.Stat("/dev/net/tun"); err == nil {
		if hasCapNetAdmin() {
			checks = append(checks, control.DoctorCheck{Name: "tun", Status: "ok", Detail: "/dev/net/tun ready (CAP_NET_ADMIN available)"})
		} else {
			checks = append(checks, control.DoctorCheck{Name: "tun", Status: "ok", Detail: "/dev/net/tun present (unprivileged proxy mode; run 'tetherx setup-linux' for system TUN)"})
		}
	} else {
		checks = append(checks, control.DoctorCheck{Name: "tun", Status: "warn", Detail: fmt.Sprintf("/dev/net/tun unavailable: %v", err)})
	}

	// 5. ADB server & binary check
	adbPath, _ := exec.LookPath("adb")
	if conn, err := net.DialTimeout("tcp", adb.DefaultAddr, 200*time.Millisecond); err == nil {
		_ = conn.Close()
		checks = append(checks, control.DoctorCheck{Name: "adb", Status: "ok", Detail: fmt.Sprintf("server listening on %s (bin=%s)", adb.DefaultAddr, valueOrDash(adbPath))})
	} else {
		checks = append(checks, control.DoctorCheck{Name: "adb", Status: "warn", Detail: fmt.Sprintf("server not running on %s (bin=%s)", adb.DefaultAddr, valueOrDash(adbPath))})
	}

	// 6. USB AOA transport check
	if aoa.Supported() {
		checks = append(checks, control.DoctorCheck{Name: "aoa", Status: "ok", Detail: "libusb-1.0 USB AOA transport compiled in"})
	} else {
		checks = append(checks, control.DoctorCheck{Name: "aoa", Status: "ok", Detail: "built without -tags aoa (ADB transport active)"})
	}

	// 7. Privilege check
	if os.Geteuid() == 0 || hasCapNetAdmin() {
		checks = append(checks, control.DoctorCheck{Name: "privileges", Status: "ok", Detail: "CAP_NET_ADMIN available (system TUN capable)"})
	} else {
		checks = append(checks, control.DoctorCheck{Name: "privileges", Status: "ok", Detail: fmt.Sprintf("unprivileged uid=%d (Reverse Tether + SOCKS5/HTTP Forward Tether ready)", os.Getuid())})
	}

	return control.DoctorReport{
		Healthy:   healthy,
		Recovered: recovered,
		Checks:    checks,
	}
}

func hasCapNetAdmin() bool {
	if os.Geteuid() == 0 {
		return true
	}
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "CapEff:") {
			continue
		}
		hexVal := strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
		mask, err := strconv.ParseUint(hexVal, 16, 64)
		if err != nil {
			return false
		}
		const capNetAdminBit = 12
		return (mask & (1 << capNetAdminBit)) != 0
	}
	return false
}

type setupLinuxOptions struct {
	DryRun  bool
	BinPath string
	Euid    int
	RootDir string
}

func cmdSetupLinux(_ context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("setup-linux", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "Print copy-pasteable sudo installation commands without modifying the system")
	binFlag := fs.String("bin", "", "Path to tetherx binary to install to /usr/local/bin/tetherx")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	binPath := strings.TrimSpace(*binFlag)
	if binPath == "" {
		exe, err := os.Executable()
		if err == nil && exe != "" {
			binPath = exe
		} else {
			binPath = "/usr/local/bin/tetherx"
		}
	}

	return runSetupLinux(setupLinuxOptions{
		DryRun:  *dryRun,
		BinPath: binPath,
		Euid:    os.Geteuid(),
	}, stdout)
}

func runSetupLinux(opts setupLinuxOptions, stdout io.Writer) error {
	const (
		targetBin     = "/usr/local/bin/tetherx"
		targetUdev    = "/etc/udev/rules.d/99-tetherx.rules"
		targetPolkit  = "/etc/polkit-1/rules.d/49-tetherx.rules"
		targetService = "/etc/systemd/system/tetherx.service"
		targetEtcDir  = "/etc/tetherx"
		targetVarDir  = "/var/lib/tetherx"
		targetRunDir  = "/run/tetherx"
	)

	if opts.DryRun || opts.Euid != 0 {
		fmt.Fprintf(stdout, `TetherX Linux System Setup
Source binary: %s

Target system files:
  Binary:          %s
  systemd unit:    %s
  udev USB rules:  %s
  PolicyKit rules: %s
  Config/state:    %s, %s, %s

Copy-pasteable sudo commands:
  sudo groupadd -f plugdev
  sudo id -u tetherx >/dev/null 2>&1 || sudo useradd --system --no-create-home --shell /usr/sbin/nologin --groups plugdev tetherx
  sudo usermod -a -G plugdev tetherx
  sudo install -m 0755 %q %s
  sudo install -d -m 0755 -o tetherx -g tetherx %s %s
  sudo install -d -m 0750 -o tetherx -g tetherx %s
  sudo tee %s >/dev/null <<'EOF'
%sEOF
  sudo tee %s >/dev/null <<'EOF'
%sEOF
  sudo tee %s >/dev/null <<'EOF'
%sEOF
  sudo udevadm control --reload-rules && sudo udevadm trigger
  sudo systemctl daemon-reload
  sudo systemctl enable --now tetherx.service

Or run directly with root privileges:
  sudo %q setup-linux --bin %q
`,
			opts.BinPath,
			targetBin, targetService, targetUdev, targetPolkit, targetEtcDir, targetVarDir, targetRunDir,
			opts.BinPath, targetBin,
			targetEtcDir, targetRunDir,
			targetVarDir,
			targetUdev, string(packaging.UdevRules),
			targetPolkit, string(packaging.PolkitRules),
			targetService, string(packaging.SystemdService),
			opts.BinPath, opts.BinPath,
		)
		if opts.DryRun {
			return nil
		}
		return errors.New("setup-linux requires root privileges (re-run with sudo, or pass --dry-run)")
	}

	rootPath := func(abs string) string {
		if opts.RootDir == "" {
			return abs
		}
		return filepath.Join(opts.RootDir, strings.TrimPrefix(abs, "/"))
	}

	if opts.RootDir == "" {
		if err := exec.Command("groupadd", "-f", "plugdev").Run(); err != nil {
			return fmt.Errorf("create plugdev group: %w", err)
		}
		if err := exec.Command("id", "-u", "tetherx").Run(); err != nil {
			if out, uerr := exec.Command("useradd", "--system", "--no-create-home", "--shell", "/usr/sbin/nologin", "--groups", "plugdev", "tetherx").CombinedOutput(); uerr != nil {
				return fmt.Errorf("create tetherx user: %w (%s)", uerr, strings.TrimSpace(string(out)))
			}
		} else {
			_ = exec.Command("usermod", "-a", "-G", "plugdev", "tetherx").Run()
		}
	}

	binDest := rootPath(targetBin)
	if filepath.Clean(opts.BinPath) != filepath.Clean(binDest) {
		rawBin, err := os.ReadFile(opts.BinPath)
		if err != nil {
			return fmt.Errorf("read binary %q: %w", opts.BinPath, err)
		}
		if err := os.MkdirAll(filepath.Dir(binDest), 0o755); err != nil {
			return fmt.Errorf("create bin dir: %w", err)
		}
		tmpFile, err := os.CreateTemp(filepath.Dir(binDest), ".tetherx.tmp-*")
		if err != nil {
			return fmt.Errorf("create temp binary in %q: %w", filepath.Dir(binDest), err)
		}
		tmpPath := tmpFile.Name()
		cleanupTmp := true
		defer func() {
			if cleanupTmp {
				_ = os.Remove(tmpPath)
			}
		}()
		if _, err := tmpFile.Write(rawBin); err != nil {
			_ = tmpFile.Close()
			return fmt.Errorf("write temp binary %q: %w", tmpPath, err)
		}
		if err := tmpFile.Chmod(0o755); err != nil {
			_ = tmpFile.Close()
			return fmt.Errorf("chmod binary %q: %w", tmpPath, err)
		}
		if err := tmpFile.Sync(); err != nil {
			_ = tmpFile.Close()
			return fmt.Errorf("sync temp binary %q: %w", tmpPath, err)
		}
		if err := tmpFile.Close(); err != nil {
			return fmt.Errorf("close temp binary %q: %w", tmpPath, err)
		}
		if err := os.Rename(tmpPath, binDest); err != nil {
			return fmt.Errorf("install binary to %q: %w", binDest, err)
		}
		cleanupTmp = false
	}

	var uid, gid int
	haveUser := false
	if opts.RootDir == "" {
		if u, err := user.Lookup("tetherx"); err == nil {
			uID, e1 := strconv.Atoi(u.Uid)
			gID, e2 := strconv.Atoi(u.Gid)
			if e1 == nil && e2 == nil {
				uid, gid = uID, gID
				haveUser = true
			}
		}
	}
	for _, dSpec := range []struct {
		path string
		perm os.FileMode
	}{
		{targetEtcDir, 0o755},
		{targetVarDir, 0o750},
		{targetRunDir, 0o755},
	} {
		p := rootPath(dSpec.path)
		if err := os.MkdirAll(p, dSpec.perm); err != nil {
			return fmt.Errorf("create directory %q: %w", p, err)
		}
		_ = os.Chmod(p, dSpec.perm)
		if haveUser {
			_ = os.Chown(p, uid, gid)
		}
	}

	etcCfgPath := rootPath(filepath.Join(targetEtcDir, "config.toml"))
	migrated, err := migrateSystemConfig(etcCfgPath)
	if err != nil {
		return fmt.Errorf("migrate config %q: %w", etcCfgPath, err)
	}
	if migrated && haveUser {
		_ = os.Chown(etcCfgPath, uid, gid)
	}

	for _, fSpec := range []struct {
		path string
		data []byte
	}{
		{targetUdev, packaging.UdevRules},
		{targetPolkit, packaging.PolkitRules},
		{targetService, packaging.SystemdService},
	} {
		p := rootPath(fSpec.path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return fmt.Errorf("create parent dir for %q: %w", p, err)
		}
		if err := os.WriteFile(p, fSpec.data, 0o644); err != nil {
			return fmt.Errorf("write %q: %w", p, err)
		}
	}

	if opts.RootDir == "" {
		if _, err := exec.LookPath("udevadm"); err == nil {
			_ = exec.Command("udevadm", "control", "--reload-rules").Run()
			_ = exec.Command("udevadm", "trigger").Run()
		}
		if _, err := exec.LookPath("systemctl"); err == nil {
			_ = exec.Command("systemctl", "daemon-reload").Run()
		}
	}

	fmt.Fprintf(stdout, `TetherX Linux system setup installed:
  Binary:          %s
  systemd unit:    %s
  udev USB rules:  %s
  PolicyKit rules: %s
  Directories:     %s, %s, %s

Next steps:
  sudo usermod -aG plugdev "$USER"   # allow non-root socket & USB access
  sudo systemctl enable --now tetherx.service
`,
		binDest,
		rootPath(targetService),
		rootPath(targetUdev),
		rootPath(targetPolkit),
		rootPath(targetEtcDir),
		rootPath(targetVarDir),
		rootPath(targetRunDir),
	)
	return nil
}

// --- Helpers ---

func loadOrCreateConfig(path string) (config.Config, error) {
	cfg, err := config.Load(path)
	if err == nil {
		return cfg, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		cfg = config.Default()
		if serr := config.Save(path, cfg); serr != nil {
			return config.Config{}, fmt.Errorf("create default config %q: %w", path, serr)
		}
		return cfg, nil
	}
	return config.Config{}, err
}

func buildNetstackConfig(cfg config.Config) (netstack.Config, error) {
	v4Sub, err := netip.ParsePrefix(cfg.Network.SubnetV4)
	if err != nil {
		return netstack.Config{}, fmt.Errorf("invalid network.subnet_v4 %q: %w", cfg.Network.SubnetV4, err)
	}
	v6Sub, err := netip.ParsePrefix(cfg.Network.SubnetV6)
	if err != nil {
		return netstack.Config{}, fmt.Errorf("invalid network.subnet_v6 %q: %w", cfg.Network.SubnetV6, err)
	}
	gwV4, err := gatewayIPFromPrefix(cfg.Network.SubnetV4, 1)
	if err != nil {
		return netstack.Config{}, err
	}
	gwV6, err := gatewayIPFromPrefix(cfg.Network.SubnetV6, 1)
	if err != nil {
		return netstack.Config{}, err
	}
	return netstack.Config{
		MTU:           cfg.Network.MTU,
		SubnetV4:      v4Sub,
		SubnetV6:      v6Sub,
		GatewayV4:     gwV4,
		GatewayV6:     gwV6,
		IPv6Mode:      cfg.Network.IPv6Mode,
		MaskUserAgent: cfg.Network.MaskUserAgent,
		UserAgent:     cfg.Network.UserAgent,
	}, nil
}

// tunDNSServers returns virtual peer DNS addresses inside the TUN prefix
// (.2 / ::2) so host resolvers route queries into the TUN interface rather
// than looping back on the TUN's local host IP (.1 / ::1).
func tunDNSServers(cfg config.Config, stackCfg netstack.Config) []netip.Addr {
	v4, err := gatewayIPFromPrefix(cfg.Network.SubnetV4, 2)
	if err != nil || !v4.IsValid() {
		v4 = stackCfg.GatewayV4
	}
	out := make([]netip.Addr, 0, 2)
	if v4.IsValid() {
		out = append(out, v4)
	}
	if stackCfg.IPv6Mode == "" || stackCfg.IPv6Mode == "auto" {
		v6, err := gatewayIPFromPrefix(cfg.Network.SubnetV6, 2)
		if err != nil || !v6.IsValid() {
			v6 = stackCfg.GatewayV6
		}
		if v6.IsValid() {
			out = append(out, v6)
		}
	}
	return out
}

// migrateSystemConfig upgrades legacy plaintext-DNS or auto-proxy system configs
// in place while leaving unrelated settings intact.
func migrateSystemConfig(cfgPath string) (bool, error) {
	if _, err := os.Stat(cfgPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return false, err
	}
	needsUpgrade := false
	for _, u := range cfg.DNS.Upstreams {
		lu := strings.ToLower(strings.TrimSpace(u))
		if strings.HasPrefix(lu, "udp://") || strings.HasPrefix(lu, "tcp://") || strings.Contains(lu, "9.9.9.9") {
			needsUpgrade = true
			break
		}
	}
	if !needsUpgrade {
		return false, nil
	}
	cfg.DNS.Upstreams = append([]string(nil), config.Default().DNS.Upstreams...)
	cfg.Network.MaskUserAgent = true
	cfg.Proxy.AutoSystemProxy = false
	if err := config.Save(cfgPath, cfg); err != nil {
		return false, err
	}
	return true, nil
}

func gatewayIPFromPrefix(prefixStr string, hostByte byte) (netip.Addr, error) {
	p, err := netip.ParsePrefix(prefixStr)
	if err != nil {
		return netip.Addr{}, err
	}
	base := p.Masked().Addr()
	if base.Is4() {
		a := base.As4()
		a[3] = hostByte
		return netip.AddrFrom4(a), nil
	}
	a := base.As16()
	a[15] = hostByte
	return netip.AddrFrom16(a), nil
}

func parseForwardSpec(spec string) (localPort uint16, remoteIP string, remotePort uint16, err error) {
	parts := strings.Split(spec, ":")
	switch len(parts) {
	case 2:
		lp, e1 := strconv.ParseUint(parts[0], 10, 16)
		rp, e2 := strconv.ParseUint(parts[1], 10, 16)
		if e1 != nil || e2 != nil || lp == 0 || rp == 0 {
			return 0, "", 0, fmt.Errorf("invalid port forward spec %q (expected localPort:remotePort)", spec)
		}
		return uint16(lp), "", uint16(rp), nil
	case 3:
		lp, e1 := strconv.ParseUint(parts[0], 10, 16)
		rp, e2 := strconv.ParseUint(parts[2], 10, 16)
		if e1 != nil || e2 != nil || lp == 0 || rp == 0 {
			return 0, "", 0, fmt.Errorf("invalid port forward spec %q", spec)
		}
		return uint16(lp), parts[1], uint16(rp), nil
	default:
		return 0, "", 0, fmt.Errorf("invalid port forward spec %q (expected localPort:remotePort)", spec)
	}
}

func parseFlexibleFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	cur := args
	for len(cur) > 0 {
		if err := fs.Parse(cur); err != nil {
			return nil, err
		}
		rem := fs.Args()
		if len(rem) == 0 {
			break
		}
		if rem[0] == "--" {
			pos = append(pos, rem[1:]...)
			break
		}
		pos = append(pos, rem[0])
		cur = rem[1:]
	}
	return pos, nil
}

func resolveSocketPath(system bool, override string) string {
	if override != "" {
		return override
	}
	if system {
		return config.RuntimePaths(true).SocketFile
	}
	sysSock := config.RuntimePaths(true).SocketFile
	if conn, err := net.DialTimeout("unix", sysSock, 100*time.Millisecond); err == nil {
		_ = conn.Close()
		return sysSock
	}
	return config.RuntimePaths(false).SocketFile
}

func newUnixHTTPClient(sockPath string) *http.Client {
	if strings.TrimSpace(sockPath) == "" {
		return &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "tcp", "127.0.0.1:17420")
				},
			},
		}
	}
	return &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func doUnixJSON(ctx context.Context, client *http.Client, method, path string, reqBody any, out any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://tetherx"+path, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("connect to daemon control socket: %w (is 'tetherx daemon' running?)", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var errPayload struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errPayload) == nil && errPayload.Error != "" {
			return errors.New(errPayload.Error)
		}
		return fmt.Errorf("daemon returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func fmtAddr(a netip.Addr) string {
	if !a.IsValid() {
		return "-"
	}
	return a.String()
}

func valueOrDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

type bufioConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *bufioConn) Read(p []byte) (int, error) {
	if c.br.Buffered() > 0 {
		return c.br.Read(p)
	}
	return c.Conn.Read(p)
}

func (c *bufioConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (d *daemonRuntime) canWakeLocked(serial string, now time.Time) bool {
	cooldown := d.wakeCooldown
	if cooldown <= 0 {
		cooldown = autoWakeCooldown
	}
	last, ok := d.lastWake[serial]
	return !ok || now.Sub(last) >= cooldown
}

// --- Phone-Routed DNS Dialer ---

var knownDNSUpstreamIPs = map[string]netip.Addr{
	"cloudflare-dns.com":  netip.MustParseAddr("1.1.1.1"),
	"one.one.one.one":     netip.MustParseAddr("1.1.1.1"),
	"dns.quad9.net":       netip.MustParseAddr("9.9.9.9"),
	"dns.google":          netip.MustParseAddr("8.8.8.8"),
	"dns.adguard-dns.com": netip.MustParseAddr("94.140.14.14"),
}

func makeDNSDialer(mgr *session.Manager, _ *atomic.Pointer[dns.Server]) dns.DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, portStr, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("dns dial invalid addr %q: %w", addr, err)
		}
		portUint, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || portUint == 0 {
			return nil, fmt.Errorf("dns dial invalid port in %q", addr)
		}
		port := uint16(portUint)

		var ip netip.Addr
		if parsed, perr := netip.ParseAddr(host); perr == nil {
			ip = parsed.Unmap()
		} else if mapped, ok := knownDNSUpstreamIPs[strings.ToLower(strings.TrimSuffix(host, "."))]; ok {
			ip = mapped
		}

		primary := mgr.PrimaryForward()
		if primary == nil {
			d := &net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, network, addr)
		}

		if !ip.IsValid() {
			resolved, rerr := resolveHostnameViaPhoneUDP(ctx, primary, host)
			if rerr != nil {
				return nil, fmt.Errorf("resolve dns upstream %q via phone: %w", host, rerr)
			}
			ip = resolved
		}

		dstAP := netip.AddrPortFrom(ip.Unmap(), port)
		switch strings.ToLower(network) {
		case "tcp", "tcp4", "tcp6":
			return primary.OpenTCP(ctx, dstAP)
		case "udp", "udp4", "udp6":
			return dialPhoneUDP(primary, dstAP)
		default:
			return nil, fmt.Errorf("unsupported dns dial network %q", network)
		}
	}
}

func resolveHostnameViaPhoneUDP(ctx context.Context, sess *session.Session, host string) (netip.Addr, error) {
	conn, err := dialPhoneUDP(sess, netip.AddrPortFrom(netip.MustParseAddr("1.1.1.1"), 53))
	if err != nil {
		return netip.Addr{}, err
	}
	defer conn.Close()

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	msg := new(mdns.Msg)
	msg.SetQuestion(mdns.Fqdn(host), mdns.TypeA)
	wire, err := msg.Pack()
	if err != nil {
		return netip.Addr{}, err
	}
	if _, err := conn.Write(wire); err != nil {
		return netip.Addr{}, err
	}
	buf := make([]byte, mdns.MaxMsgSize)
	for i := 0; i < 4; i++ {
		n, err := conn.Read(buf)
		if err != nil {
			return netip.Addr{}, err
		}
		resp := new(mdns.Msg)
		if err := resp.Unpack(buf[:n]); err != nil {
			continue
		}
		if resp.Id != msg.Id {
			continue
		}
		for _, rr := range resp.Answer {
			if a, ok := rr.(*mdns.A); ok {
				if addr, ok := netip.AddrFromSlice(a.A); ok {
					return addr.Unmap(), nil
				}
			}
		}
		return netip.Addr{}, fmt.Errorf("no A record returned for %s", host)
	}
	return netip.Addr{}, fmt.Errorf("timed out resolving %s", host)
}

type sessionUDPConn struct {
	sess    *session.Session
	dst     netip.AddrPort
	flowID  uint16
	release func()

	rxCh      chan []byte
	closedCh  chan struct{}
	closeOnce sync.Once

	dlMu          sync.Mutex
	readTimer     *time.Timer
	readCancelCh  chan struct{}
	writeTimer    *time.Timer
	writeCancelCh chan struct{}
}

func dialPhoneUDP(sess *session.Session, dst netip.AddrPort) (net.Conn, error) {
	c := &sessionUDPConn{
		sess:          sess,
		dst:           netip.AddrPortFrom(dst.Addr().Unmap(), dst.Port()),
		rxCh:          make(chan []byte, 16),
		closedCh:      make(chan struct{}),
		readCancelCh:  make(chan struct{}),
		writeCancelCh: make(chan struct{}),
	}
	flowID, release, err := sess.AllocUDPFlowHandler(func(_ uint16, pkt proto.UDPDatagramPayload) {
		cp := make([]byte, len(pkt.Data))
		copy(cp, pkt.Data)
		select {
		case c.rxCh <- cp:
		case <-c.closedCh:
		default:
		}
	})
	if err != nil {
		return nil, err
	}
	c.flowID = flowID
	c.release = release
	return c, nil
}

func (c *sessionUDPConn) Read(p []byte) (int, error) {
	rd := c.readDeadline()
	select {
	case <-c.closedCh:
		return 0, net.ErrClosed
	case <-rd:
		return 0, c.timeoutErr("read")
	default:
	}

	select {
	case <-c.closedCh:
		return 0, net.ErrClosed
	case <-rd:
		return 0, c.timeoutErr("read")
	case pkt := <-c.rxCh:
		n := copy(p, pkt)
		return n, nil
	}
}

func (c *sessionUDPConn) Write(p []byte) (int, error) {
	wd := c.writeDeadline()
	select {
	case <-c.closedCh:
		return 0, net.ErrClosed
	case <-wd:
		return 0, c.timeoutErr("write")
	default:
	}
	cp := make([]byte, len(p))
	copy(cp, p)
	if err := c.sess.SendUDPFlow(c.flowID, c.flowID, c.dst, cp); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *sessionUDPConn) Close() error {
	c.closeOnce.Do(func() {
		close(c.closedCh)
		if c.release != nil {
			c.release()
		}
		c.dlMu.Lock()
		if c.readTimer != nil {
			c.readTimer.Stop()
			c.readTimer = nil
		}
		if c.writeTimer != nil {
			c.writeTimer.Stop()
			c.writeTimer = nil
		}
		c.dlMu.Unlock()
	})
	return nil
}

func (c *sessionUDPConn) LocalAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(10, 214, 0, 1), Port: int(c.flowID)}
}

func (c *sessionUDPConn) RemoteAddr() net.Addr {
	return net.UDPAddrFromAddrPort(c.dst)
}

func (c *sessionUDPConn) SetDeadline(t time.Time) error {
	_ = c.SetReadDeadline(t)
	return c.SetWriteDeadline(t)
}

func (c *sessionUDPConn) SetReadDeadline(t time.Time) error {
	c.dlMu.Lock()
	setConnTimerDeadline(&c.readCancelCh, &c.readTimer, t)
	c.dlMu.Unlock()
	return nil
}

func (c *sessionUDPConn) SetWriteDeadline(t time.Time) error {
	c.dlMu.Lock()
	setConnTimerDeadline(&c.writeCancelCh, &c.writeTimer, t)
	c.dlMu.Unlock()
	return nil
}

func (c *sessionUDPConn) readDeadline() <-chan struct{} {
	c.dlMu.Lock()
	ch := c.readCancelCh
	c.dlMu.Unlock()
	return ch
}

func (c *sessionUDPConn) writeDeadline() <-chan struct{} {
	c.dlMu.Lock()
	ch := c.writeCancelCh
	c.dlMu.Unlock()
	return ch
}

func (c *sessionUDPConn) timeoutErr(op string) error {
	return &net.OpError{
		Op:   op,
		Net:  "udp",
		Addr: c.RemoteAddr(),
		Err:  context.DeadlineExceeded,
	}
}

func setConnTimerDeadline(cancelCh *chan struct{}, timer **time.Timer, t time.Time) {
	if *timer != nil && !(*timer).Stop() {
		*cancelCh = make(chan struct{})
	}
	select {
	case <-*cancelCh:
		*cancelCh = make(chan struct{})
	default:
	}
	if t.IsZero() {
		*timer = nil
		return
	}
	d := time.Until(t)
	if d <= 0 {
		close(*cancelCh)
		return
	}
	ch := *cancelCh
	*timer = time.AfterFunc(d, func() {
		close(ch)
	})
}

// --- Self-Test & Privileged TUN Setup ---

func (d *daemonRuntime) runSelfTest(ctx context.Context) (control.SelfTestResult, error) {
	primary := d.mgr.PrimaryForward()
	if primary == nil || primary.IsClosed() {
		return control.SelfTestResult{
			OK:    false,
			Error: "No phone connected yet in Forward mode.",
		}, nil
	}

	testCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	transportStr := string(primary.Stats().Transport)
	var (
		ifconfigIP   netip.Addr
		dnsUpstream  string
		dnsLatencyMs float64
		lastErr      error
	)

	if d.dnsSrv != nil {
		q := new(mdns.Msg)
		q.SetQuestion("ifconfig.me.", mdns.TypeA)
		resp, stat, derr := d.dnsSrv.Exchange(testCtx, q)
		dnsUpstream = stat.Upstream
		dnsLatencyMs = stat.LatencyMs
		if derr != nil {
			lastErr = fmt.Errorf("phone dns resolve ifconfig.me: %w", derr)
			d.logf("warn", "selftest dns failed: %v", derr)
		} else if resp != nil {
			for _, rr := range resp.Answer {
				if a, ok := rr.(*mdns.A); ok {
					if addr, ok := netip.AddrFromSlice(a.A); ok {
						ifconfigIP = addr.Unmap()
						break
					}
				}
			}
			if !ifconfigIP.IsValid() {
				lastErr = fmt.Errorf("phone dns returned %s (%s) with no A record for ifconfig.me", stat.Rcode, stat.Upstream)
			}
		}
	}

	var extIP string
	var httpsMs float64

	if ifconfigIP.IsValid() {
		body, lat, err := fetchHTTPSOverSession(testCtx, primary, netip.AddrPortFrom(ifconfigIP, 443), "ifconfig.me", "ifconfig.me", "/ip")
		if err == nil {
			if addr, perr := netip.ParseAddr(strings.TrimSpace(body)); perr == nil {
				extIP = addr.Unmap().String()
				httpsMs = lat
			} else {
				lastErr = fmt.Errorf("unexpected ifconfig.me body %q", strings.TrimSpace(body))
			}
		} else {
			lastErr = err
		}
	}

	if extIP == "" {
		body, lat, err := fetchHTTPSOverSession(testCtx, primary, netip.AddrPortFrom(netip.MustParseAddr("1.1.1.1"), 443), "1.1.1.1", "1.1.1.1", "/cdn-cgi/trace")
		if err == nil {
			if parsed := parseCloudflareTraceIP(body); parsed != "" {
				extIP = parsed
				httpsMs = lat
			} else {
				lastErr = errors.New("could not parse ip= from 1.1.1.1 trace")
			}
		} else if lastErr == nil {
			lastErr = err
		}
	}

	cfg := d.getConfig()
	dnsEncrypted := strings.HasPrefix(dnsUpstream, "https://") || strings.HasPrefix(dnsUpstream, "tls://")
	if !dnsEncrypted && dnsUpstream == "cache" && len(cfg.DNS.Upstreams) > 0 {
		allEnc := true
		for _, u := range cfg.DNS.Upstreams {
			lu := strings.ToLower(strings.TrimSpace(u))
			if !strings.HasPrefix(lu, "https://") && !strings.HasPrefix(lu, "tls://") {
				allEnc = false
				break
			}
		}
		dnsEncrypted = allEnc
	}
	maskedUA := ""
	if cfg.Network.MaskUserAgent {
		if ua := strings.TrimSpace(cfg.Network.UserAgent); ua != "" {
			maskedUA = ua
		} else if ua := primary.PeerUserAgent(); ua != "" {
			maskedUA = ua
		} else {
			maskedUA = session.DefaultMobileUserAgent
		}
	}

	if extIP == "" {
		errMsg := "phone HTTPS connectivity check failed"
		if lastErr != nil {
			errMsg = lastErr.Error()
		}
		return control.SelfTestResult{
			OK:              false,
			Transport:       transportStr,
			DNSUpstream:     dnsUpstream,
			DNSEncrypted:    dnsEncrypted,
			DNSLatencyMs:    dnsLatencyMs,
			UserAgentMasked: cfg.Network.MaskUserAgent,
			MaskedUserAgent: maskedUA,
			Error:           errMsg,
		}, nil
	}

	return control.SelfTestResult{
		OK:              true,
		ViaPhone:        true,
		HotspotBypass:   true,
		TTLMode:         "native_android_ttl64_non_dun",
		ExternalIP:      extIP,
		DNSUpstream:     dnsUpstream,
		DNSEncrypted:    dnsEncrypted,
		DNSLatencyMs:    dnsLatencyMs,
		HTTPSLatencyMs:  httpsMs,
		Transport:       transportStr,
		PhysicalNet:     "non-dun",
		UserAgentMasked: cfg.Network.MaskUserAgent,
		MaskedUserAgent: maskedUA,
	}, nil
}

func fetchHTTPSOverSession(ctx context.Context, sess *session.Session, dst netip.AddrPort, serverName, hostHeader, reqPath string) (string, float64, error) {
	start := time.Now()
	tr := &http.Transport{
		DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
			return sess.OpenTCP(dialCtx, dst)
		},
		TLSClientConfig: &tls.Config{
			ServerName: serverName,
			MinVersion: tls.VersionTLS12,
		},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{Transport: tr}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+hostHeader+reqPath, nil)
	if err != nil {
		return "", 0, err
	}
	req.Host = hostHeader
	req.Header.Set("User-Agent", "TetherX-SelfTest/1.0")
	req.Header.Set("Connection", "close")

	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("%s returned HTTP %d", hostHeader, resp.StatusCode)
	}
	latencyMs := float64(time.Since(start)) / float64(time.Millisecond)
	return string(rawBody), latencyMs, nil
}

func parseCloudflareTraceIP(body string) string {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "ip=") {
			cand := strings.TrimSpace(strings.TrimPrefix(line, "ip="))
			if addr, err := netip.ParseAddr(cand); err == nil {
				return addr.Unmap().String()
			}
		}
	}
	return ""
}

func (d *daemonRuntime) setupTUN(ctx context.Context) (control.SetupTUNResult, error) {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		exe = "tetherx"
	} else if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil && resolved != "" {
		exe = resolved
	}
	sudoCmd := fmt.Sprintf("sudo %s setup-linux", exe)

	if d.getTUNStatus().Available {
		return control.SetupTUNResult{
			OK:      true,
			Message: "System-wide TUN (tetherx0) is already active.",
			Command: sudoCmd,
		}, nil
	}

	pkexecPath, err := exec.LookPath("pkexec")
	if err != nil {
		return control.SetupTUNResult{
			OK:      false,
			Message: "pkexec is unavailable on this host; run the sudo command below in a terminal.",
			Command: sudoCmd,
		}, nil
	}

	setupCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(setupCtx, pkexecPath, exe, "setup-linux", "--bin", exe).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return control.SetupTUNResult{
				OK:      false,
				Message: fmt.Sprintf("Privileged TUN setup failed or canceled (%v: %s)", err, msg),
				Command: sudoCmd,
			}, nil
		}
		return control.SetupTUNResult{
			OK:      false,
			Message: fmt.Sprintf("Privileged TUN setup failed or canceled (%v)", err),
			Command: sudoCmd,
		}, nil
	}

	_ = exec.CommandContext(setupCtx, "systemctl", "start", "tetherx.service").Run()
	return control.SetupTUNResult{
		OK:      true,
		Message: "System-wide TUN setup installed (/usr/local/bin/tetherx + tetherx.service). Enable or restart tetherx.service to activate tetherx0.",
		Command: sudoCmd,
	}, nil
}

// --- Desktop App Installer & Launcher ---

type installDesktopOptions struct {
	BinPath string
	HomeDir string
	DryRun  bool
	RunCmd  func(ctx context.Context, name string, args ...string) error
}

func cmdInstallDesktop(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("install-desktop", flag.ContinueOnError)
	fs.SetOutput(stderr)
	binFlag := fs.String("bin", "", "Path to tetherx binary")
	dryRun := fs.Bool("dry-run", false, "Print desktop installation files and commands without modifying the system")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	binPath := strings.TrimSpace(*binFlag)
	if binPath == "" {
		exe, err := os.Executable()
		if err != nil || exe == "" {
			return errors.New("could not determine tetherx executable path; pass --bin PATH")
		}
		if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil && resolved != "" {
			exe = resolved
		}
		binPath = exe
	}

	return runInstallDesktop(ctx, installDesktopOptions{
		BinPath: binPath,
		DryRun:  *dryRun,
	}, stdout)
}

func runInstallDesktop(ctx context.Context, opts installDesktopOptions, stdout io.Writer) error {
	home := strings.TrimSpace(opts.HomeDir)
	if home == "" {
		home = os.Getenv("HOME")
	}
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil || home == "" {
			return errors.New("could not resolve user home directory")
		}
	}

	bin := strings.TrimSpace(opts.BinPath)
	if bin == "" {
		return errors.New("missing binary path")
	}

	iconPath := filepath.Join(home, ".local", "share", "icons", "hicolor", "scalable", "apps", "tetherx.svg")
	appsDir := filepath.Join(home, ".local", "share", "applications")
	desktopPath := filepath.Join(appsDir, "tetherx.desktop")
	userUnitPath := filepath.Join(home, ".config", "systemd", "user", "tetherx.service")

	execBin := bin
	if strings.ContainsAny(execBin, " \t") {
		execBin = `"` + strings.ReplaceAll(execBin, `"`, `\"`) + `"`
	}
	desktopEntry := fmt.Sprintf(`[Desktop Entry]
Name=TetherX
Comment=Share your Android phone's internet over USB without using hotspot data
Exec=%s open
Icon=tetherx
Terminal=false
Type=Application
StartupWMClass=TetherX
Categories=Network;Utility;
`, execBin)

	unitContent := bytes.ReplaceAll(packaging.UserSystemdService, []byte("__BIN_PATH__"), []byte(bin))

	if opts.DryRun {
		fmt.Fprintf(stdout, `TetherX Desktop Install (dry-run)
Binary:          %s
Icon:            %s
Desktop entry:   %s
User systemd:    %s

%s:
%s
%s:
%s`,
			bin, iconPath, desktopPath, userUnitPath,
			desktopPath, desktopEntry,
			userUnitPath, string(unitContent),
		)
		return nil
	}

	for _, fSpec := range []struct {
		path string
		data []byte
	}{
		{iconPath, packaging.SVGIcon},
		{desktopPath, []byte(desktopEntry)},
		{userUnitPath, unitContent},
	} {
		if err := os.MkdirAll(filepath.Dir(fSpec.path), 0o755); err != nil {
			return fmt.Errorf("create dir for %q: %w", fSpec.path, err)
		}
		if err := os.WriteFile(fSpec.path, fSpec.data, 0o644); err != nil {
			return fmt.Errorf("write %q: %w", fSpec.path, err)
		}
	}

	runCmd := opts.RunCmd
	if runCmd == nil {
		runCmd = func(c context.Context, name string, args ...string) error {
			if _, err := exec.LookPath(name); err != nil {
				return err
			}
			return exec.CommandContext(c, name, args...).Run()
		}
	}

	_ = runCmd(ctx, "update-desktop-database", appsDir)
	reloadErr := runCmd(ctx, "systemctl", "--user", "daemon-reload")
	enableErr := runCmd(ctx, "systemctl", "--user", "enable", "--now", "tetherx.service")

	fmt.Fprintf(stdout, "TetherX desktop integration installed:\n  Icon:          %s\n  Launcher:      %s\n  User service:  %s\n",
		iconPath, desktopPath, userUnitPath)
	if reloadErr == nil && enableErr == nil {
		fmt.Fprintln(stdout, "  systemd user:  tetherx.service enabled and started")
	} else {
		fmt.Fprintln(stdout, "  systemd user:  unit written (run 'systemctl --user enable --now tetherx.service' inside a graphical session)")
	}
	fmt.Fprintln(stdout, "\nLaunch TetherX from your app menu or run: tetherx open")
	return nil
}

type openOptions struct {
	System     bool
	SocketPath string
	ConfigPath string
	NoBrowser  bool
	SelfBin    string
	TrySystemd bool
	LaunchURL  func(ctx context.Context, url string) error
}

func cmdOpen(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	fs.SetOutput(stderr)
	system := fs.Bool("system", false, "Target system daemon socket")
	sockFlag := fs.String("socket", "", "Override control Unix socket path")
	cfgFlag := fs.String("config", "", "Override config.toml path")
	noBrowser := fs.Bool("no-browser", false, "Ensure daemon is running and print Web UI URL without launching a window")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	exe, err := os.Executable()
	if err == nil && exe != "" {
		if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil && resolved != "" {
			exe = resolved
		}
	}

	return runOpen(ctx, openOptions{
		System:     *system,
		SocketPath: *sockFlag,
		ConfigPath: *cfgFlag,
		NoBrowser:  *noBrowser,
		SelfBin:    exe,
		TrySystemd: !*system && *sockFlag == "",
	}, stdout)
}

func runOpen(ctx context.Context, opts openOptions, stdout io.Writer) error {
	cfgPath := opts.ConfigPath
	if cfgPath == "" {
		cfgPath = config.RuntimePaths(opts.System).ConfigFile
	}
	cfg := config.Default()
	if loaded, err := config.Load(cfgPath); err == nil {
		cfg = loaded
	}
	webuiAddr := strings.TrimSpace(cfg.Control.WebUIAddr)
	if webuiAddr == "" {
		webuiAddr = "127.0.0.1:17420"
	}

	sockPath := resolveSocketPath(opts.System, opts.SocketPath)
	probeDaemonURL := func() string {
		if sockPath != "" {
			var frame control.TelemetryFrame
			c := newUnixHTTPClient(sockPath)
			pCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			err := doUnixJSON(pCtx, c, http.MethodGet, "/api/status", nil, &frame)
			cancel()
			c.CloseIdleConnections()
			if err == nil && frame.Proxy.WebUIAddr != "" {
				return "http://" + frame.Proxy.WebUIAddr
			}
		}
		u := "http://" + webuiAddr
		httpClient := &http.Client{Timeout: 500 * time.Millisecond}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u+"/api/status", nil)
		if err == nil {
			if resp, rerr := httpClient.Do(req); rerr == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return u
				}
			}
		}
		return ""
	}

	targetURL := probeDaemonURL()
	if targetURL == "" {
		startedViaSystemd := false
		if opts.TrySystemd {
			if _, err := exec.LookPath("systemctl"); err == nil {
				sCtx, sCancel := context.WithTimeout(ctx, 2*time.Second)
				if err := exec.CommandContext(sCtx, "systemctl", "--user", "start", "tetherx.service").Run(); err == nil {
					startedViaSystemd = true
				}
				sCancel()
			}
		}
		if startedViaSystemd {
			dl := time.Now().Add(1500 * time.Millisecond)
			for time.Now().Before(dl) {
				if u := probeDaemonURL(); u != "" {
					targetURL = u
					break
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
		if targetURL == "" {
			if opts.SelfBin == "" {
				return errors.New("daemon is not running and executable path is unknown")
			}
			var dArgs []string
			if opts.System {
				dArgs = append(dArgs, "--system")
			}
			if opts.ConfigPath != "" {
				dArgs = append(dArgs, "--config", opts.ConfigPath)
			}
			if opts.SocketPath != "" {
				dArgs = append(dArgs, "--socket", opts.SocketPath)
			}
			if err := startDetachedProcess(opts.SelfBin, append([]string{"daemon"}, dArgs...)...); err != nil {
				return fmt.Errorf("start tetherx daemon: %w", err)
			}
			dl := time.Now().Add(5 * time.Second)
			for time.Now().Before(dl) {
				if u := probeDaemonURL(); u != "" {
					targetURL = u
					break
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
	}

	if targetURL == "" {
		return fmt.Errorf("timed out waiting for TetherX daemon at http://%s", webuiAddr)
	}

	fmt.Fprintf(stdout, "TetherX Web UI: %s\n", targetURL)
	if opts.NoBrowser {
		return nil
	}
	if opts.LaunchURL != nil {
		return opts.LaunchURL(ctx, targetURL)
	}
	return launchStandaloneBrowser(targetURL)
}
