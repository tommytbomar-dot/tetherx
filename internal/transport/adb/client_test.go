package adb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/transport"
)

// readADBCmd reads a 4-hex-digit length-prefixed ADB smart-socket command from r.
func readADBCmd(r io.Reader) (string, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return "", err
	}
	var n int
	if _, err := fmt.Sscanf(string(lenBuf[:]), "%04x", &n); err != nil {
		return "", fmt.Errorf("invalid adb hex length %q: %w", lenBuf[:], err)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

// writeADBPayload writes a 4-hex-digit length-prefixed ADB smart-socket payload to w.
func writeADBPayload(w io.Writer, payload string) error {
	_, err := fmt.Fprintf(w, "%04x%s", len(payload), payload)
	return err
}

func TestADBClientTrackOpenAndWake(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	errCh := make(chan error, 8)
	done := make(chan struct{})
	defer close(done)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				cmd, err := readADBCmd(c)
				if err != nil {
					errCh <- fmt.Errorf("read first cmd: %w", err)
					return
				}

				switch cmd {
				case "host:track-devices":
					if _, err := io.WriteString(c, "OKAY"); err != nil {
						errCh <- err
						return
					}
					if err := writeADBPayload(c, "TETHERX-TEST01\tdevice\n"); err != nil {
						errCh <- err
						return
					}
					<-done

				case "host:transport:TETHERX-TEST01":
					if _, err := io.WriteString(c, "OKAY"); err != nil {
						errCh <- err
						return
					}
					sub, err := readADBCmd(c)
					if err != nil {
						errCh <- fmt.Errorf("read second cmd: %w", err)
						return
					}
					switch sub {
					case "localabstract:tetherx":
						if _, err := io.WriteString(c, "OKAY"); err != nil {
							errCh <- err
							return
						}
						frame, err := proto.DecodeFrame(c)
						if err != nil {
							errCh <- fmt.Errorf("decode echoed frame: %w", err)
							return
						}
						if err := proto.EncodeFrame(c, frame); err != nil {
							errCh <- fmt.Errorf("encode echoed frame: %w", err)
							return
						}
					case "shell:am start -n dev.tetherx.app/.MainActivity --ez auto_start true":
						if _, err := io.WriteString(c, "OKAYStarting: Intent { cmp=dev.tetherx.app/.MainActivity }\n"); err != nil {
							errCh <- err
							return
						}
					default:
						errCh <- fmt.Errorf("unexpected subcommand: %q", sub)
					}

				default:
					errCh <- fmt.Errorf("unexpected command: %q", cmd)
				}
			}(conn)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client := NewClient(ln.Addr().String())

	// Ensure Client satisfies transport.Watcher as well.
	var watcher transport.Watcher = client
	_ = watcher

	eventsCh, err := client.TrackDevices(ctx)
	if err != nil {
		t.Fatalf("TrackDevices failed: %v", err)
	}

	select {
	case got := <-eventsCh:
		if len(got) != 1 {
			t.Fatalf("expected 1 device event, got %+v", got)
		}
		if got[0].Serial != "TETHERX-TEST01" || got[0].State != "device" || got[0].Kind != transport.KindADB {
			t.Fatalf("unexpected device event: %+v", got[0])
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for TrackDevices event")
	}

	link, err := client.OpenAbstractSocket(ctx, "TETHERX-TEST01", "tetherx")
	if err != nil {
		t.Fatalf("OpenAbstractSocket failed: %v", err)
	}
	defer link.Close()

	if link.Kind() != transport.KindADB {
		t.Fatalf("expected KindADB, got %q", link.Kind())
	}
	if link.Serial() != "TETHERX-TEST01" {
		t.Fatalf("expected serial TETHERX-TEST01, got %q", link.Serial())
	}

	wantFrame := proto.Frame{
		Type:     proto.TypeHello,
		Flags:    0,
		StreamID: 0,
		Payload:  []byte(`{"mtu":1500}`),
	}
	if err := proto.EncodeFrame(link, wantFrame); err != nil {
		t.Fatalf("EncodeFrame over link failed: %v", err)
	}
	gotFrame, err := proto.DecodeFrame(link)
	if err != nil {
		t.Fatalf("DecodeFrame over link failed: %v", err)
	}
	if gotFrame.Type != wantFrame.Type || string(gotFrame.Payload) != string(wantFrame.Payload) {
		t.Fatalf("echoed frame mismatch: got %+v want %+v", gotFrame, wantFrame)
	}

	if err := client.WakeActivity(ctx, "TETHERX-TEST01", "dev.tetherx.app/.MainActivity"); err != nil {
		t.Fatalf("WakeActivity failed: %v", err)
	}

	select {
	case err := <-errCh:
		t.Fatalf("mock server error: %v", err)
	default:
	}
}

func TestADBClientReconnectsOnServerDrop(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var connCount atomic.Int32
	done := make(chan struct{})
	defer close(done)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			n := connCount.Add(1)
			go func(c net.Conn, attempt int32) {
				defer c.Close()
				cmd, err := readADBCmd(c)
				if err != nil || cmd != "host:track-devices" {
					return
				}
				if _, err := io.WriteString(c, "OKAY"); err != nil {
					return
				}
				if attempt == 1 {
					_ = writeADBPayload(c, "TETHERX-TEST01\toffline\n")
					// Drop connection mid-stream immediately to simulate ADB server restart/EOF.
					return
				}
				_ = writeADBPayload(c, "TETHERX-TEST01\tdevice\n")
				<-done
			}(conn, n)
		}
	}()

	baseGoroutines := runtime.NumGoroutine()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client := NewClient(ln.Addr().String())
	eventsCh, err := client.TrackDevices(ctx)
	if err != nil {
		t.Fatalf("TrackDevices failed: %v", err)
	}

	var first []transport.DeviceEvent
	select {
	case first = <-eventsCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for first TrackDevices update")
	}
	if len(first) != 1 || first[0].State != "offline" {
		t.Fatalf("unexpected first update: %+v", first)
	}

	var second []transport.DeviceEvent
	select {
	case second = <-eventsCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for reconnected TrackDevices update")
	}
	if len(second) != 1 || second[0].State != "device" {
		t.Fatalf("unexpected second update after reconnect: %+v", second)
	}

	cancel()

	// Channel must close promptly when ctx is canceled.
	select {
	case _, ok := <-eventsCh:
		if ok {
			// Drain at most one buffered event if racing, then expect close.
			select {
			case _, ok2 := <-eventsCh:
				if ok2 {
					t.Fatal("expected eventsCh to close after context cancellation")
				}
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for eventsCh close")
			}
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for eventsCh close")
	}

	// Give background goroutines a moment to exit and verify no leak.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseGoroutines+2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > baseGoroutines+2 {
		t.Fatalf("goroutine leak suspected: before=%d after=%d", baseGoroutines, got)
	}
}

