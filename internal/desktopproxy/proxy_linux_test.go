//go:build linux

package desktopproxy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeGSettings struct {
	writable string
	failKey  string
	failOnce bool
	values   map[string]string
	setCalls []string
}

func newFakeGSettings(initial map[string]string) *fakeGSettings {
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
	for k, v := range initial {
		vals[k] = v
	}
	return &fakeGSettings{
		writable: "true",
		values:   vals,
	}
}

func (f *fakeGSettings) run(_ context.Context, name string, args ...string) (string, error) {
	if name != "gsettings" || len(args) < 3 {
		return "", fmt.Errorf("unexpected cmd: %s %v", name, args)
	}
	op := args[0]
	fullKey := args[1] + " " + args[2]
	switch op {
	case "writable":
		if f.writable == "" {
			return "", errors.New("schema missing")
		}
		return f.writable + "\n", nil
	case "get":
		v, ok := f.values[fullKey]
		if !ok {
			return "", fmt.Errorf("missing key %s", fullKey)
		}
		return v + "\n", nil
	case "set":
		if len(args) != 4 {
			return "", fmt.Errorf("unexpected set args: %v", args)
		}
		f.setCalls = append(f.setCalls, fullKey+"="+args[3])
		if f.failKey == fullKey {
			if f.failOnce {
				f.failKey = ""
			}
			return "", errors.New("injected gsettings set failure")
		}
		f.values[fullKey] = args[3]
		return "", nil
	default:
		return "", fmt.Errorf("unsupported op %q", op)
	}
}

func TestDesktopProxyLifecycleAndCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "proxystate.json")

	fg := newFakeGSettings(map[string]string{
		"org.gnome.system.proxy mode":         "'manual'",
		"org.gnome.system.proxy ignore-hosts": "['localhost', 'corp.internal']",
		"org.gnome.system.proxy.http host":    "'proxy.corp'",
		"org.gnome.system.proxy.http port":    "3128",
	})
	mgr := New(statePath, fg.run)
	avail, active, _ := mgr.Status()
	if !avail || active {
		t.Fatalf("unexpected initial status: avail=%v active=%v", avail, active)
	}

	// Enable sets manual proxy, merges ignore-hosts without clobbering corp.internal, and writes snapshot.
	if err := mgr.Enable("127.0.0.1", 8080, "127.0.0.1", 1080, nil); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}
	if !mgr.Active() {
		t.Fatal("expected Active() == true after Enable")
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("expected proxystate.json on disk: %v", err)
	}
	if fg.values["org.gnome.system.proxy mode"] != "'manual'" {
		t.Fatalf("expected mode 'manual', got %s", fg.values["org.gnome.system.proxy mode"])
	}
	if fg.values["org.gnome.system.proxy.http host"] != "'127.0.0.1'" || fg.values["org.gnome.system.proxy.http port"] != "8080" {
		t.Fatalf("unexpected http proxy values: %s:%s", fg.values["org.gnome.system.proxy.http host"], fg.values["org.gnome.system.proxy.http port"])
	}
	if fg.values["org.gnome.system.proxy.https host"] != "'127.0.0.1'" || fg.values["org.gnome.system.proxy.https port"] != "8080" {
		t.Fatalf("unexpected https proxy values: %s:%s", fg.values["org.gnome.system.proxy.https host"], fg.values["org.gnome.system.proxy.https port"])
	}
	if fg.values["org.gnome.system.proxy.socks host"] != "'127.0.0.1'" || fg.values["org.gnome.system.proxy.socks port"] != "1080" {
		t.Fatalf("unexpected socks proxy values: %s:%s", fg.values["org.gnome.system.proxy.socks host"], fg.values["org.gnome.system.proxy.socks port"])
	}
	ign := fg.values["org.gnome.system.proxy ignore-hosts"]
	if !strings.Contains(ign, "'corp.internal'") || !strings.Contains(ign, "'10.214.0.0/24'") || !strings.Contains(ign, "'fd7e:7e40::/64'") {
		t.Fatalf("expected merged ignore-hosts preserving corp.internal + tetherx subnets, got %s", ign)
	}

	// Idempotent Enable makes zero additional gsettings set calls.
	prevCalls := len(fg.setCalls)
	if err := mgr.Enable("127.0.0.1", 8080, "127.0.0.1", 1080, nil); err != nil {
		t.Fatalf("idempotent Enable failed: %v", err)
	}
	if len(fg.setCalls) != prevCalls {
		t.Fatalf("expected idempotent Enable to make 0 set calls, got %d", len(fg.setCalls)-prevCalls)
	}

	// Simulate crash and recovery by creating a fresh Manager on the same statePath.
	mgr2 := New(statePath, fg.run)
	recovered, err := mgr2.RecoverIfStale()
	if err != nil || !recovered {
		t.Fatalf("RecoverIfStale failed: recovered=%v err=%v", recovered, err)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("expected proxystate.json removed after recovery, stat err=%v", err)
	}
	if fg.values["org.gnome.system.proxy.http host"] != "'proxy.corp'" || fg.values["org.gnome.system.proxy.http port"] != "3128" {
		t.Fatalf("expected prior http proxy restored, got %s:%s", fg.values["org.gnome.system.proxy.http host"], fg.values["org.gnome.system.proxy.http port"])
	}
	if fg.values["org.gnome.system.proxy ignore-hosts"] != "['localhost', 'corp.internal']" {
		t.Fatalf("expected prior ignore-hosts restored, got %s", fg.values["org.gnome.system.proxy ignore-hosts"])
	}
	if fg.values["org.gnome.system.proxy mode"] != "'manual'" {
		t.Fatalf("expected prior mode restored, got %s", fg.values["org.gnome.system.proxy mode"])
	}

	// Second RecoverIfStale is a clean no-op.
	recovered2, err := mgr2.RecoverIfStale()
	if err != nil || recovered2 {
		t.Fatalf("expected (false, nil) when no snapshot exists, got (%v, %v)", recovered2, err)
	}
}

