// Package config manages TetherX configuration, runtime paths, and persistent device LAN leases.
package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Config holds the complete TetherX daemon and CLI configuration.
type Config struct {
	Transport TransportConfig         `toml:"transport"`
	Network   NetworkConfig           `toml:"network"`
	DNS       DNSConfig               `toml:"dns"`
	Proxy     ProxyConfig             `toml:"proxy"`
	Control   ControlConfig           `toml:"control"`
	Power     PowerConfig             `toml:"power"`
	Budget    BudgetConfig            `toml:"budget"`
	QoS       QoSConfig               `toml:"qos"`
	Failover  FailoverConfig          `toml:"failover"`
	Devices   map[string]DeviceConfig `toml:"devices"`
}

// BudgetConfig is the laptop-side data budget (internal/budget): per-phone usage
// from session byte counters and, when CountClients is on, per hotspot client
// usage from nftables counters in the "inet tetherx_budget" table.
type BudgetConfig struct {
	// Disabled turns all budget accounting off (default: phone accounting on).
	Disabled bool `toml:"disabled,omitempty" json:"disabled,omitempty"`
	// CountClients installs per-client counters (forward hook, counters only)
	// so hotspot clients (TV, ...) and the laptop itself can be told apart.
	CountClients bool `toml:"count_clients" json:"count_clients"`
	// HotspotIface limits client discovery (ARP table) to this interface; "" = any
	// non-TUN interface.
	HotspotIface string `toml:"hotspot_iface,omitempty" json:"hotspot_iface,omitempty"`
	// TunIface is the TetherX TUN the hotspot is NATed into (default "tetherx0").
	TunIface string `toml:"tun_iface,omitempty" json:"tun_iface,omitempty"`
	// ResetDay is the default monthly reset day (1..31; clamped to short months).
	ResetDay int `toml:"reset_day,omitempty" json:"reset_day,omitempty"`
	// LaptopCapGB caps this computer's own traffic (phones total - clients).
	LaptopCapGB float64 `toml:"laptop_cap_gb,omitempty" json:"laptop_cap_gb,omitempty"`
	// Phones holds per-phone caps by serial.
	Phones map[string]PhoneBudget `toml:"phones,omitempty" json:"phones,omitempty"`
	// Clients holds per hotspot client caps and over-budget actions.
	Clients []ClientBudget `toml:"clients,omitempty" json:"clients,omitempty"`
}

// PhoneBudget is one phone's monthly cap (0 = track only).
type PhoneBudget struct {
	Name     string  `toml:"name,omitempty" json:"name,omitempty"`
	CapGB    float64 `toml:"cap_gb" json:"cap_gb"`
	ResetDay int     `toml:"reset_day,omitempty" json:"reset_day,omitempty"`
}

// ClientBudget is one hotspot client's cap. Action is "warn" (default), "pause"
// (drop its forwarding while over budget) or "throttle_kbit" (police it to
// ThrottleKbit while over budget). Enforcement never happens unless set here.
type ClientBudget struct {
	Name         string  `toml:"name" json:"name"`
	MAC          string  `toml:"mac,omitempty" json:"mac,omitempty"`
	IP           string  `toml:"ip,omitempty" json:"ip,omitempty"`
	CapGB        float64 `toml:"cap_gb" json:"cap_gb"`
	ResetDay     int     `toml:"reset_day,omitempty" json:"reset_day,omitempty"`
	Action       string  `toml:"action,omitempty" json:"action,omitempty"`
	ThrottleKbit int     `toml:"throttle_kbit,omitempty" json:"throttle_kbit,omitempty"`
}

// TransportConfig controls USB transport selection and MTP safety behavior.
type TransportConfig struct {
	Preferred     string `toml:"preferred"`
	AOAAutoSwitch bool   `toml:"aoa_auto_switch"`
}

