package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func listenUnix(t *testing.T, path string) net.Listener {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return ln
}

func testEndpointOptions(dir string) endpointOptions {
	return endpointOptions{
		Getenv:       func(string) string { return "" },
		UserSocket:   filepath.Join(dir, "user.sock"),
		SystemSocket: filepath.Join(dir, "system.sock"),
		ConfigFiles:  []string{filepath.Join(dir, "system.toml")},
		DefaultWebUI: "127.0.0.1:1", // nothing listens on port 1
		DialTimeout:  200 * time.Millisecond,
	}
}

func TestResolveControlEndpointOrder(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	o := testEndpointOptions(dir)

	// Nothing up: every candidate is listed in the error.
	_, err := resolveControlEndpoint(ctx, o)
	var ue *daemonUnreachableError
	if !errors.As(err, &ue) || len(ue.Attempts) != 3 || !daemonAbsent(err) {
		t.Fatalf("want 3 failed attempts (user, system, default web API), got %v", err)
	}
	for _, want := range []string{"user socket", "system socket", "web API http://127.0.0.1:1 (default)", "not found"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error missing %q:\n%v", want, err)
		}
	}

	// Web API from the system config file.
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	if err := os.WriteFile(o.ConfigFiles[0], []byte("[control]\nwebui_addr = \""+addr+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ep, err := resolveControlEndpoint(ctx, o)
	if err != nil || ep.Network != "tcp" || ep.Address != addr || !strings.Contains(ep.Note, "system.toml") {
		t.Fatalf("want web API %s from config, got %+v err=%v", addr, ep, err)
	}

	// System socket beats the Web API.
	listenUnix(t, o.SystemSocket)
	if ep, err = resolveControlEndpoint(ctx, o); err != nil || ep.Address != o.SystemSocket {
		t.Fatalf("want system socket, got %+v err=%v", ep, err)
	}

	// User socket beats the system socket, unless --system.
	listenUnix(t, o.UserSocket)
	if ep, err = resolveControlEndpoint(ctx, o); err != nil || ep.Address != o.UserSocket {
		t.Fatalf("want user socket, got %+v err=%v", ep, err)
	}
	sys := o
	sys.System, sys.UserSocket = true, ""
	if ep, err = resolveControlEndpoint(ctx, sys); err != nil || ep.Address != o.SystemSocket {
		t.Fatalf("--system: want system socket, got %+v err=%v", ep, err)
	}

	// Env overrides the chain; flags override env. Explicit endpoints get no fallback.
	envSock := filepath.Join(dir, "env.sock")
	listenUnix(t, envSock)
	env := o
	env.Getenv = func(k string) string {
		return map[string]string{envControlSocket: envSock, envControlAPI: "http://" + addr + "/"}[k]
	}
	if ep, err = resolveControlEndpoint(ctx, env); err != nil || ep.Address != envSock {
		t.Fatalf("want $TETHERX_SOCKET, got %+v err=%v", ep, err)
	}
	env.Getenv = func(k string) string {
		return map[string]string{envControlAPI: "http://" + addr + "/"}[k]
	}
	if ep, err = resolveControlEndpoint(ctx, env); err != nil || ep.Network != "tcp" || ep.Address != addr {
		t.Fatalf("want $TETHERX_API, got %+v err=%v", ep, err)
	}
	flagged := env
	flagged.Socket = filepath.Join(dir, "missing.sock")
	if _, err = resolveControlEndpoint(ctx, flagged); !errors.As(err, &ue) || len(ue.Attempts) != 1 {
		t.Fatalf("explicit --socket must not fall back, got %v", err)
	}

	// Tunnel commands skip the Web API.
	unixOnly := o
	unixOnly.UserSocket, unixOnly.SystemSocket, unixOnly.UnixOnly = "", "", true
	if _, err = resolveControlEndpoint(ctx, unixOnly); err == nil || !strings.Contains(err.Error(), "Unix control socket") {
		t.Fatalf("unix-only resolution should fail without sockets, got %v", err)
	}
}

func TestResolveControlEndpointPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores socket permissions")
	}
	dir := t.TempDir()
	o := testEndpointOptions(dir)
	listenUnix(t, o.SystemSocket)
	if err := os.Chmod(o.SystemSocket, 0); err != nil {
		t.Fatal(err)
	}
	_, err := resolveControlEndpoint(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "permission denied") || !strings.Contains(err.Error(), "group") {
		t.Fatalf("want permission denied with group hint, got %v", err)
	}
	if daemonAbsent(err) {
		t.Fatal("a socket we may not open means a daemon is probably running; offline fallback must not trigger")
	}
}

func TestParseAPIAddr(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1:17420":        "127.0.0.1:17420",
		"http://localhost:9000/": "localhost:9000",
		"localhost":              "localhost:17420",
		"0.0.0.0:17420":          "127.0.0.1:17420",
		"[::]:17420":             "[::1]:17420",
	} {
		if got, err := parseAPIAddr(in); err != nil || got != want {
			t.Errorf("parseAPIAddr(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := parseAPIAddr("https://127.0.0.1:17420"); err == nil {
		t.Error("https must be rejected")
	}
}

// The CLI reaches the daemon over the Web API (no socket access) for reads and writes.
func TestCLIOverWebAPIFallback(t *testing.T) {
	var gotPath, gotOrigin string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotOrigin = r.Method+" "+r.URL.Path, r.Header.Get("Origin")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"primary":"","mode":"forward","bonding":true,"sessions":[],"warnings":[]}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	o := testEndpointOptions(dir)
	o.DefaultWebUI = strings.TrimPrefix(srv.URL, "http://")
	old := defaultEndpointOptionsFn
	defaultEndpointOptionsFn = func(bool) endpointOptions { return o }
	defer func() { defaultEndpointOptionsFn = old }()

	var out, errOut bytes.Buffer
	if err := run(context.Background(), []string{"bond", "on"}, &out, &errOut); err != nil {
		t.Fatalf("bond on over web API: %v", err)
	}
	if gotPath != "POST /api/bonding" || gotOrigin != "" || !strings.Contains(out.String(), "SPREAD") {
		t.Fatalf("path=%q origin=%q out=%s", gotPath, gotOrigin, out.String())
	}
	out.Reset()
	if err := run(context.Background(), []string{"status"}, &out, &errOut); err != nil {
		t.Fatalf("status over web API: %v", err)
	}
	if !strings.Contains(out.String(), "via web API "+srv.URL) {
		t.Fatalf("status should name the endpoint:\n%s", out.String())
	}
}

func TestStatusFormatGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "status.json"))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := formatStatus(&buf, raw, "system socket /run/tetherx/tetherx.sock"); err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "status.golden")
	if *updateGolden {
		_ = os.WriteFile(golden, buf.Bytes(), 0o644)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if buf.String() != string(want) {
		t.Fatalf("status output mismatch (run with -update-golden):\n--- got\n%s\n--- want\n%s", buf.String(), want)
	}
	if !needsRateResample([]byte(`{"version":"1.2.0","sessions":[{"serial":"A","connected":true}]}`)) {
		t.Fatal("connected phone without a rate on a new daemon should trigger a resample")
	}
	if needsRateResample([]byte(`{"sessions":[{"serial":"A","connected":true}]}`)) {
		t.Fatal("old daemons (no version) never report rates; do not resample")
	}
}

var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/*.golden")
