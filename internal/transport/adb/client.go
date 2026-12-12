// Package adb implements a pure-Go ADB smart-socket client speaking TCP to the ADB server.
package adb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tetherx/tetherx/internal/transport"
)

const (
	// DefaultAddr is the standard ADB server smart-socket TCP address.
	DefaultAddr = "127.0.0.1:5037"

	defaultDialTimeout  = 2 * time.Second
	initialBackoff      = 250 * time.Millisecond
	maxBackoff          = 2 * time.Second
	maxShellOutputBytes = 64 * 1024
)

var _ transport.Watcher = (*Client)(nil)

// Client communicates with an ADB server using the smart-socket protocol.
type Client struct {
	addr          string
	dialTimeout   time.Duration
	startServerFn func(context.Context) error
}

// NewClient returns an ADB smart-socket client targeting addr, defaulting to DefaultAddr.
func NewClient(addr string) *Client {
	if strings.TrimSpace(addr) == "" {
		addr = DefaultAddr
	}
	return &Client{
		addr:          addr,
		dialTimeout:   defaultDialTimeout,
		startServerFn: runADBStartServer,
	}
}

// Events implements transport.Watcher by delegating to TrackDevices.
func (c *Client) Events(ctx context.Context) (<-chan []transport.DeviceEvent, error) {
	return c.TrackDevices(ctx)
}

// TrackDevices opens a host:track-devices stream and emits device state snapshots.
// On transient EOF or connection drops, it reconnects with 250ms->2s exponential backoff until ctx is canceled.
func (c *Client) TrackDevices(ctx context.Context) (<-chan []transport.DeviceEvent, error) {
	conn, err := c.openTrackConn(ctx)
	if err != nil {
		return nil, err
	}

	ch := make(chan []transport.DeviceEvent, 8)
	go func() {
		defer close(ch)
		c.trackLoop(ctx, conn, ch)
	}()
	return ch, nil
}

// OpenAbstractSocket connects to an abstract Unix domain socket on the target device via ADB.
func (c *Client) OpenAbstractSocket(ctx context.Context, serial, name string) (transport.Link, error) {
	if err := validateToken("serial", serial); err != nil {
		return nil, err
	}
	if err := validateToken("socket name", name); err != nil {
		return nil, err
	}

	conn, err := c.dialAndTransport(ctx, serial)
	if err != nil {
		return nil, err
	}

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	if err := sendCmd(conn, "localabstract:"+name); err != nil {
		stop()
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	if !stop() {
		_ = conn.Close()
		return nil, ctx.Err()
	}

	return &adbLink{
		Conn:   conn,
		serial: serial,
	}, nil
}

// WakeActivity starts an Android component on the target device using "am start -n" with auto_start enabled.
func (c *Client) WakeActivity(ctx context.Context, serial, component string) error {
	if err := validateToken("serial", serial); err != nil {
		return err
	}
	if err := validateComponent(component); err != nil {
		return err
	}

	conn, err := c.dialAndTransport(ctx, serial)
	if err != nil {
		return err
	}
	defer conn.Close()

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if err := sendCmd(conn, "shell:am start -n "+component+" --ez auto_start true"); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}

	out, err := io.ReadAll(io.LimitReader(conn, maxShellOutputBytes))
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil {
		return fmt.Errorf("read am start output: %w", err)
	}
	if strings.Contains(string(out), "Error:") {
		return fmt.Errorf("am start %s failed: %s", component, strings.TrimSpace(string(out)))
	}
	return nil
}

