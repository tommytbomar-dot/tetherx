package main

// Daemon endpoint resolution for CLI subcommands.
//
// Order: explicit --socket/--api flags, else TETHERX_SOCKET/TETHERX_API, else the
// user daemon socket, the system daemon socket, then the Web API at webui_addr
// from the system/user config (default 127.0.0.1:17420). The Web API needs no
// token: mutating endpoints only reject foreign browser Origins, and the CLI sends
// no Origin header, so nothing on the server side is relaxed.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/tetherx/tetherx/internal/config"
)

const (
	envControlSocket = "TETHERX_SOCKET"
	envControlAPI    = "TETHERX_API"
	defaultWebUIAddr = "127.0.0.1:17420"
)

// controlEndpoint is one place the daemon may be listening.
type controlEndpoint struct {
	Network string // "unix" or "tcp"
	Address string // socket path, or host:port of the Web API
	Source  string // e.g. "--socket", "user socket", "web API"
	Note    string // e.g. "from /etc/tetherx/config.toml"
}

func (e controlEndpoint) String() string {
	addr := e.Address
	if e.Network == "tcp" {
		addr = "http://" + addr
	}
	s := e.Source + " " + addr
	if e.Note != "" {
		s += " (" + e.Note + ")"
	}
	return s
}

type endpointOptions struct {
	Socket       string // --socket
	API          string // --api
	System       bool   // --system: skip the user socket
	UnixOnly     bool   // the command needs the Unix socket (tunnels)
	Getenv       func(string) string
	UserSocket   string
	SystemSocket string
	ConfigFiles  []string // configs whose [control] webui_addr is tried, in order
	DefaultWebUI string
	DialTimeout  time.Duration
}

func defaultEndpointOptions(system bool) endpointOptions {
	o := endpointOptions{
		System:       system,
		Getenv:       os.Getenv,
		SystemSocket: config.RuntimePaths(true).SocketFile,
		ConfigFiles:  []string{config.RuntimePaths(true).ConfigFile},
		DefaultWebUI: defaultWebUIAddr,
		DialTimeout:  500 * time.Millisecond,
	}
	if !system {
		user := config.RuntimePaths(false)
		o.UserSocket = user.SocketFile
		o.ConfigFiles = append(o.ConfigFiles, user.ConfigFile)
	}
	return o
}

// defaultEndpointOptionsFn is swapped in tests so they never reach a live daemon.
var defaultEndpointOptionsFn = defaultEndpointOptions

// controlCandidates lists the endpoints to try, in order.
func controlCandidates(o endpointOptions) ([]controlEndpoint, error) {
	getenv := o.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	var explicit []controlEndpoint
	addAPI := func(raw, source string) error {
		addr, err := parseAPIAddr(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", source, err)
		}
		explicit = append(explicit, controlEndpoint{Network: "tcp", Address: addr, Source: "web API", Note: source})
		return nil
	}
	if v := strings.TrimSpace(o.Socket); v != "" {
		explicit = append(explicit, controlEndpoint{Network: "unix", Address: v, Source: "socket", Note: "--socket"})
	}
	if v := strings.TrimSpace(o.API); v != "" {
		if err := addAPI(v, "--api"); err != nil {
			return nil, err
		}
	}
	if len(explicit) == 0 {
		if v := strings.TrimSpace(getenv(envControlSocket)); v != "" {
			explicit = append(explicit, controlEndpoint{Network: "unix", Address: v, Source: "socket", Note: "$" + envControlSocket})
		}
		if v := strings.TrimSpace(getenv(envControlAPI)); v != "" {
			if err := addAPI(v, "$"+envControlAPI); err != nil {
				return nil, err
			}
		}
	}
	if len(explicit) > 0 {
		return filterUnix(explicit, o.UnixOnly), nil
	}

	var out []controlEndpoint
	if !o.System && o.UserSocket != "" {
		out = append(out, controlEndpoint{Network: "unix", Address: o.UserSocket, Source: "user socket"})
	}
	if o.SystemSocket != "" && o.SystemSocket != o.UserSocket {
		out = append(out, controlEndpoint{Network: "unix", Address: o.SystemSocket, Source: "system socket"})
	}
	seen := map[string]bool{}
	for _, f := range o.ConfigFiles {
		cfg, err := config.Load(f)
		if err != nil {
			continue
		}
		addr := normalizeDialAddr(cfg.Control.WebUIAddr)
		if addr == "" || seen[addr] {
			continue
		}
		seen[addr] = true
		out = append(out, controlEndpoint{Network: "tcp", Address: addr, Source: "web API", Note: "from " + f})
	}
	if def := normalizeDialAddr(o.DefaultWebUI); def != "" && !seen[def] {
		out = append(out, controlEndpoint{Network: "tcp", Address: def, Source: "web API", Note: "default"})
	}
	return filterUnix(out, o.UnixOnly), nil
}