func TestADBClientErrorsAndValidation(t *testing.T) {
	defClient := NewClient("")
	if defClient.addr != DefaultAddr {
		t.Fatalf("expected default addr %q, got %q", DefaultAddr, defClient.addr)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				cmd, err := readADBCmd(c)
				if err != nil {
					return
				}
				switch cmd {
				case "host:transport:missing":
					_, _ = io.WriteString(c, "FAIL")
					_ = writeADBPayload(c, "device 'missing' not found")
				case "host:transport:TETHERX-TEST01":
					_, _ = io.WriteString(c, "OKAY")
					sub, err := readADBCmd(c)
					if err != nil {
						return
					}
					if strings.HasPrefix(sub, "shell:") {
						_, _ = io.WriteString(c, "OKAYError: Activity class {bad} does not exist.\n")
					}
				case "host:track-devices":
					_, _ = io.WriteString(c, "OKAY")
					_ = writeADBPayload(c, "")
				}
			}(conn)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	client := NewClient(ln.Addr().String())

	if _, err := client.OpenAbstractSocket(ctx, "", "tetherx"); err == nil {
		t.Fatal("expected error for empty serial")
	}
	if _, err := client.OpenAbstractSocket(ctx, "TETHERX-TEST01", ""); err == nil {
		t.Fatal("expected error for empty socket name")
	}
	if err := client.WakeActivity(ctx, "TETHERX-TEST01", "bad component;rm -rf /"); err == nil {
		t.Fatal("expected error for unsafe component")
	}

	_, err = client.OpenAbstractSocket(ctx, "missing", "tetherx")
	if err == nil || !strings.Contains(err.Error(), "device 'missing' not found") {
		t.Fatalf("expected FAIL message in error, got %v", err)
	}

	err = client.WakeActivity(ctx, "TETHERX-TEST01", "dev.tetherx.app/.Missing")
	if err == nil || !strings.Contains(err.Error(), "Error:") {
		t.Fatalf("expected WakeActivity error when am start prints Error:, got %v", err)
	}

	eventsCh, err := client.TrackDevices(ctx)
	if err != nil {
		t.Fatalf("TrackDevices failed: %v", err)
	}
	select {
	case evs := <-eventsCh:
		if len(evs) != 0 {
			t.Fatalf("expected 0 events for empty payload, got %+v", evs)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for empty device list")
	}
}

func TestADBClientStartServerOnConnRefused(t *testing.T) {
	// Reserve an ephemeral port, then close it so dialing gets ECONNREFUSED.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	var started atomic.Int32
	var restartedLn net.Listener
	defer func() {
		if restartedLn != nil {
			_ = restartedLn.Close()
		}
	}()

	client := NewClient(addr)
	client.startServerFn = func(ctx context.Context) error {
		started.Add(1)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		restartedLn = l
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func(conn net.Conn) {
					defer conn.Close()
					cmd, err := readADBCmd(conn)
					if err != nil {
						return
					}
					if cmd == "host:transport:DEV1" {
						_, _ = io.WriteString(conn, "OKAY")
						sub, _ := readADBCmd(conn)
						if sub == "localabstract:tetherx" {
							_, _ = io.WriteString(conn, "OKAY")
						}
					}
				}(c)
			}
		}()
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	link, err := client.OpenAbstractSocket(ctx, "DEV1", "tetherx")
	if err != nil {
		t.Fatalf("expected OpenAbstractSocket to succeed after start-server fallback: %v", err)
	}
	_ = link.Close()

	if got := started.Load(); got != 1 {
		t.Fatalf("expected startServerFn called once, got %d", got)
	}

	// Subsequent call when server is already up must NOT invoke startServerFn again.
	link2, err := client.OpenAbstractSocket(ctx, "DEV1", "tetherx")
	if err != nil {
		t.Fatalf("second OpenAbstractSocket failed: %v", err)
	}
	_ = link2.Close()

	if got := started.Load(); got != 1 {
		t.Fatalf("expected startServerFn not called when server is listening, got %d", got)
	}

	// Non-ECONNREFUSED failure (canceled context) must NOT invoke startServerFn.
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	_, err = client.OpenAbstractSocket(canceledCtx, "DEV1", "tetherx")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if got := started.Load(); got != 1 {
		t.Fatalf("expected startServerFn not called on canceled ctx, got %d", got)
	}
}