func (c *Client) openTrackConn(ctx context.Context) (net.Conn, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	if err := sendCmd(conn, "host:track-devices"); err != nil {
		stop()
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	if !stop() {
		_ = conn.Close()
		return nil, ctx.Err()
	}
	return conn, nil
}

func (c *Client) trackLoop(ctx context.Context, conn net.Conn, ch chan<- []transport.DeviceEvent) {
	backoff := initialBackoff
	for {
		if conn == nil {
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = nextBackoff(backoff)

			var err error
			conn, err = c.openTrackConn(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				continue
			}
		}

		if readTrackStream(ctx, conn, ch) {
			backoff = initialBackoff
		}
		conn = nil
		if ctx.Err() != nil {
			return
		}
	}
}

func readTrackStream(ctx context.Context, conn net.Conn, ch chan<- []transport.DeviceEvent) bool {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	readAny := false
	for {
		payload, err := readHexFrame(conn)
		if err != nil {
			return readAny
		}
		readAny = true
		events := parseDeviceList(string(payload))
		select {
		case ch <- events:
		case <-ctx.Done():
			return readAny
		}
	}
}

func (c *Client) dialAndTransport(ctx context.Context, serial string) (net.Conn, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	if err := sendCmd(conn, "host:transport:"+serial); err != nil {
		stop()
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	if !stop() {
		_ = conn.Close()
		return nil, ctx.Err()
	}
	return conn, nil
}

func tuneADBConn(conn net.Conn) {
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetReadBuffer(1 << 20)
		_ = tc.SetWriteBuffer(1 << 20)
		transport.LimitUnsent(tc, 128<<10) // keep the session's fair scheduler in charge
	}
}

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: c.dialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", c.addr)
	if err == nil {
		tuneADBConn(conn)
		return conn, nil
	}
	if !errors.Is(err, syscall.ECONNREFUSED) || c.startServerFn == nil {
		return nil, err
	}
	if startErr := c.startServerFn(ctx); startErr != nil {
		return nil, fmt.Errorf("adb connect %s (%v) and start-server failed: %w", c.addr, err, startErr)
	}
	conn, err = dialer.DialContext(ctx, "tcp", c.addr)
	if err == nil {
		tuneADBConn(conn)
	}
	return conn, err
}

func runADBStartServer(ctx context.Context) error {
	out, err := exec.CommandContext(ctx, "adb", "start-server").CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

func sendCmd(conn net.Conn, cmd string) error {
	if len(cmd) > 0xffff {
		return fmt.Errorf("adb command too long: %d bytes", len(cmd))
	}
	wire := fmt.Sprintf("%04x%s", len(cmd), cmd)
	if _, err := io.WriteString(conn, wire); err != nil {
		return fmt.Errorf("write adb command %q: %w", cmd, err)
	}

	var status [4]byte
	if _, err := io.ReadFull(conn, status[:]); err != nil {
		return fmt.Errorf("read adb status for %q: %w", cmd, err)
	}
	switch string(status[:]) {
	case "OKAY":
		return nil
	case "FAIL":
		msg, err := readHexFrame(conn)
		if err != nil {
			return fmt.Errorf("adb %q failed (and reading error message failed: %w)", cmd, err)
		}
		return fmt.Errorf("adb %q failed: %s", cmd, string(msg))
	default:
		return fmt.Errorf("adb %q: unexpected status %q", cmd, string(status[:]))
	}
}

func readHexFrame(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n, err := strconv.ParseUint(string(hdr[:]), 16, 16)
	if err != nil {
		return nil, fmt.Errorf("invalid adb hex length %q: %w", string(hdr[:]), err)
	}
	if n == 0 {
		return nil, nil
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func parseDeviceList(raw string) []transport.DeviceEvent {
	lines := strings.Split(raw, "\n")
	events := make([]transport.DeviceEvent, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		events = append(events, transport.DeviceEvent{
			Serial: fields[0],
			State:  fields[1],
			Kind:   transport.KindADB,
		})
	}
	return events
}

func nextBackoff(current time.Duration) time.Duration {
	next := current * 2
	if next > maxBackoff {
		return maxBackoff
	}
	return next
}

func validateToken(field, val string) error {
	if val == "" || strings.ContainsAny(val, "\r\n") {
		return fmt.Errorf("invalid adb %s %q", field, val)
	}
	return nil
}

func validateComponent(component string) error {
	if component == "" || strings.ContainsAny(component, " \t\r\n;|&$`\"'\\") {
		return fmt.Errorf("invalid android component %q", component)
	}
	return nil
}

type adbLink struct {
	net.Conn
	serial string
}

func (l *adbLink) Kind() transport.Kind { return transport.KindADB }
func (l *adbLink) Serial() string       { return l.serial }
