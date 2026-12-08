package proto

import (
	"bytes"
	"encoding/hex"
	"errors"
	"net/netip"
	"testing"
)

// Golden wire vectors shared verbatim with android/app/src/test/java/dev/tetherx/app/proto/TxProtoTest.kt.
const (
	goldenHelloHex = "5458010100000000000000e4" +
		"7b2276657273696f6e223a312c226465766963655f6964223a22544554484552582d544553543031222c" +
		"226465766963655f6e616d65223a22506978656c2031302050726f20584c222c226361706162696c6974" +
		"696573223a5b22666f7277617264222c2272657665727365222c226c616e222c2269707636225d2c226d" +
		"6f6465223a22626f7468222c2269707634223a2231302e3231342e302e3130222c2269707636223a2266" +
		"6437653a376534303a3a3130222c226d7475223a313530302c22646e73223a5b2231302e3231342e302e" +
		"31225d2c22737461747573223a226f6b227d"

	goldenBatchIPHex = "545801100001000000000011" +
		"0006450000140102" +
		"000760000000aabbcc"

	goldenTCPOpenV4Hex = "545801200000000c0000000b" +
		"045db8d82201bb00040000"

	goldenTCPOpenV6Hex = "545801200002000d00000017" +
		"0626064700470000000000000000001111035500040000"

	goldenTCPWindowHex = "545801230000000c00000004" +
		"00010000"

	goldenOversizedHeaderHex = "545801220000000100040001"
)