// NetworkConfig configures virtual LAN addressing, tethering mode, MTU, and header stealth.
type NetworkConfig struct {
	Mode          string `toml:"mode"`
	IPv6Mode      string `toml:"ipv6_mode"`
	MTU           int    `toml:"mtu"`
	SubnetV4      string `toml:"subnet_v4"`
	SubnetV6      string `toml:"subnet_v6"`
	MaskUserAgent bool   `toml:"mask_user_agent"`
	UserAgent     string `toml:"user_agent"`
	// Bonding spreads new connections across every connected phone (Forward mode)
	// instead of only the primary, so total speed can add up. Off by default.
	// It stays the on/off switch; BondingMode picks how (see EffectiveBondingMode).
	Bonding bool `toml:"bonding"`
	// HoldDownSeconds keeps the system-wide gateway (routes + DNS) up this long after
	// the last phone drops, so a blip or transport switch never takes the network
	// away. 0 = restore host routes at once (old behavior).
	HoldDownSeconds int `toml:"hold_down_seconds"`
	// HoldWaitSeconds bounds how long a new connection waits for a phone during the
	// hold-down before it is reset (0 = 15 s).
	HoldWaitSeconds int `toml:"hold_wait_seconds"`
	// BondingMode is "auto" (default when bonding is on: primary only until it is
	// saturated or unhealthy, then spill new sites over), "spread" (every connection
	// spread by speed) or "off".
	BondingMode string `toml:"bonding_mode,omitempty"`
	// BondingStickyMinutes keeps each destination site on one phone (stable public IP)
	// for this long after its last connection in auto mode. 0 = default (10); <0 = off.
	BondingStickyMinutes int `toml:"bonding_sticky_minutes,omitempty"`
	// SessionResume lets forwarded TCP streams survive a phone link drop for up to
	// 60 s (docs/session-resume.md). Inert until a phone app also advertises "resume".
	SessionResume bool `toml:"session_resume"`
}

// EffectiveBondingMode resolves Bonding + BondingMode to "off", "auto" or "spread":
// bonding = false is always off; bonding = true uses bonding_mode, default "auto".
func (n NetworkConfig) EffectiveBondingMode() string {
	if !n.Bonding {
		return "off"
	}
	switch m := strings.ToLower(strings.TrimSpace(n.BondingMode)); m {
	case "off", "auto", "spread":
		return m
	}
	return "auto"
}

// BondingSticky returns the auto-bonding destination stickiness (0 = off).
func (n NetworkConfig) BondingSticky() time.Duration {
	switch {
	case n.BondingStickyMinutes < 0:
		return 0
	case n.BondingStickyMinutes == 0:
		return 10 * time.Minute
	}
	return time.Duration(n.BondingStickyMinutes) * time.Minute
}

// DNSConfig configures the embedded DNS forwarder, upstream pools, and blocklists.
type DNSConfig struct {
	Mode           string   `toml:"mode"`
	Upstreams      []string `toml:"upstreams"`
	BlocklistPaths []string `toml:"blocklist_paths"`
	// CacheSize caps cached answers (LRU); 0 = 10000.
	CacheSize int `toml:"cache_size,omitempty"`
	// StaleMaxAgeSeconds keeps expired answers servable during outages (RFC 8767);
	// 0 = 86400 (1 day), negative disables serve-stale.
	StaleMaxAgeSeconds int `toml:"stale_max_age_seconds,omitempty"`
	// StaleClientTimeoutMs is how long a query for an expired answer waits for a
	// refresh before the stale answer is returned; 0 = 800.
	StaleClientTimeoutMs int `toml:"stale_client_timeout_ms,omitempty"`
	// DisablePrefetch turns off refreshing popular answers before they expire.
	DisablePrefetch bool `toml:"disable_prefetch,omitempty"`
	// DisableCachePersist turns off saving the DNS cache to the state dir
	// (dns_cache.bin, every 5 min and on shutdown) and loading it at start.
	DisableCachePersist bool `toml:"disable_cache_persist,omitempty"`
	// DisableHedging turns off racing the runner-up upstream when the best one is
	// slower than ~1.5x its usual latency.
	DisableHedging bool `toml:"disable_hedging,omitempty"`
}