func TestDesktopProxyEmptyArrayAndDisable(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "proxystate.json")

	fg := newFakeGSettings(map[string]string{
		"org.gnome.system.proxy ignore-hosts": "@as []",
	})
	mgr := New(statePath, fg.run)
	if err := mgr.Enable("", 8080, "", 1080, nil); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}
	if fg.values["org.gnome.system.proxy.http host"] != "'127.0.0.1'" {
		t.Fatalf("expected empty host to default to 127.0.0.1, got %s", fg.values["org.gnome.system.proxy.http host"])
	}
	if err := mgr.Disable(); err != nil {
		t.Fatalf("Disable failed: %v", err)
	}
	if mgr.Active() {
		t.Fatal("expected Active() == false after Disable")
	}
	if fg.values["org.gnome.system.proxy ignore-hosts"] != "@as []" {
		t.Fatalf("expected exact @as [] restored, got %s", fg.values["org.gnome.system.proxy ignore-hosts"])
	}
	if fg.values["org.gnome.system.proxy mode"] != "'none'" {
		t.Fatalf("expected 'none' mode restored, got %s", fg.values["org.gnome.system.proxy mode"])
	}
}

func TestDesktopProxyUnavailableNoOpAndRollback(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "proxystate.json")

	// Missing / non-writable schema -> Available() == false and Enable/Disable/Recover no-op cleanly.
	unavail := &fakeGSettings{writable: "false", values: map[string]string{}}
	mgrUnavail := New(statePath, unavail.run)
	avail, active, reason := mgrUnavail.Status()
	if avail || active || reason == "" {
		t.Fatalf("expected unavailable status with reason, got avail=%v active=%v reason=%q", avail, active, reason)
	}
	if err := mgrUnavail.Enable("127.0.0.1", 8080, "127.0.0.1", 1080, nil); err != nil {
		t.Fatalf("expected unavailable Enable to no-op, got %v", err)
	}
	if err := mgrUnavail.Disable(); err != nil {
		t.Fatalf("expected unavailable Disable to no-op, got %v", err)
	}
	if did, err := mgrUnavail.RecoverIfStale(); err != nil || did {
		t.Fatalf("expected unavailable RecoverIfStale to return (false, nil), got (%v, %v)", did, err)
	}

	// Failure mid-Enable rolls back to prior settings and removes snapshot when restore succeeds.
	fg := newFakeGSettings(nil)
	fg.failKey = "org.gnome.system.proxy.socks host"
	fg.failOnce = true
	mgr := New(statePath, fg.run)
	if err := mgr.Enable("127.0.0.1", 8080, "127.0.0.1", 1080, nil); err == nil {
		t.Fatal("expected Enable to fail when gsettings set fails")
	}
	if mgr.Active() {
		t.Fatal("expected Active() == false after rollback")
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("expected proxystate.json cleaned up on rollback, err=%v", err)
	}
	if fg.values["org.gnome.system.proxy.http host"] != "''" || fg.values["org.gnome.system.proxy mode"] != "'none'" {
		t.Fatalf("expected rolled back values, got http=%s mode=%s", fg.values["org.gnome.system.proxy.http host"], fg.values["org.gnome.system.proxy mode"])
	}

	// Persistent restore failure preserves proxystate.json so recovery can be retried.
	fg2 := newFakeGSettings(nil)
	mgr2 := New(statePath, fg2.run)
	if err := mgr2.Enable("127.0.0.1", 8080, "127.0.0.1", 1080, nil); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}
	fg2.failKey = "org.gnome.system.proxy.socks host"
	if err := mgr2.Disable(); err == nil {
		t.Fatal("expected Disable error when gsettings restore fails")
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("expected proxystate.json preserved when restore fails: %v", err)
	}
	fg2.failKey = ""
	if did, err := mgr2.RecoverIfStale(); err != nil || !did {
		t.Fatalf("expected retry RecoverIfStale to succeed: did=%v err=%v", did, err)
	}
}