func filterUnix(eps []controlEndpoint, unixOnly bool) []controlEndpoint {
	if !unixOnly {
		return eps
	}
	var out []controlEndpoint
	for _, e := range eps {
		if e.Network == "unix" {
			out = append(out, e)
		}
	}
	return out
}

// parseAPIAddr accepts "host:port", "host" or "http://host:port[/]".
func parseAPIAddr(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", err
		}
		if u.Scheme != "http" {
			return "", fmt.Errorf("unsupported scheme %q (the daemon Web API is plain http on loopback)", u.Scheme)
		}
		raw = u.Host
	}
	raw = strings.TrimSuffix(raw, "/")
	if raw == "" {
		return "", errors.New("empty address")
	}
	if _, _, err := net.SplitHostPort(raw); err != nil {
		raw = net.JoinHostPort(strings.Trim(raw, "[]"), "17420")
	}
	return normalizeDialAddr(raw), nil
}

// normalizeDialAddr maps wildcard listen addresses to loopback so they can be dialed.
func normalizeDialAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" || port == "0" {
		return ""
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return net.JoinHostPort(host, port)
}

type endpointAttempt struct {
	Endpoint controlEndpoint
	Err      error
}

// daemonUnreachableError lists every endpoint tried and why it failed.
type daemonUnreachableError struct {
	Attempts []endpointAttempt
	UnixOnly bool
}

func (e *daemonUnreachableError) Error() string {
	var b strings.Builder
	if len(e.Attempts) == 0 {
		b.WriteString("cannot reach the TetherX daemon: no control endpoint to try")
		if e.UnixOnly {
			b.WriteString(" (this command needs the Unix control socket; --api/TETHERX_API cannot carry it)")
		}
		return b.String()
	}
	b.WriteString("cannot reach the TetherX daemon; tried:")
	for _, a := range e.Attempts {
		fmt.Fprintf(&b, "\n  - %s: %s", a.Endpoint, describeDialErr(a.Endpoint, a.Err))
	}
	if e.UnixOnly {
		b.WriteString("\nThis command needs the Unix control socket (the Web API cannot carry tunnels).")
	}
	b.WriteString("\nStart the daemon (sudo systemctl start tetherx, or: tetherx open), or point the CLI at it with --socket/--api or " + envControlSocket + "/" + envControlAPI + ".")
	return b.String()
}

// permissionDenied reports whether a socket exists that this user may not open,
// i.e. a daemon is probably running and offline fallbacks would write the wrong state.
func (e *daemonUnreachableError) permissionDenied() bool {
	for _, a := range e.Attempts {
		if isPermissionErr(a.Err) {
			return true
		}
	}
	return false
}

func isPermissionErr(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)
}

