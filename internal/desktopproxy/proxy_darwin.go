//go:build darwin

// Package desktopproxy manages crash-safe macOS networksetup proxy configuration.
package desktopproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	snapshotVersion = 1
	cmdTimeout      = 3 * time.Second
)

var defaultDarwinBypass = []string{
	"localhost",
	"127.0.0.0/8",
	"::1",
	"10.214.0.0/24",
	"*.local",
}

// RunFunc executes an OS command and returns its combined output.
type RunFunc func(ctx context.Context, name string, args ...string) (string, error)

// Snapshot preserves prior macOS networksetup proxy state for the active service.
type Snapshot struct {
	Version    int       `json:"version"`
	CreatedAt  time.Time `json:"created_at"`
	Service    string    `json:"service"`
	HTTPEnable bool      `json:"http_enable"`
	HTTPHost   string    `json:"http_host"`
	HTTPPort   string    `json:"http_port"`
	HTTPSEn    bool      `json:"https_enable"`
	HTTPSHost  string    `json:"https_host"`
	HTTPSPort  string    `json:"https_port"`
	SOCKSEn    bool      `json:"socks_enable"`
	SOCKSHost  string    `json:"socks_host"`
	SOCKSPort  string    `json:"socks_port"`
	Bypass     []string  `json:"bypass,omitempty"`
}

type appliedState struct {
	httpHost    string
	httpPort    int
	socksHost   string
	socksPort   int
	ignoreHosts []string
}

func (a appliedState) equal(b appliedState) bool {
	return a.httpHost == b.httpHost &&
		a.httpPort == b.httpPort &&
		a.socksHost == b.socksHost &&
		a.socksPort == b.socksPort &&
		slices.Equal(a.ignoreHosts, b.ignoreHosts)
}

// Manager safely toggles macOS System Settings network proxies via networksetup.
type Manager struct {
	statePath string
	runCmd    RunFunc

	mu        sync.Mutex
	service   string
	available bool
	active    bool
	reason    string
	applied   appliedState
}

// New constructs a macOS desktop proxy Manager storing snapshots at statePath.
func New(statePath string, runCmd RunFunc) *Manager {
	m := &Manager{
		statePath: statePath,
		runCmd:    runCmd,
	}
	if m.runCmd == nil {
		if _, err := exec.LookPath("networksetup"); err != nil {
			m.available = false
			m.reason = "networksetup unavailable"
			return m
		}
		m.runCmd = defaultRunCmd
	}
	ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout)
	defer cancel()
	svc := m.detectPrimaryService(ctx)
	if svc == "" {
		m.available = false
		m.reason = "no active macOS network service detected"
		return m
	}
	m.service = svc
	m.available = true
	m.reason = "macOS desktop proxy ready (" + svc + ")"
	return m
}

func defaultRunCmd(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// Available reports whether macOS proxy management is supported.
func (m *Manager) Available() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.available
}

// Active reports whether TetherX currently owns the macOS proxy configuration.
func (m *Manager) Active() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

// Status returns availability, active ownership, and status reason.
func (m *Manager) Status() (available, active bool, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.available, m.active, m.reason
}

