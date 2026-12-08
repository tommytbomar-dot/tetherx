package proto

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

func TestFrameCodecAndMaxPayloadGuard(t *testing.T) {
	var buf bytes.Buffer
	want := Frame{Type: TypeIPPacket, Flags: FlagBatch | FlagIPv6, StreamID: 7, Payload: []byte{1, 2, 3, 4}}
	if err := EncodeFrame(&buf, want); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	if len(raw) != 16 || raw[0] != 0x54 || raw[1] != 0x58 || raw[2] != 1 {
		t.Fatalf("bad 12B header: %x", raw[:12])
	}
	got, err := DecodeFrame(&buf)
	if err != nil || got.Type != want.Type || got.Flags != want.Flags || got.StreamID != want.StreamID || !bytes.Equal(got.Payload, want.Payload) {
		t.Fatalf("mismatch: %+v err=%v", got, err)
	}
	oversized := []byte{0x54, 0x58, 1, TypeTCPData, 0, 0, 0, 1, 0x00, 0x04, 0x00, 0x01} // 262145 bytes
	if _, err := DecodeFrame(bytes.NewReader(oversized)); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("expected ErrPayloadTooLarge, got %v", err)
	}

	badMagic := []byte{0x00, 0x00, 1, TypePing, 0, 0, 0, 0, 0, 0, 0, 0}
	if _, err := DecodeFrame(bytes.NewReader(badMagic)); !errors.Is(err, ErrInvalidMagic) {
		t.Fatalf("expected ErrInvalidMagic, got %v", err)
	}

	badVer := []byte{0x54, 0x58, 2, TypePing, 0, 0, 0, 0, 0, 0, 0, 0}
	if _, err := DecodeFrame(bytes.NewReader(badVer)); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("expected ErrUnsupportedVersion, got %v", err)
	}
}

func TestBatchRoundTrip(t *testing.T) {
	pkts := [][]byte{{0x45, 0x00, 0x00, 0x14}, {0x60, 0x00, 0x00, 0x00}}
	packed, err := PackBatch(pkts)
	if err != nil {
		t.Fatal(err)
	}
	unpacked, err := UnpackBatch(packed)
	if err != nil || len(unpacked) != 2 || !bytes.Equal(unpacked[0], pkts[0]) || !bytes.Equal(unpacked[1], pkts[1]) {
		t.Fatalf("batch mismatch: %v %v", unpacked, err)
	}
	if _, err := UnpackBatch([]byte{0x00, 0x05, 0x01}); !errors.Is(err, ErrInvalidBatch) {
		t.Fatalf("expected ErrInvalidBatch on truncated batch, got %v", err)
	}
}

