package session

import (
	"context"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

// BenchmarkSessionBulkTCP measures a bulk phone->host TCP download through a
// session pair (proto framing, credit windows, stream rx buffers) over an
// in-memory link. This is the hot path for every tethered byte.
//
//	go test ./internal/session -run '^$' -bench BulkTCP -benchmem -cpuprofile cpu.out
func BenchmarkSessionBulkTCP(b *testing.B) {
	for _, rd := range []int{32 * 1024, 2 * 1024} {
		b.Run(byteSizeName(rd), func(b *testing.B) { benchBulkTCP(b, rd) })
	}
}

func byteSizeName(n int) string {
	if n >= 1024 {
		return "read" + itoa(n/1024) + "K"
	}
	return "read" + itoa(n)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d [20]byte
	i := len(d)
	for n > 0 {
		i--
		d[i] = byte('0' + n%10)
		n /= 10
	}
	return string(d[i:])
}

func benchBulkTCP(b *testing.B, readSize int) {
	const chunk = 16 * 1024 // typical netstack/gonet write size
	a, c := newPipeLinkPair("bench", "bench")
	pc := New(a, Options{DeviceID: "pc", Mode: "both", KeepaliveInterval: time.Hour, DeadTimeout: 2 * time.Hour})
	ph := New(c, Options{DeviceID: "phone", Mode: "both", KeepaliveInterval: time.Hour, DeadTimeout: 2 * time.Hour})

	total := int64(b.N) * chunk
	ph.SetTCPOpenHandler(func(conn net.Conn, _ netip.AddrPort) error {
		go func() {
			defer conn.(interface{ CloseWrite() error }).CloseWrite()
			buf := make([]byte, chunk)
			for sent := int64(0); sent < total; sent += chunk {
				if _, err := conn.Write(buf); err != nil {
					return
				}
			}
		}()
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ph.Start(ctx) }()
	go func() { _ = pc.Start(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for !(pc.Stats().Connected && ph.Stats().Connected) {
		if time.Now().After(deadline) {
			b.Fatal("handshake timeout")
		}
		time.Sleep(time.Millisecond)
	}

	conn, err := pc.OpenTCP(ctx, netip.MustParseAddrPort("192.0.2.1:80"))
	if err != nil {
		b.Fatal(err)
	}
	defer conn.Close()

	b.SetBytes(chunk)
	b.ReportAllocs()
	b.ResetTimer()
	buf := make([]byte, readSize)
	var got int64
	for got < total {
		n, err := conn.Read(buf)
		got += int64(n)
		if err == io.EOF {
			break
		}
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	if got != total {
		b.Fatalf("got %d want %d", got, total)
	}
}