type fakeKDEConfig struct {
	values     map[string]string
	writeCalls []string
}

func newFakeKDEConfig(initial map[string]string) *fakeKDEConfig {
	vals := map[string]string{
		"ProxyType":  "0",
		"httpProxy":  "",
		"httpsProxy": "",
		"socksProxy": "",
		"NoProxyFor": "localhost,127.0.0.1",
	}
	for k, v := range initial {
		vals[k] = v
	}
	return &fakeKDEConfig{values: vals}
}

func (f *fakeKDEConfig) run(_ context.Context, name string, args ...string) (string, error) {
	switch name {
	case "kreadconfig6":
		key := ""
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--key" {
				key = args[i+1]
			}
		}
		return f.values[key] + "\n", nil
	case "kwriteconfig6":
		key := ""
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--key" {
				key = args[i+1]
			}
		}
		val := args[len(args)-1]
		f.values[key] = val
		f.writeCalls = append(f.writeCalls, key+"="+val)
		return "", nil
	case "dbus-send":
		return "", nil
	default:
		return "", fmt.Errorf("unexpected cmd %s", name)
	}
}

func TestDesktopProxyKDEPlasmaLifecycle(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "proxystate.json")

	fk := newFakeKDEConfig(map[string]string{
		"ProxyType":  "1",
		"httpProxy":  "http://corp.proxy 3128",
		"NoProxyFor": "localhost,corp.local",
	})
	mgr := New(statePath, fk.run)
	avail, active, reason := mgr.Status()
	if !avail || active || !strings.Contains(reason, "KDE") {
		t.Fatalf("expected KDE proxy ready, got avail=%v active=%v reason=%q", avail, active, reason)
	}

	if err := mgr.Enable("127.0.0.1", 8080, "127.0.0.1", 1080, nil); err != nil {
		t.Fatalf("KDE Enable failed: %v", err)
	}
	if !mgr.Active() {
		t.Fatal("expected Active() == true after KDE Enable")
	}
	if fk.values["ProxyType"] != "1" {
		t.Fatalf("expected ProxyType=1, got %q", fk.values["ProxyType"])
	}
	if fk.values["httpProxy"] != "http://127.0.0.1 8080" || fk.values["httpsProxy"] != "http://127.0.0.1 8080" {
		t.Fatalf("unexpected KDE HTTP/HTTPS proxy: %q / %q", fk.values["httpProxy"], fk.values["httpsProxy"])
	}
	if fk.values["socksProxy"] != "socks://127.0.0.1 1080" {
		t.Fatalf("unexpected KDE SOCKS proxy: %q", fk.values["socksProxy"])
	}
	if !strings.Contains(fk.values["NoProxyFor"], "corp.local") || !strings.Contains(fk.values["NoProxyFor"], "10.214.0.0/24") {
		t.Fatalf("expected merged KDE NoProxyFor, got %q", fk.values["NoProxyFor"])
	}

	prevWrites := len(fk.writeCalls)
	if err := mgr.Enable("127.0.0.1", 8080, "127.0.0.1", 1080, nil); err != nil {
		t.Fatalf("idempotent KDE Enable failed: %v", err)
	}
	if len(fk.writeCalls) != prevWrites {
		t.Fatalf("expected idempotent KDE Enable to make 0 write calls, got %d", len(fk.writeCalls)-prevWrites)
	}

	mgr2 := New(statePath, fk.run)
	recovered, err := mgr2.RecoverIfStale()
	if err != nil || !recovered {
		t.Fatalf("KDE RecoverIfStale failed: recovered=%v err=%v", recovered, err)
	}
	if fk.values["httpProxy"] != "http://corp.proxy 3128" || fk.values["NoProxyFor"] != "localhost,corp.local" || fk.values["ProxyType"] != "1" {
		t.Fatalf("expected prior KDE settings restored, got %+v", fk.values)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("expected proxystate.json removed after KDE recovery, err=%v", err)
	}
}