// ProxyConfig configures unprivileged local SOCKS5 and HTTP CONNECT listeners.
type ProxyConfig struct {
	Socks5Addr      string `toml:"socks5_addr"`
	HTTPAddr        string `toml:"http_addr"`
	AutoSystemProxy bool   `toml:"auto_system_proxy"`
}

// ControlConfig configures the local HTTP/WebSocket control plane and Web UI.
type ControlConfig struct {
	WebUIAddr string `toml:"webui_addr"`
	// SocketGroup, when set, makes the daemon give its control socket to this group
	// with mode 0660 so desktop users in the group can run tetherx CLI commands.
	// Empty (default) keeps the old behaviour.
	SocketGroup string `toml:"socket_group,omitempty"`
}

// PowerConfig keeps the laptop awake while phones share internet through it.
type PowerConfig struct {
	// KeepAwake holds a logind sleep/idle inhibitor while a phone session is active.
	KeepAwake bool `toml:"keep_awake"`
	// BatteryFloorPct releases that inhibitor at or below this battery % while
	// discharging, so the laptop can still sleep safely. 0 disables the floor.
	BatteryFloorPct int `toml:"battery_floor_pct"`
}

// QoSConfig configures Smooth mode (adaptive anti-bufferbloat shaping with CAKE on
// the TUN; see internal/qos). Zero numbers take the built-in defaults.
type QoSConfig struct {
	// Mode is "off" (default) or "auto".
	Mode string `toml:"mode"`
	// MinMbit is the lowest rate either direction is ever shaped to (default 0.5; the floor is also at least 25% of the learned peak).
	MinMbit float64 `toml:"min_mbit,omitempty"`
	// MaxDownMbit / MaxUpMbit are the shaper ceilings (default 300 / 60).
	MaxDownMbit float64 `toml:"max_down_mbit,omitempty"`
	MaxUpMbit   float64 `toml:"max_up_mbit,omitempty"`
	// ShapeDownload also shapes downloads (IFB). Off by default: on phone links the
	// lag comes from uploads; shaping downloads cost most of the throughput live.
	ShapeDownload bool `toml:"shape_download,omitempty"`
	// DelayThresholdMs is the RTT rise over baseline that counts as bufferbloat (default 30).
	DelayThresholdMs int `toml:"delay_threshold_ms,omitempty"`
	// Reflectors are ip:port targets probed by TCP connect through the primary phone
	// (default 1.1.1.1:443, 8.8.8.8:443, 9.9.9.9:443).
	Reflectors []string `toml:"reflectors,omitempty"`
}

// DeviceConfig holds per-device overrides keyed by ADB/USB serial number.
type DeviceConfig struct {
	DeviceProxyPort int    `toml:"device_proxy_port"`
	Transport       string `toml:"transport"`
	AOAAutoSwitch   bool   `toml:"aoa_auto_switch"`
}

// Paths holds resolved configuration, runtime socket, and persistent state locations.
type Paths struct {
	ConfigDir      string
	RuntimeDir     string
	StateDir       string
	ConfigFile     string
	SocketFile     string
	LeasesFile     string
	NetStateFile   string
	ProxyStateFile string
	LicenseFile    string
}

// Default returns a Config populated with safe, MTP-preserving TetherX defaults.
func Default() Config {
	return Config{
		Transport: TransportConfig{
			Preferred:     "auto",
			AOAAutoSwitch: false,
		},
		Network: NetworkConfig{
			Mode:          "forward",
			IPv6Mode:      "auto",
			MTU:           1500,
			SubnetV4:      "10.214.0.0/24",
			SubnetV6:      "fd7e:7e40::/64",
			MaskUserAgent: true,

			// Gateway hold-down (make-before-break) across phone blips.
			HoldDownSeconds: 90,
			HoldWaitSeconds: 15,

			SessionResume: false, // experimental until tested live with the 1.3.0 app; enable with session_resume = true
		},
		DNS: DNSConfig{
			Mode: "auto",
			Upstreams: []string{
				"https://1.1.1.1/dns-query",
				"https://8.8.8.8/dns-query",
				"tls://1.1.1.1:853",
				"tls://8.8.8.8:853",
			},
			BlocklistPaths: []string{},
		},
		Proxy: ProxyConfig{
			Socks5Addr:      "127.0.0.1:1080",
			HTTPAddr:        "127.0.0.1:8080",
			AutoSystemProxy: false,
		},
		Control: ControlConfig{
			WebUIAddr: "127.0.0.1:17420",
		},
		Power: PowerConfig{
			KeepAwake:       true,
			BatteryFloorPct: 15,
		},
		QoS: QoSConfig{Mode: "off"},
		Failover: FailoverConfig{
			Enabled:  false,
			Order:    append([]string(nil), DefaultFailoverOrder...),
			ProbeURL: "http://connectivitycheck.gstatic.com/generate_204",
		},
		Devices: make(map[string]DeviceConfig),
	}
}