func describeDialErr(ep controlEndpoint, err error) string {
	switch {
	case err == nil:
		return "ok"
	case isPermissionErr(err):
		msg := "permission denied"
		if ep.Network == "unix" {
			if hint := socketGroupHint(ep.Address); hint != "" {
				msg += " (" + hint + ")"
			}
		}
		return msg
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOENT):
		return "not found (no daemon listening here)"
	case errors.Is(err, syscall.ECONNREFUSED):
		if ep.Network == "unix" {
			return "connection refused (stale socket, daemon not running)"
		}
		return "connection refused (nothing listening)"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timed out"
	}
	return err.Error()
}

// resolveControlEndpoint returns the first endpoint that accepts a connection.
func resolveControlEndpoint(ctx context.Context, o endpointOptions) (controlEndpoint, error) {
	cands, err := controlCandidates(o)
	if err != nil {
		return controlEndpoint{}, err
	}
	timeout := o.DialTimeout
	if timeout <= 0 {
		timeout = 500 * time.Millisecond
	}
	var attempts []endpointAttempt
	for _, ep := range cands {
		d := net.Dialer{Timeout: timeout}
		conn, err := d.DialContext(ctx, ep.Network, ep.Address)
		if err == nil {
			_ = conn.Close()
			return ep, nil
		}
		attempts = append(attempts, endpointAttempt{Endpoint: ep, Err: err})
		if ctx.Err() != nil {
			break
		}
	}
	return controlEndpoint{}, &daemonUnreachableError{Attempts: attempts, UnixOnly: o.UnixOnly}
}

// daemonAbsent reports whether no daemon could be reached and none appears to be
// running behind a socket this user cannot open, so offline fallbacks are safe.
func daemonAbsent(err error) bool {
	var u *daemonUnreachableError
	return errors.As(err, &u) && !u.permissionDenied()
}

// clientFlags are the endpoint flags shared by every daemon-talking subcommand.
type clientFlags struct {
	system *bool
	socket *string
	api    *string
}

func addClientFlags(fs *flag.FlagSet) *clientFlags {
	return &clientFlags{
		system: fs.Bool("system", false, "Target the system daemon (/run/tetherx/tetherx.sock, then its Web API)"),
		socket: fs.String("socket", "", "Control Unix socket path (env "+envControlSocket+")"),
		api:    fs.String("api", "", "Daemon Web API address, e.g. 127.0.0.1:17420 (env "+envControlAPI+")"),
	}
}

func (f *clientFlags) options() endpointOptions {
	o := defaultEndpointOptionsFn(*f.system)
	o.Socket, o.API = *f.socket, *f.api
	return o
}

func (f *clientFlags) connect(ctx context.Context) (*daemonClient, error) {
	ep, err := resolveControlEndpoint(ctx, f.options())
	if err != nil {
		return nil, err
	}
	return newDaemonClient(ep), nil
}

// daemonClient speaks the daemon's HTTP API over the resolved endpoint.
type daemonClient struct {
	ep   controlEndpoint
	http *http.Client
}

func newDaemonClient(ep controlEndpoint) *daemonClient {
	return &daemonClient{ep: ep, http: &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, ep.Network, ep.Address)
			},
		},
	}}
}

func (c *daemonClient) baseURL() string {
	if c.ep.Network == "tcp" {
		return "http://" + c.ep.Address
	}
	return "http://tetherx"
}

func (c *daemonClient) close() { c.http.CloseIdleConnections() }

// raw performs one request and returns the response body (errors for HTTP >= 400).
func (c *daemonClient) raw(ctx context.Context, method, path string, reqBody any) ([]byte, error) {
	var body io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL()+path, body)
	if err != nil {
		return nil, err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("talk to daemon via %s: %w", c.ep, err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(out, &e) == nil && e.Error != "" {
			return nil, errors.New(e.Error)
		}
		return nil, fmt.Errorf("daemon (%s) returned HTTP %d: %s", c.ep, resp.StatusCode, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func (c *daemonClient) doJSON(ctx context.Context, method, path string, reqBody, out any) error {
	raw, err := c.raw(ctx, method, path, reqBody)
	if err != nil {
		return err
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}
