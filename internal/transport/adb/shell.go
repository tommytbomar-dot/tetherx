package adb

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Shell protocol v2 packet ids (adb's shell_protocol.h).
const (
	shellIDStdout     = 1
	shellIDStderr     = 2
	shellIDExit       = 3
	shellIDCloseStdin = 4

	maxShellPacket = 1 << 20
	exitMarker     = "__TX_EXIT:"
)

// ExitError reports a shell command that ran and exited non-zero.
type ExitError struct {
	Cmd    string
	Status int
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("adb shell %q: exit status %d", e.Cmd, e.Status)
}

// ExitStatus lets callers tell "the command said no" from "adb dropped".
func (e *ExitError) ExitStatus() int { return e.Status }

// errNoExit: the stream ended before the command's exit status arrived (the
// device disconnected mid-command, e.g. a USB re-enumeration).
var errNoExit = errors.New("shell ended without an exit status (adb dropped mid-command?)")

// Shell runs cmd on the device and returns its output (stdout and stderr
// merged, capped). It uses the shell v2 protocol when the device supports it,
// else the legacy "shell:" service with an appended exit-status marker. A
// non-zero exit is an *ExitError; a stream that ends without an exit status
// is an error too. The caller must pass a command free of untrusted input.
func (c *Client) Shell(ctx context.Context, serial, cmd string) (string, error) {
	if err := validateToken("serial", serial); err != nil {
		return "", err
	}
	if c.hasFeature(ctx, serial, "shell_v2") {
		return c.shellV2(ctx, serial, cmd)
	}
	return c.shellLegacy(ctx, serial, cmd)
}

// hasFeature asks the adb server for the device's feature list; any failure
// (old server, device gone) means "no".
func (c *Client) hasFeature(ctx context.Context, serial, feature string) bool {
	conn, err := c.dial(ctx)
	if err != nil {
		return false
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := sendCmd(conn, "host-serial:"+serial+":features"); err != nil {
		return false
	}
	list, err := readHexFrame(conn)
	if err != nil {
		return false
	}
	for _, f := range strings.Split(string(list), ",") {
		if strings.TrimSpace(f) == feature {
			return true
		}
	}
	return false
}

// openShell opens service on the device; the returned stop/close must be called.
func (c *Client) openShell(ctx context.Context, serial, service string) (io.ReadWriteCloser, func(), error) {
	conn, err := c.dialAndTransport(ctx, serial)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	done := func() { stop(); _ = conn.Close() }
	if err := sendCmd(conn, service); err != nil {
		done()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, nil, ctxErr
		}
		return nil, nil, err
	}
	return conn, done, nil
}

func (c *Client) shellV2(ctx context.Context, serial, cmd string) (string, error) {
	conn, done, err := c.openShell(ctx, serial, "shell,v2,raw:"+cmd)
	if err != nil {
		return "", err
	}
	defer done()
	// No stdin to give: close it so a command that reads stdin cannot hang.
	_, _ = conn.Write([]byte{shellIDCloseStdin, 0, 0, 0, 0})

	var out []byte
	var hdr [5]byte
	for {
		if _, err := io.ReadFull(conn, hdr[:]); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return string(out), ctxErr
			}
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return string(out), errNoExit
			}
			return string(out), fmt.Errorf("read shell output: %w", err)
		}
		n := binary.LittleEndian.Uint32(hdr[1:])
		if n > maxShellPacket {
			return string(out), fmt.Errorf("adb shell packet of %d bytes", n)
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(conn, data); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return string(out), ctxErr
			}
			return string(out), errNoExit
		}
		switch hdr[0] {
		case shellIDStdout, shellIDStderr:
			if room := maxShellOutputBytes - len(out); room > 0 {
				out = append(out, data[:min(len(data), room)]...)
			}
		case shellIDExit:
			if len(data) == 0 {
				return string(out), errNoExit
			}
			if data[0] != 0 {
				return string(out), &ExitError{Cmd: cmd, Status: int(data[0])}
			}
			return string(out), nil
		}
	}
}

func (c *Client) shellLegacy(ctx context.Context, serial, cmd string) (string, error) {
	conn, done, err := c.openShell(ctx, serial, "shell:"+cmd+"; echo "+exitMarker+"$?")
	if err != nil {
		return "", err
	}
	defer done()
	raw, err := io.ReadAll(io.LimitReader(conn, maxShellOutputBytes))
	if ctxErr := ctx.Err(); ctxErr != nil {
		return string(raw), ctxErr
	}
	out, status, ok := cutExitMarker(string(raw))
	if err != nil {
		return out, fmt.Errorf("read shell output: %w", err)
	}
	if !ok {
		return out, errNoExit
	}
	if status != 0 {
		return out, &ExitError{Cmd: cmd, Status: status}
	}
	return out, nil
}

// cutExitMarker strips the trailing "__TX_EXIT:<n>" line from legacy output.
func cutExitMarker(raw string) (string, int, bool) {
	i := strings.LastIndex(raw, exitMarker)
	if i < 0 || (i > 0 && raw[i-1] != '\n') {
		return raw, 0, false
	}
	status, err := strconv.Atoi(strings.TrimRight(raw[i+len(exitMarker):], "\r\n"))
	if err != nil {
		return raw, 0, false
	}
	return raw[:i], status, true
}
