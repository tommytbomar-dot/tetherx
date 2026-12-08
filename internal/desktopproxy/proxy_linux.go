//go:build linux

// Package desktopproxy manages crash-safe GNOME (gsettings) and KDE Plasma (kioslaverc)
// desktop proxy configuration.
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
	cmdTimeout      = 2 * time.Second
)

var defaultIgnoreHosts = []string{
	"localhost",
	"127.0.0.0/8",
	"::1",
	"10.214.0.0/24",
	"fd7e:7e40::/64",
}

// RunFunc executes a command and returns its trimmed or raw stdout/combined output.
type RunFunc func(ctx context.Context, name string, args ...string) (string, error)

// Snapshot captures pre-existing desktop proxy settings before TetherX overrides them.
type Snapshot struct {
	Version       int       `json:"version"`
	Backend       string    `json:"backend,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	Mode          string    `json:"mode"`
	IgnoreHosts   string    `json:"ignore_hosts"`
	HTTPHost      string    `json:"http_host"`
	HTTPPort      string    `json:"http_port"`
	HTTPSHost     string    `json:"https_host"`
	HTTPSPort     string    `json:"https_port"`
	SOCKSHost     string    `json:"socks_host"`
	SOCKSPort     string    `json:"socks_port"`
	KDEProxyType  string    `json:"kde_proxy_type,omitempty"`
	KDEHTTPProxy  string    `json:"kde_http_proxy,omitempty"`
	KDEHTTPSProxy string    `json:"kde_https_proxy,omitempty"`
	KDESOCKSProxy string    `json:"kde_socks_proxy,omitempty"`
	KDENoProxyFor string    `json:"kde_no_proxy_for,omitempty"`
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

// Manager safely toggles GNOME (org.gnome.system.proxy) or KDE Plasma (kioslaverc)
// proxy settings with atomic snapshot recovery.
type Manager struct {
	statePath string
	runCmd    RunFunc

	mu        sync.Mutex
	backend   string
	kreadBin  string
	kwriteBin string
	available bool
	active    bool
	reason    string
	applied   appliedState
}

// New constructs a desktop proxy Manager storing snapshots at statePath.
// When runCmd is nil, GNOME gsettings and KDE kreadconfig6/kwriteconfig6 (or Plasma 5) are probed.
func New(statePath string, runCmd RunFunc) *Manager {
	m := &Manager{
		statePath: statePath,
		runCmd:    runCmd,
	}
	probeRunner := runCmd
	hasGSettings := true
	if probeRunner == nil {
		if _, err := exec.LookPath("gsettings"); err != nil {
			hasGSettings = false
		}
		probeRunner = defaultRunCmd
	}

	ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout)
	defer cancel()

	var gnomeErrReason string
	if hasGSettings {
		out, err := probeRunner(ctx, "gsettings", "writable", "org.gnome.system.proxy", "mode")
		if err == nil && strings.TrimSpace(out) == "true" {
			m.runCmd = probeRunner
			m.backend = "gnome"
			m.available = true
			m.reason = "GNOME desktop proxy ready"
			return m
		}
		if err != nil {
			gnomeErrReason = fmt.Sprintf("GNOME proxy schema unavailable (%v)", err)
		} else {
			gnomeErrReason = "GNOME proxy settings not writable"
		}
	} else {
		gnomeErrReason = "gsettings not installed"
	}

	// Fallback to KDE Plasma (Plasma 6 kreadconfig6/kwriteconfig6, then Plasma 5).
	kdePairs := [][2]string{
		{"kreadconfig6", "kwriteconfig6"},
		{"kreadconfig5", "kwriteconfig5"},
	}
	for _, pair := range kdePairs {
		kread, kwrite := pair[0], pair[1]
		if runCmd == nil {
			if _, err := exec.LookPath(kread); err != nil {
				continue
			}
			if _, err := exec.LookPath(kwrite); err != nil {
				continue
			}
		}
		if _, err := probeRunner(ctx, kread, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "ProxyType"); err == nil {
			m.runCmd = probeRunner
			m.backend = "kde"
			m.kreadBin = kread
			m.kwriteBin = kwrite
			m.available = true
			m.reason = "KDE Plasma desktop proxy ready"
			return m
		}
	}

	m.available = false
	m.reason = gnomeErrReason
	return m
}

func defaultRunCmd(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return string(out), fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, msg)
		}
		return string(out), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return string(out), nil
}

// Available reports whether GNOME proxy management is supported in the current session.
func (m *Manager) Available() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.available
}

// Active reports whether TetherX currently owns the GNOME desktop proxy configuration.
func (m *Manager) Active() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

// Status returns availability, active ownership, and a human-readable status reason.
func (m *Manager) Status() (available, active bool, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.available, m.active, m.reason
}

// Enable snapshots existing GNOME proxy settings (if not already snapshotted) and applies
// manual HTTP, HTTPS, and SOCKS proxy endpoints.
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

	mergedBypass := mergeHosts(defaultIgnoreHosts, ignoreHosts)
	target := appliedState{
		httpHost:    httpHost,
		httpPort:    httpPort,
		socksHost:   socksHost,
		socksPort:   socksPort,
		ignoreHosts: mergedBypass,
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
		snap, err = m.captureSnapshotLocked(ctx)
		if err != nil {
			return err
		}
		encoded, merr := json.MarshalIndent(snap, "", "  ")
		if merr != nil {
			return fmt.Errorf("marshal proxystate snapshot: %w", merr)
		}
		if werr := writeFileAtomic(m.statePath, encoded, 0o600); werr != nil {
			return fmt.Errorf("persist proxystate %q: %w", m.statePath, werr)
		}
	} else if len(bytes.TrimSpace(raw)) > 0 {
		if uerr := json.Unmarshal(raw, &snap); uerr != nil {
			return fmt.Errorf("parse proxystate %q: %w", m.statePath, uerr)
		}
	}

	rollback := func(cause error) error {
		if _, rerr := m.recoverLocked(); rerr != nil {
			return fmt.Errorf("%w (rollback failed: %v)", cause, rerr)
		}
		return cause
	}

	existingIgnore := parseGVariantStringArray(snap.IgnoreHosts)
	if m.backend == "kde" {
		existingKDE := splitCSVHosts(snap.KDENoProxyFor)
		finalKDE := mergeHosts(existingKDE, mergedBypass)
		if err := m.setKDESetting(ctx, "NoProxyFor", strings.Join(finalKDE, ",")); err != nil {
			return rollback(err)
		}
		if httpPort > 0 {
			httpVal := fmt.Sprintf("http://%s %d", httpHost, httpPort)
			if err := m.setKDESetting(ctx, "httpProxy", httpVal); err != nil {
				return rollback(err)
			}
			if err := m.setKDESetting(ctx, "httpsProxy", httpVal); err != nil {
				return rollback(err)
			}
		}
		if socksPort > 0 {
			socksVal := fmt.Sprintf("socks://%s %d", socksHost, socksPort)
			if err := m.setKDESetting(ctx, "socksProxy", socksVal); err != nil {
				return rollback(err)
			}
		}
		if err := m.setKDESetting(ctx, "ProxyType", "1"); err != nil {
			return rollback(err)
		}
		m.notifyKIOReload(ctx)
		m.active = true
		m.applied = target
		return nil
	}

	finalIgnore := mergeHosts(existingIgnore, mergedBypass)
	if err := m.setSetting(ctx, "org.gnome.system.proxy", "ignore-hosts", formatGVariantStringArray(finalIgnore)); err != nil {
		return rollback(err)
	}

	if httpPort > 0 {
		qHost := quoteGVariantString(httpHost)
		pStr := strconv.Itoa(httpPort)
		if err := m.setSetting(ctx, "org.gnome.system.proxy.http", "host", qHost); err != nil {
			return rollback(err)
		}
		if err := m.setSetting(ctx, "org.gnome.system.proxy.http", "port", pStr); err != nil {
			return rollback(err)
		}
		if err := m.setSetting(ctx, "org.gnome.system.proxy.https", "host", qHost); err != nil {
			return rollback(err)
		}
		if err := m.setSetting(ctx, "org.gnome.system.proxy.https", "port", pStr); err != nil {
			return rollback(err)
		}
	}

	if socksPort > 0 {
		qHost := quoteGVariantString(socksHost)
		pStr := strconv.Itoa(socksPort)
		if err := m.setSetting(ctx, "org.gnome.system.proxy.socks", "host", qHost); err != nil {
			return rollback(err)
		}
		if err := m.setSetting(ctx, "org.gnome.system.proxy.socks", "port", pStr); err != nil {
			return rollback(err)
		}
	}

	if err := m.setSetting(ctx, "org.gnome.system.proxy", "mode", "'manual'"); err != nil {
		return rollback(err)
	}

	m.active = true
	m.applied = target
	return nil
}

// Disable restores the pre-existing GNOME proxy settings from proxystate.json and deletes the snapshot.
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

// RecoverIfStale restores GNOME proxy settings if an unrecovered proxystate.json file is present.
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
		return false, fmt.Errorf("read proxystate %q: %w", m.statePath, err)
	}

	var snap Snapshot
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &snap); err != nil {
			return false, fmt.Errorf("parse proxystate %q: %w", m.statePath, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var errs []error
	backend := snap.Backend
	if backend == "" {
		backend = m.backend
	}
	if backend == "kde" {
		restoreKDE := func(key, val string) {
			if err := m.setKDESetting(ctx, key, val); err != nil {
				errs = append(errs, err)
			}
		}
		proxyType := strings.TrimSpace(snap.KDEProxyType)
		if proxyType == "" {
			proxyType = "0"
		}
		restoreKDE("NoProxyFor", snap.KDENoProxyFor)
		restoreKDE("httpProxy", snap.KDEHTTPProxy)
		restoreKDE("httpsProxy", snap.KDEHTTPSProxy)
		restoreKDE("socksProxy", snap.KDESOCKSProxy)
		restoreKDE("ProxyType", proxyType)
		if len(errs) == 0 {
			m.notifyKIOReload(ctx)
		}
	} else {
		restore := func(schema, key, val string) {
			if strings.TrimSpace(val) == "" {
				return
			}
			if err := m.setSetting(ctx, schema, key, val); err != nil {
				errs = append(errs, err)
			}
		}

		restore("org.gnome.system.proxy", "ignore-hosts", snap.IgnoreHosts)
		restore("org.gnome.system.proxy.http", "host", snap.HTTPHost)
		restore("org.gnome.system.proxy.http", "port", snap.HTTPPort)
		restore("org.gnome.system.proxy.https", "host", snap.HTTPSHost)
		restore("org.gnome.system.proxy.https", "port", snap.HTTPSPort)
		restore("org.gnome.system.proxy.socks", "host", snap.SOCKSHost)
		restore("org.gnome.system.proxy.socks", "port", snap.SOCKSPort)
		restore("org.gnome.system.proxy", "mode", snap.Mode)
	}

	if err := errors.Join(errs...); err != nil {
		return false, err
	}
	if err := os.Remove(m.statePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("remove proxystate %q: %w", m.statePath, err)
	}
	m.active = false
	m.applied = appliedState{}
	return true, nil
}

func (m *Manager) captureSnapshotLocked(ctx context.Context) (Snapshot, error) {
	var err error
	snap := Snapshot{
		Version:   snapshotVersion,
		Backend:   m.backend,
		CreatedAt: time.Now().UTC(),
	}
	if m.backend == "kde" {
		if snap.KDEProxyType, err = m.getKDESetting(ctx, "ProxyType"); err != nil {
			return Snapshot{}, err
		}
		if snap.KDEHTTPProxy, err = m.getKDESetting(ctx, "httpProxy"); err != nil {
			return Snapshot{}, err
		}
		if snap.KDEHTTPSProxy, err = m.getKDESetting(ctx, "httpsProxy"); err != nil {
			return Snapshot{}, err
		}
		if snap.KDESOCKSProxy, err = m.getKDESetting(ctx, "socksProxy"); err != nil {
			return Snapshot{}, err
		}
		if snap.KDENoProxyFor, err = m.getKDESetting(ctx, "NoProxyFor"); err != nil {
			return Snapshot{}, err
		}
		return snap, nil
	}
	if snap.Mode, err = m.getSetting(ctx, "org.gnome.system.proxy", "mode"); err != nil {
		return Snapshot{}, err
	}
	if snap.IgnoreHosts, err = m.getSetting(ctx, "org.gnome.system.proxy", "ignore-hosts"); err != nil {
		return Snapshot{}, err
	}
	if snap.HTTPHost, err = m.getSetting(ctx, "org.gnome.system.proxy.http", "host"); err != nil {
		return Snapshot{}, err
	}
	if snap.HTTPPort, err = m.getSetting(ctx, "org.gnome.system.proxy.http", "port"); err != nil {
		return Snapshot{}, err
	}
	if snap.HTTPSHost, err = m.getSetting(ctx, "org.gnome.system.proxy.https", "host"); err != nil {
		return Snapshot{}, err
	}
	if snap.HTTPSPort, err = m.getSetting(ctx, "org.gnome.system.proxy.https", "port"); err != nil {
		return Snapshot{}, err
	}
	if snap.SOCKSHost, err = m.getSetting(ctx, "org.gnome.system.proxy.socks", "host"); err != nil {
		return Snapshot{}, err
	}
	if snap.SOCKSPort, err = m.getSetting(ctx, "org.gnome.system.proxy.socks", "port"); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

func (m *Manager) getSetting(ctx context.Context, schema, key string) (string, error) {
	out, err := m.runCmd(ctx, "gsettings", "get", schema, key)
	if err != nil {
		return "", fmt.Errorf("gsettings get %s %s: %w", schema, key, err)
	}
	return strings.TrimSpace(out), nil
}

func (m *Manager) setSetting(ctx context.Context, schema, key, val string) error {
	if _, err := m.runCmd(ctx, "gsettings", "set", schema, key, val); err != nil {
		return fmt.Errorf("gsettings set %s %s %s: %w", schema, key, val, err)
	}
	return nil
}

func (m *Manager) getKDESetting(ctx context.Context, key string) (string, error) {
	bin := m.kreadBin
	if bin == "" {
		bin = "kreadconfig6"
	}
	out, err := m.runCmd(ctx, bin, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", key)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", bin, key, err)
	}
	return strings.TrimSpace(out), nil
}

func (m *Manager) setKDESetting(ctx context.Context, key, val string) error {
	bin := m.kwriteBin
	if bin == "" {
		bin = "kwriteconfig6"
	}
	if _, err := m.runCmd(ctx, bin, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", key, val); err != nil {
		return fmt.Errorf("%s %s: %w", bin, key, err)
	}
	return nil
}

func (m *Manager) notifyKIOReload(ctx context.Context) {
	if m.runCmd == nil {
		return
	}
	_, _ = m.runCmd(ctx, "dbus-send", "--type=signal", "/KIO/Scheduler", "org.kde.KIO.Scheduler.reparseSlaveConfiguration", "string:")
}

func splitCSVHosts(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func quoteGVariantString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('\'')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		default:
			b.WriteByte(s[i])
		}
	}
	b.WriteByte('\'')
	return b.String()
}

func formatGVariantStringArray(items []string) string {
	if len(items) == 0 {
		return "@as []"
	}
	var b strings.Builder
	b.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(quoteGVariantString(item))
	}
	b.WriteByte(']')
	return b.String()
}

func parseGVariantStringArray(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "@as []" || s == "[]" {
		return nil
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	var out []string
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == ',') {
			i++
		}
		if i >= len(s) {
			break
		}
		quote := s[i]
		if quote != '\'' && quote != '"' {
			start := i
			for i < len(s) && s[i] != ',' {
				i++
			}
			if tok := strings.TrimSpace(s[start:i]); tok != "" {
				out = append(out, tok)
			}
			continue
		}
		i++
		var item strings.Builder
		for i < len(s) {
			ch := s[i]
			if ch == '\\' && i+1 < len(s) {
				i++
				item.WriteByte(s[i])
				i++
				continue
			}
			if ch == quote {
				i++
				break
			}
			item.WriteByte(ch)
			i++
		}
		if val := item.String(); val != "" {
			out = append(out, val)
		}
	}
	return out
}

func mergeHosts(groups ...[]string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, g := range groups {
		for _, h := range g {
			h = strings.TrimSpace(h)
			if h == "" {
				continue
			}
			if _, ok := seen[h]; ok {
				continue
			}
			seen[h] = struct{}{}
			out = append(out, h)
		}
	}
	return out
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
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