// Enable snapshots pre-existing macOS proxy settings and configures manual HTTP/HTTPS/SOCKS proxies.
func (m *Manager) Enable(httpHost string, httpPort int, socksHost string, socksPort int, ignoreHosts []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.available {
		return nil
	}
	if httpPort > 0 && strings.TrimSpace(httpHost) == "" {
		httpHost = "127.0.0.1"
	}
	if socksPort > 0 && strings.TrimSpace(socksHost) == "" {
		socksHost = "127.0.0.1"
	}
	if httpPort <= 0 && socksPort <= 0 {
		return nil
	}

	merged := mergeStrings(defaultDarwinBypass, ignoreHosts)
	target := appliedState{
		httpHost:    httpHost,
		httpPort:    httpPort,
		socksHost:   socksHost,
		socksPort:   socksPort,
		ignoreHosts: merged,
	}
	if m.active && m.applied.equal(target) {
		if _, err := os.Stat(m.statePath); err == nil {
			return nil
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var snap Snapshot
	raw, err := os.ReadFile(m.statePath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		snap = m.captureSnapshot(ctx)
		if encoded, merr := json.MarshalIndent(snap, "", "  "); merr == nil {
			if werr := writeFileAtomic(m.statePath, encoded, 0o600); werr != nil {
				return werr
			}
		}
	} else if len(bytes.TrimSpace(raw)) > 0 {
		if uerr := json.Unmarshal(raw, &snap); uerr != nil {
			return uerr
		}
	}

	bypassArgs := append([]string{"-setproxybypassdomains", m.service}, merged...)
	if _, err := m.runCmd(ctx, "networksetup", bypassArgs...); err != nil {
		_, _ = m.recoverLocked()
		return err
	}
	if httpPort > 0 {
		pStr := strconv.Itoa(httpPort)
		if _, err := m.runCmd(ctx, "networksetup", "-setwebproxy", m.service, httpHost, pStr); err != nil {
			_, _ = m.recoverLocked()
			return err
		}
		if _, err := m.runCmd(ctx, "networksetup", "-setsecurewebproxy", m.service, httpHost, pStr); err != nil {
			_, _ = m.recoverLocked()
			return err
		}
	}
	if socksPort > 0 {
		if _, err := m.runCmd(ctx, "networksetup", "-setsocksfirewallproxy", m.service, socksHost, strconv.Itoa(socksPort)); err != nil {
			_, _ = m.recoverLocked()
			return err
		}
	}

	m.active = true
	m.applied = target
	return nil
}

// Disable restores prior macOS proxy settings and deletes proxystate.json.
func (m *Manager) Disable() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.available {
		m.active = false
		m.applied = appliedState{}
		return nil
	}
	_, err := m.recoverLocked()
	return err
}

// RecoverIfStale restores macOS proxy settings if proxystate.json is present.
func (m *Manager) RecoverIfStale() (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.available {
		m.active = false
		m.applied = appliedState{}
		return false, nil
	}
	return m.recoverLocked()
}

func (m *Manager) recoverLocked() (bool, error) {
	raw, err := os.ReadFile(m.statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			m.active = false
			m.applied = appliedState{}
			return false, nil
		}
		return false, err
	}
	var snap Snapshot
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &snap); err != nil {
			return false, err
		}
	}
	svc := snap.Service
	if svc == "" {
		svc = m.service
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if snap.HTTPEnable && snap.HTTPHost != "" && snap.HTTPPort != "" {
		_, _ = m.runCmd(ctx, "networksetup", "-setwebproxy", svc, snap.HTTPHost, snap.HTTPPort)
	} else {
		_, _ = m.runCmd(ctx, "networksetup", "-setwebproxystate", svc, "off")
	}
	if snap.HTTPSEn && snap.HTTPSHost != "" && snap.HTTPSPort != "" {
		_, _ = m.runCmd(ctx, "networksetup", "-setsecurewebproxy", svc, snap.HTTPSHost, snap.HTTPSPort)
	} else {
		_, _ = m.runCmd(ctx, "networksetup", "-setsecurewebproxystate", svc, "off")
	}
	if snap.SOCKSEn && snap.SOCKSHost != "" && snap.SOCKSPort != "" {
		_, _ = m.runCmd(ctx, "networksetup", "-setsocksfirewallproxy", svc, snap.SOCKSHost, snap.SOCKSPort)
	} else {
		_, _ = m.runCmd(ctx, "networksetup", "-setsocksfirewallproxystate", svc, "off")
	}
	if len(snap.Bypass) > 0 {
		_, _ = m.runCmd(ctx, "networksetup", append([]string{"-setproxybypassdomains", svc}, snap.Bypass...)...)
	} else {
		_, _ = m.runCmd(ctx, "networksetup", "-setproxybypassdomains", svc, "Empty")
	}

	if err := os.Remove(m.statePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	m.active = false
	m.applied = appliedState{}
	return true, nil
}

func (m *Manager) detectPrimaryService(ctx context.Context) string {
	out, err := m.runCmd(ctx, "networksetup", "-listallnetworkservices")
	if err != nil {
		return ""
	}
	var fallback string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "An asterisk") || strings.HasPrefix(line, "*") {
			continue
		}
		if strings.EqualFold(line, "Wi-Fi") {
			return line
		}
		if fallback == "" {
			fallback = line
		}
	}
	return fallback
}

func (m *Manager) captureSnapshot(ctx context.Context) Snapshot {
	snap := Snapshot{
		Version:   snapshotVersion,
		CreatedAt: time.Now().UTC(),
		Service:   m.service,
	}
	if out, err := m.runCmd(ctx, "networksetup", "-getwebproxy", m.service); err == nil {
		snap.HTTPEnable, snap.HTTPHost, snap.HTTPPort = parseMacProxyOutput(out)
	}
	if out, err := m.runCmd(ctx, "networksetup", "-getsecurewebproxy", m.service); err == nil {
		snap.HTTPSEn, snap.HTTPSHost, snap.HTTPSPort = parseMacProxyOutput(out)
	}
	if out, err := m.runCmd(ctx, "networksetup", "-getsocksfirewallproxy", m.service); err == nil {
		snap.SOCKSEn, snap.SOCKSHost, snap.SOCKSPort = parseMacProxyOutput(out)
	}
	if out, err := m.runCmd(ctx, "networksetup", "-getproxybypassdomains", m.service); err == nil {
		for _, line := range strings.Split(out, "\n") {
			t := strings.TrimSpace(line)
			if t != "" && !strings.Contains(t, "There aren't any") {
				snap.Bypass = append(snap.Bypass, t)
			}
		}
	}
	return snap
}

func parseMacProxyOutput(out string) (enabled bool, host string, port string) {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		val := strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "Enabled":
			enabled = strings.EqualFold(val, "Yes")
		case "Server":
			host = val
		case "Port":
			port = val
		}
	}
	return
}

func mergeStrings(a, b []string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, grp := range [][]string{a, b} {
		for _, item := range grp {
			t := strings.TrimSpace(item)
			if t == "" {
				continue
			}
			if _, ok := seen[t]; !ok {
				seen[t] = struct{}{}
				out = append(out, t)
			}
		}
	}
	return out
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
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
		return err
	}
	_ = tmp.Chmod(perm)
	_ = tmp.Sync()
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
