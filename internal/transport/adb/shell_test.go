package adb

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// shellServer is a fake adb server: features answers host-serial:<serial>:features
// ("" = FAIL, like an old server), shell handles the service sent after
// host:transport:<serial>.
func shellServer(t *testing.T, features string, shell func(t *testing.T, sub string, c net.Conn)) *Client {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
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
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				cmd, err := readADBCmd(c)
				if err != nil {
					return
				}
				switch cmd {
				case "host-serial:R5CX:features":
					if features == "" {
						_, _ = io.WriteString(c, "FAIL")
						_ = writeADBPayload(c, "unknown host service")
						return
					}
					_, _ = io.WriteString(c, "OKAY")
					_ = writeADBPayload(c, features)
				case "host:transport:R5CX":
					_, _ = io.WriteString(c, "OKAY")
					sub, err := readADBCmd(c)
					if err != nil {
						return
					}
					shell(t, sub, c)
				default:
					t.Errorf("unexpected adb request %q", cmd)
				}
			}(c)
		}
	}()
	return NewClient(ln.Addr().String())
}

func v2pkt(id byte, data string) []byte {
	b := make([]byte, 5, 5+len(data))
	b[0] = id
	binary.LittleEndian.PutUint32(b[1:], uint32(len(data)))
	return append(b, data...)
}

func TestShellV2ReportsExitStatus(t *testing.T) {
	exit := byte(0)
	c := shellServer(t, "cmd,shell_v2,stat_v2", func(t *testing.T, sub string, conn net.Conn) {
		if sub != "shell,v2,raw:svc usb setFunctions rndis" {
			t.Errorf("service %q, want shell,v2,raw:...", sub)
			return
		}
		_, _ = io.WriteString(conn, "OKAY")
		var closeStdin [5]byte // the client has no stdin to give: it must close it
		if _, err := io.ReadFull(conn, closeStdin[:]); err != nil || closeStdin != [5]byte{shellIDCloseStdin} {
			t.Errorf("want close-stdin packet, got %v %v", closeStdin, err)
		}
		_, _ = conn.Write(v2pkt(shellIDStdout, "ok\n"))
		_, _ = conn.Write(v2pkt(shellIDStderr, "warn\n"))
		_, _ = conn.Write(v2pkt(shellIDExit, string([]byte{exit})))
	})
	ctx := context.Background()
	out, err := c.Shell(ctx, "R5CX", "svc usb setFunctions rndis")
	if err != nil || out != "ok\nwarn\n" {
		t.Fatalf("Shell = %q, %v", out, err)
	}
	exit = 7
	out, err = c.Shell(ctx, "R5CX", "svc usb setFunctions rndis")
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Status != 7 || out != "ok\nwarn\n" {
		t.Fatalf("want exit status 7, got %q %v", out, err)
	}
}

// adb dropping mid-command (USB re-enumeration) is not a success.
func TestShellV2NoExitPacketIsError(t *testing.T) {
	c := shellServer(t, "shell_v2", func(t *testing.T, sub string, conn net.Conn) {
		_, _ = io.WriteString(conn, "OKAY")
		_, _ = conn.Write(v2pkt(shellIDStdout, "partial"))
	})
	out, err := c.Shell(context.Background(), "R5CX", "svc usb setFunctions mtp")
	var ee *ExitError
	if err == nil || errors.As(err, &ee) || out != "partial" {
		t.Fatalf("want transport error, got %q %v", out, err)
	}
}

func TestShellLegacyParsesExitMarker(t *testing.T) {
	for _, tc := range []struct {
		name, features, reply, want string
		status                      int // -1 = no exit status at all
	}{
		{"ok", "cmd,stat_v2", "mtp,adb\r\n__TX_EXIT:0\r\n", "mtp,adb\r\n", 0},
		{"fail", "cmd", "Error: nope\n__TX_EXIT:255\n", "Error: nope\n", 255},
		{"old server", "", "x\n__TX_EXIT:0\n", "x\n", 0},
		{"cut", "cmd", "half", "half", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := shellServer(t, tc.features, func(t *testing.T, sub string, conn net.Conn) {
				if sub != "shell:svc usb getFunctions; echo __TX_EXIT:$?" {
					t.Errorf("service %q", sub)
				}
				_, _ = io.WriteString(conn, "OKAY"+tc.reply)
			})
			out, err := c.Shell(context.Background(), "R5CX", "svc usb getFunctions")
			if out != tc.want {
				t.Errorf("out %q want %q", out, tc.want)
			}
			var ee *ExitError
			switch {
			case tc.status == 0 && err != nil:
				t.Errorf("want success, got %v", err)
			case tc.status > 0 && (!errors.As(err, &ee) || ee.Status != tc.status):
				t.Errorf("want exit status %d, got %v", tc.status, err)
			case tc.status < 0 && (err == nil || errors.As(err, &ee) || !strings.Contains(err.Error(), "exit status")):
				t.Errorf("want missing-exit-status error, got %v", err)
			}
		})
	}
}