func TestPayloadHelpers(t *testing.T) {
	// HELLO / HELLO_ACK
	helloFrame, err := EncodeHello(TypeHello, HelloPayload{
		Version:      Version,
		DeviceID:     "TETHERX-TEST01",
		DeviceName:   "Pixel 10 Pro XL",
		Capabilities: []string{"forward", "reverse", "lan", "ipv6"},
		Mode:         "both",
		IPv4:         "10.214.0.10",
		IPv6:         "fd7e:7e40::10",
		MTU:          1500,
		DNS:          []string{"10.214.0.1"},
		Status:       "ok",
	})
	if err != nil {
		t.Fatal(err)
	}
	gotHello, err := DecodeHello(helloFrame.Payload)
	if err != nil || gotHello.DeviceID != "TETHERX-TEST01" || gotHello.MTU != 1500 {
		t.Fatalf("hello mismatch: %+v %v", gotHello, err)
	}

	// PING / PONG
	pingFrame := EncodePing(TypePing, 123456789)
	ts, err := DecodePing(pingFrame.Payload)
	if err != nil || ts != 123456789 {
		t.Fatalf("ping mismatch: %d %v", ts, err)
	}

	// TCP_OPEN IPv4 & IPv6
	v4Open, err := EncodeTCPOpen(12, TCPOpenPayload{
		DstIP:         netip.MustParseAddr("93.184.216.34"),
		DstPort:       443,
		InitialWindow: InitialWindow,
	})
	if err != nil || v4Open.Flags&FlagIPv6 != 0 {
		t.Fatalf("v4 TCP_OPEN encode failed: %+v %v", v4Open, err)
	}
	gotV4Open, err := DecodeTCPOpen(v4Open)
	if err != nil || gotV4Open.DstIP.String() != "93.184.216.34" || gotV4Open.DstPort != 443 || gotV4Open.InitialWindow != InitialWindow {
		t.Fatalf("v4 TCP_OPEN decode mismatch: %+v %v", gotV4Open, err)
	}

	v6Open, err := EncodeTCPOpen(13, TCPOpenPayload{
		DstIP:         netip.MustParseAddr("2606:4700:4700::1111"),
		DstPort:       853,
		InitialWindow: InitialWindow,
	})
	if err != nil || v6Open.Flags&FlagIPv6 == 0 {
		t.Fatalf("v6 TCP_OPEN encode failed: %+v %v", v6Open, err)
	}
	gotV6Open, err := DecodeTCPOpen(v6Open)
	if err != nil || gotV6Open.DstIP.String() != "2606:4700:4700::1111" || gotV6Open.DstPort != 853 {
		t.Fatalf("v6 TCP_OPEN decode mismatch: %+v %v", gotV6Open, err)
	}

	// TCP_OPEN_ACK, TCP_WINDOW, TCP_CLOSE
	ackFrame := EncodeTCPOpenAck(12, TCPOpenAckPayload{StatusCode: 0, InitialWindow: InitialWindow})
	gotAck, err := DecodeTCPOpenAck(ackFrame.Payload)
	if err != nil || gotAck.StatusCode != 0 || gotAck.InitialWindow != InitialWindow {
		t.Fatalf("TCP_OPEN_ACK mismatch: %+v %v", gotAck, err)
	}
	winFrame := EncodeTCPWindow(12, 65536)
	delta, err := DecodeTCPWindow(winFrame.Payload)
	if err != nil || delta != 65536 {
		t.Fatalf("TCP_WINDOW mismatch: %d %v", delta, err)
	}
	closeFrame := EncodeTCPClose(12, TCPCloseFIN)
	cFlags, err := DecodeTCPClose(closeFrame.Payload)
	if err != nil || cFlags != TCPCloseFIN {
		t.Fatalf("TCP_CLOSE mismatch: %d %v", cFlags, err)
	}

	// UDP_DATAGRAM
	udpFrame, err := EncodeUDPDatagram(99, UDPDatagramPayload{
		SrcPort: 53001,
		DstIP:   netip.MustParseAddr("1.1.1.1"),
		DstPort: 53,
		Data:    []byte{0xaa, 0xbb},
	})
	if err != nil {
		t.Fatal(err)
	}
	gotUDP, err := DecodeUDPDatagram(udpFrame)
	if err != nil || gotUDP.SrcPort != 53001 || gotUDP.DstPort != 53 || !bytes.Equal(gotUDP.Data, []byte{0xaa, 0xbb}) {
		t.Fatalf("UDP mismatch: %+v %v", gotUDP, err)
	}

	// ICMP_ECHO / ICMP_REPLY
	icmpFrame, err := EncodeICMP(TypeICMPEcho, 4, ICMPPayload{
		DstIP:      netip.MustParseAddr("8.8.8.8"),
		Identifier: 42,
		Sequence:   7,
		Data:       []byte("ping"),
	})
	if err != nil {
		t.Fatal(err)
	}
	gotICMP, err := DecodeICMP(icmpFrame)
	if err != nil || gotICMP.Identifier != 42 || gotICMP.Sequence != 7 || string(gotICMP.Data) != "ping" {
		t.Fatalf("ICMP mismatch: %+v %v", gotICMP, err)
	}

	// CONTROL & STATS
	ctrlFrame, err := EncodeControl(ControlPayload{Mode: "forward", MTU: 1400})
	if err != nil {
		t.Fatal(err)
	}
	gotCtrl, err := DecodeControl(ctrlFrame.Payload)
	if err != nil || gotCtrl.Mode != "forward" || gotCtrl.MTU != 1400 {
		t.Fatalf("CONTROL mismatch: %+v %v", gotCtrl, err)
	}
	statsFrame, err := EncodeStats(StatsPayload{BatteryPct: 92, NetworkType: "wifi", RxBytes: 1000, TxBytes: 2000})
	if err != nil {
		t.Fatal(err)
	}
	gotStats, err := DecodeStats(statsFrame.Payload)
	if err != nil || gotStats.BatteryPct != 92 || gotStats.TxBytes != 2000 {
		t.Fatalf("STATS mismatch: %+v %v", gotStats, err)
	}
}

func TestCreditWindowPreventsHeadOfLineBlock(t *testing.T) {
	w1 := NewCreditWindow(8)
	w2 := NewCreditWindow(8)
	if err := w1.Acquire(context.Background(), 8); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := w1.Acquire(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("saturated stream must block, got %v", err)
	}
	if err := w2.Acquire(context.Background(), 4); err != nil {
		t.Fatalf("healthy stream must not block: %v", err)
	}
	w1.Add(4)
	if got := w1.Available(); got != 4 {
		t.Fatalf("expected 4 available credits, got %d", got)
	}
	if err := w1.Acquire(context.Background(), 4); err != nil {
		t.Fatalf("expected Acquire to succeed after Add: %v", err)
	}
}

func TestCreditWindowAcquireUpToGrantsPartialCreditWithoutStall(t *testing.T) {
	w := NewCreditWindow(5)
	got, err := w.AcquireUpTo(context.Background(), 64)
	if err != nil {
		t.Fatalf("AcquireUpTo partial: %v", err)
	}
	if got != 5 || w.Available() != 0 {
		t.Fatalf("expected grant=5 avail=0, got grant=%d avail=%d", got, w.Available())
	}

	done := make(chan uint32, 1)
	go func() {
		n, aerr := w.AcquireUpTo(context.Background(), 32)
		if aerr == nil {
			done <- n
		}
	}()
	time.Sleep(15 * time.Millisecond)
	w.Add(12)
	select {
	case n := <-done:
		if n != 12 {
			t.Fatalf("expected grant=12 after Add, got %d", n)
		}
	case <-time.After(time.Second):
		t.Fatal("AcquireUpTo remained blocked after Add")
	}
}