func TestGoldenVectors(t *testing.T) {
	mustHex := func(s string) []byte {
		t.Helper()
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatalf("bad hex %q: %v", s, err)
		}
		return b
	}
	encodeToBytes := func(f Frame) []byte {
		t.Helper()
		var buf bytes.Buffer
		if err := EncodeFrame(&buf, f); err != nil {
			t.Fatalf("EncodeFrame(0x%02x) failed: %v", f.Type, err)
		}
		return buf.Bytes()
	}

	// 1. HELLO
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
	wantHello := mustHex(goldenHelloHex)
	gotHello := encodeToBytes(helloFrame)
	if !bytes.Equal(gotHello, wantHello) {
		t.Fatalf("HELLO golden mismatch:\n got: %x\nwant: %x", gotHello, wantHello)
	}
	decodedHelloFrame, err := DecodeFrame(bytes.NewReader(wantHello))
	if err != nil {
		t.Fatal(err)
	}
	decodedHello, err := DecodeHello(decodedHelloFrame.Payload)
	if err != nil || decodedHello.DeviceID != "TETHERX-TEST01" || decodedHello.MTU != 1500 {
		t.Fatalf("HELLO decode mismatch: %+v err=%v", decodedHello, err)
	}

	// 2. Batched IP_PACKET
	pkt1 := []byte{0x45, 0x00, 0x00, 0x14, 0x01, 0x02}
	pkt2 := []byte{0x60, 0x00, 0x00, 0x00, 0xaa, 0xbb, 0xcc}
	packed, err := PackBatch([][]byte{pkt1, pkt2})
	if err != nil {
		t.Fatal(err)
	}
	batchFrame := Frame{Type: TypeIPPacket, Flags: FlagBatch, StreamID: 0, Payload: packed}
	wantBatch := mustHex(goldenBatchIPHex)
	gotBatch := encodeToBytes(batchFrame)
	if !bytes.Equal(gotBatch, wantBatch) {
		t.Fatalf("batched IP_PACKET golden mismatch:\n got: %x\nwant: %x", gotBatch, wantBatch)
	}
	decodedBatchFrame, err := DecodeFrame(bytes.NewReader(wantBatch))
	if err != nil {
		t.Fatal(err)
	}
	unpacked, err := UnpackBatch(decodedBatchFrame.Payload)
	if err != nil || len(unpacked) != 2 || !bytes.Equal(unpacked[0], pkt1) || !bytes.Equal(unpacked[1], pkt2) {
		t.Fatalf("UnpackBatch mismatch: %v err=%v", unpacked, err)
	}

	// 3. TCP_OPEN (IPv4)
	tcpV4Frame, err := EncodeTCPOpen(12, TCPOpenPayload{
		DstIP:         netip.MustParseAddr("93.184.216.34"),
		DstPort:       443,
		InitialWindow: InitialWindow,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantTCPV4 := mustHex(goldenTCPOpenV4Hex)
	gotTCPV4 := encodeToBytes(tcpV4Frame)
	if !bytes.Equal(gotTCPV4, wantTCPV4) {
		t.Fatalf("TCP_OPEN IPv4 golden mismatch:\n got: %x\nwant: %x", gotTCPV4, wantTCPV4)
	}
	decodedTCPV4Frame, err := DecodeFrame(bytes.NewReader(wantTCPV4))
	if err != nil {
		t.Fatal(err)
	}
	decodedTCPV4, err := DecodeTCPOpen(decodedTCPV4Frame)
	if err != nil || decodedTCPV4.DstIP.String() != "93.184.216.34" || decodedTCPV4.DstPort != 443 || decodedTCPV4.InitialWindow != InitialWindow {
		t.Fatalf("TCP_OPEN IPv4 decode mismatch: %+v err=%v", decodedTCPV4, err)
	}

	// 4. TCP_OPEN (IPv6)
	tcpV6Frame, err := EncodeTCPOpen(13, TCPOpenPayload{
		DstIP:         netip.MustParseAddr("2606:4700:4700::1111"),
		DstPort:       853,
		InitialWindow: InitialWindow,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantTCPV6 := mustHex(goldenTCPOpenV6Hex)
	gotTCPV6 := encodeToBytes(tcpV6Frame)
	if !bytes.Equal(gotTCPV6, wantTCPV6) {
		t.Fatalf("TCP_OPEN IPv6 golden mismatch:\n got: %x\nwant: %x", gotTCPV6, wantTCPV6)
	}
	decodedTCPV6Frame, err := DecodeFrame(bytes.NewReader(wantTCPV6))
	if err != nil {
		t.Fatal(err)
	}
	decodedTCPV6, err := DecodeTCPOpen(decodedTCPV6Frame)
	if err != nil || decodedTCPV6.DstIP.String() != "2606:4700:4700::1111" || decodedTCPV6.DstPort != 853 || decodedTCPV6.InitialWindow != InitialWindow {
		t.Fatalf("TCP_OPEN IPv6 decode mismatch: %+v err=%v", decodedTCPV6, err)
	}

	// 5. TCP_WINDOW
	winFrame := EncodeTCPWindow(12, 65536)
	wantWin := mustHex(goldenTCPWindowHex)
	gotWin := encodeToBytes(winFrame)
	if !bytes.Equal(gotWin, wantWin) {
		t.Fatalf("TCP_WINDOW golden mismatch:\n got: %x\nwant: %x", gotWin, wantWin)
	}
	decodedWinFrame, err := DecodeFrame(bytes.NewReader(wantWin))
	if err != nil {
		t.Fatal(err)
	}
	delta, err := DecodeTCPWindow(decodedWinFrame.Payload)
	if err != nil || delta != 65536 {
		t.Fatalf("TCP_WINDOW decode mismatch: %d err=%v", delta, err)
	}

	// 6. 262145-byte payload rejection on both decode and encode
	oversizedHdr := mustHex(goldenOversizedHeaderHex)
	if _, err := DecodeFrame(bytes.NewReader(oversizedHdr)); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("expected ErrPayloadTooLarge on decode, got %v", err)
	}
	if err := EncodeFrame(&bytes.Buffer{}, Frame{Type: TypeTCPData, StreamID: 1, Payload: make([]byte, MaxPayloadBytes+1)}); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("expected ErrPayloadTooLarge on encode, got %v", err)
	}
}
