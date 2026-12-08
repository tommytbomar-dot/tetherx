//go:build windows

// Package desktopproxy manages crash-safe Windows Internet Settings proxy configuration via reg.exe.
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
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	winRegKey       = `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	snapshotVersion = 1
	cmdTimeout      = 3 * time.Second
)

var defaultWinBypass = []string{
	"localhost",
	"127.*",
	"10.214.0.*",
	"<local>",
}

// RunFunc executes an OS command and returns its combined output.
type RunFunc func(ctx context.Context, name string, args ...string) (string, error)

// Snapshot stores prior Windows Internet Settings values for crash-safe recovery.
type Snapshot struct {
	Version       int       `json:"version"`
	CreatedAt     time.Time `json:"created_at"`
	ProxyEnable   string    `json:"proxy_enable"`
	ProxyServer   string    `json:"proxy_server"`
	ProxyOverride string    `json:"proxy_override"`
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

// Manager safely toggles HKCU Internet Settings proxy settings on Windows.
type Manager struct {
	statePath string
	runCmd    RunFunc

	mu        sync.Mutex
	available bool
	active    bool
	reason    string
	applied   appliedState
}

// New constructs a Windows desktop proxy Manager storing snapshots at statePath.
func New(statePath string, runCmd RunFunc) *Manager {
	m := &Manager{
		statePath: statePath,
		runCmd:    runCmd,
	}
	if m.runCmd == nil {
		if _, err := exec.LookPath("reg"); err != nil {
			m.available = false
			m.reason = "Windows reg.exe unavailable"
			return m
		}
		m.runCmd = defaultRunCmd
	}
	m.available = true
	m.reason = "Windows desktop proxy ready"
	return m
}

func defaultRunCmd(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// Available reports whether Windows desktop proxy management is supported.
func (m *Manager) Available() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.available
}

// Active reports whether TetherX currently owns the Windows desktop proxy configuration.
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

// Enable snapshots existing Windows proxy settings and applies manual HTTP/HTTPS/SOCKS endpoints.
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

	merged := mergeStrings(defaultWinBypass, ignoreHosts)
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
			return fmt.Errorf("read proxystate %q: %w", m.statePath, err)
		}
		snap = Snapshot{
			Version:       snapshotVersion,
			CreatedAt:     time.Now().UTC(),
			ProxyEnable:   m.queryReg(ctx, "ProxyEnable"),
			ProxyServer:   m.queryReg(ctx, "ProxyServer"),
			ProxyOverride: m.queryReg(ctx, "ProxyOverride"),
		}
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

	var parts []string
	if httpPort > 0 {
		ep := fmt.Sprintf("%s:%d", httpHost, httpPort)
		parts = append(parts, "http="+ep, "https="+ep)
	}
	if socksPort > 0 {
		parts = append(parts, fmt.Sprintf("socks=%s:%d", socksHost, socksPort))
	}
	if err := m.setRegSZ(ctx, "ProxyServer", strings.Join(parts, ";")); err != nil {
		_, _ = m.recoverLocked()
		return err
	}
	if err := m.setRegSZ(ctx, "ProxyOverride", strings.Join(merged, ";")); err != nil {
		_, _ = m.recoverLocked()
		return err
	}
	if err := m.setRegDWORD(ctx, "ProxyEnable", "1"); err != nil {
		_, _ = m.recoverLocked()
		return err
	}

	m.active = true
	m.applied = target
	return nil
}

// Disable restores prior Windows proxy settings from proxystate.json and deletes the snapshot.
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

// RecoverIfStale restores Windows proxy settings if an unrecovered proxystate.json exists.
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	enableVal := "0"
	if strings.TrimSpace(snap.ProxyEnable) == "1" || strings.EqualFold(strings.TrimSpace(snap.ProxyEnable), "0x1") {
		enableVal = "1"
	}
	if err := m.setRegDWORD(ctx, "ProxyEnable", enableVal); err != nil {
		return false, err
	}
	if err := m.setRegSZ(ctx, "ProxyServer", snap.ProxyServer); err != nil {
		return false, err
	}
	if err := m.setRegSZ(ctx, "ProxyOverride", snap.ProxyOverride); err != nil {
		return false, err
	}
	if err := os.Remove(m.statePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	m.active = false
	m.applied = appliedState{}
	return true, nil
}

var regValueRe = regexp.MustCompile(`REG_[A-Z_]+\s+(.*)`)

func (m *Manager) queryReg(ctx context.Context, valueName string) string {
	out, err := m.runCmd(ctx, "reg", "query", winRegKey, "/v", valueName)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, valueName) {
			if match := regValueRe.FindStringSubmatch(line); len(match) == 2 {
				return strings.TrimSpace(match[1])
			}
		}
	}
	return ""
}

func (m *Manager) setRegSZ(ctx context.Context, valueName, data string) error {
	_, err := m.runCmd(ctx, "reg", "add", winRegKey, "/v", valueName, "/t", "REG_SZ", "/d", data, "/f")
	return err
}

func (m *Manager) setRegDWORD(ctx context.Context, valueName, data string) error {
	_, err := m.runCmd(ctx, "reg", "add", winRegKey, "/v", valueName, "/t", "REG_DWORD", "/d", data, "/f")
	return err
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
