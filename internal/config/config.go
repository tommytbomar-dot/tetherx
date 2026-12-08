// Package config manages TetherX configuration, runtime paths, and persistent device LAN leases.
package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/BurntSushi/toml"
)

// Config holds the complete TetherX daemon and CLI configuration.
type Config struct {
	Transport TransportConfig         `toml:"transport"`
	Network   NetworkConfig           `toml:"network"`
	DNS       DNSConfig               `toml:"dns"`
	Proxy     ProxyConfig             `toml:"proxy"`
	Control   ControlConfig           `toml:"control"`
	Devices   map[string]DeviceConfig `toml:"devices"`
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
}

// DNSConfig configures the embedded DNS forwarder, upstream pools, and blocklists.
type DNSConfig struct {
	Mode           string   `toml:"mode"`
	Upstreams      []string `toml:"upstreams"`
	BlocklistPaths []string `toml:"blocklist_paths"`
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
	if _, err := toml.Decode(string(data), &cfg); err != nil {
		return Config{}, fmt.Errorf("decode config %q: %w", path, err)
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