// RuntimePaths returns the canonical system-wide or per-user TetherX directories and files.
func RuntimePaths(system bool) Paths {
	var configDir, runtimeDir, stateDir, socketFile string
	switch runtime.GOOS {
	case "windows":
		cfgRoot, err := os.UserConfigDir()
		if err != nil || cfgRoot == "" {
			cfgRoot = os.TempDir()
		}
		base := filepath.Join(cfgRoot, "TetherX")
		configDir = base
		stateDir = filepath.Join(base, "state")
		runtimeDir = filepath.Join(base, "run")
		socketFile = ""
	case "darwin":
		cfgRoot, err := os.UserConfigDir()
		if err != nil || cfgRoot == "" {
			cfgRoot = os.TempDir()
		}
		base := filepath.Join(cfgRoot, "TetherX")
		configDir = base
		stateDir = filepath.Join(base, "state")
		runtimeDir = filepath.Join(os.TempDir(), fmt.Sprintf("tetherx-%d", os.Getuid()))
		socketFile = filepath.Join(runtimeDir, "tetherx.sock")
	default:
		if system {
			configDir = "/etc/tetherx"
			runtimeDir = "/run/tetherx"
			stateDir = "/var/lib/tetherx"
		} else {
			home, err := os.UserHomeDir()
			if err != nil || home == "" {
				home = os.Getenv("HOME")
			}
			if home == "" {
				home = "."
			}
			configDir = filepath.Join(home, ".config", "tetherx")
			runtimeDir = fmt.Sprintf("/run/user/%d", os.Getuid())
			stateDir = filepath.Join(home, ".local", "state", "tetherx")
		}
		socketFile = filepath.Join(runtimeDir, "tetherx.sock")
	}
	return Paths{
		ConfigDir:      configDir,
		RuntimeDir:     runtimeDir,
		StateDir:       stateDir,
		ConfigFile:     filepath.Join(configDir, "config.toml"),
		SocketFile:     socketFile,
		LeasesFile:     filepath.Join(stateDir, "leases.json"),
		NetStateFile:   filepath.Join(runtimeDir, "netstate.json"),
		ProxyStateFile: filepath.Join(runtimeDir, "proxystate.json"),
		LicenseFile:    filepath.Join(configDir, "license.key"),
	}
}

// Load reads a TOML config file over Default() values.
func Load(path string) (Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %q: %w", path, err)
	}
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("decode config %q: %w", path, err)
	}
	// bonding_mode = "auto"/"spread" alone (no bonding key) turns bonding on.
	if !md.IsDefined("network", "bonding") && cfg.Network.BondingMode != "" && !strings.EqualFold(cfg.Network.BondingMode, "off") {
		cfg.Network.Bonding = true
	}
	if cfg.Devices == nil {
		cfg.Devices = make(map[string]DeviceConfig)
	}
	return cfg, nil
}

// Save encodes cfg as TOML and writes it atomically to path.
func Save(path string, cfg Config) error {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(cfg); err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	return writeFileAtomic(path, buf.Bytes(), 0o644)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory %q: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %q: %w", dir, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file %q: %w", tmpName, err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file %q: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file %q: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file %q: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename %q to %q: %w", tmpName, path, err)
	}
	cleanup = false
	return nil
}
