package proto

import (
	"bytes"
	"fmt"
	"testing"
)

func TestResumeFramesRoundTrip(t *testing.T) {
	states := []ResumeStreamState{
		{StreamID: 1, RxBytes: 12345, CreditIssued: 1 << 40, Flags: ResumeStateFINReceived},
		{StreamID: 0xFFFF, RxBytes: 0, CreditIssued: 7, Flags: ResumeStateFINSent},
	}
	frames := EncodeResume(states)
	if len(frames) != 1 {
		t.Fatalf("frames = %d, want 1", len(frames))
	}
	var buf bytes.Buffer
	if err := EncodeFrame(&buf, frames[0]); err != nil {
		t.Fatal(err)
	}
	f, err := DecodeFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	got, final, err := DecodeResume(f.Payload)
	if err != nil || !final || len(got) != 2 || got[0] != states[0] || got[1] != states[1] {
		t.Fatalf("decode = %+v final=%v err=%v", got, final, err)
	}
	if frames[0].Payload[0] != ResumeVersion {
		t.Fatal("missing version byte")
	}
}

func TestResumeFramesChunkAndEmpty(t *testing.T) {
	if fr := EncodeResume(nil); len(fr) != 1 {
		t.Fatalf("empty resume frames = %d", len(fr))
	} else if st, final, err := DecodeResume(fr[0].Payload); err != nil || !final || len(st) != 0 {
		t.Fatalf("empty decode = %v %v %v", st, final, err)
	}
	many := make([]ResumeStreamState, maxResumeEntries+5)
	for i := range many {
		many[i].StreamID = uint16(i + 1)
	}
	fr := EncodeResume(many)
	if len(fr) != 2 {
		t.Fatalf("frames = %d, want 2", len(fr))
	}
	total := 0
	for i, f := range fr {
		if len(f.Payload) > MaxPayloadBytes {
			t.Fatalf("frame %d too large", i)
		}
		st, final, err := DecodeResume(f.Payload)
		if err != nil || final != (i == 1) {
			t.Fatalf("frame %d final=%v err=%v", i, final, err)
		}
		total += len(st)
	}
	if total != len(many) {
		t.Fatalf("total = %d", total)
	}
	if _, _, err := DecodeResume([]byte{1, 1, 0, 1}); err == nil {
		t.Fatal("truncated entry accepted")
	}
	if _, _, err := DecodeResume([]byte{9, 1, 0, 0}); err == nil {
		t.Fatal("unknown version accepted")
	}
}

func TestTCPAckRoundTrip(t *testing.T) {
	f := EncodeTCPAck(9, 1<<33+5)
	v, err := DecodeTCPAck(f.Payload)
	if err != nil || v != 1<<33+5 || f.StreamID != 9 || f.Type != TypeTCPAck {
		t.Fatalf("ack = %d %v %+v", v, err, f)
	}
	if _, err := DecodeTCPAck([]byte{1}); err == nil {
		t.Fatal("short ack accepted")
	}
}

// Old peers decode a resume-carrying hello as a plain hello, and a plain hello from an
// old peer carries no resume fields.
func TestHelloResumeFieldsBackwardCompatible(t *testing.T) {
	base := HelloPayload{DeviceID: "dev", Capabilities: []string{"forward", CapResume}, Status: "ok"}
	f, err := EncodeHelloWithResume(TypeHelloAck, base, ResumeHello{Token: "00112233445566778899aabbccddeeff", Resumed: true, WindowMS: 60000})
	if err != nil {
		t.Fatal(err)
	}
	old, err := DecodeHello(f.Payload)
	if err != nil || old.DeviceID != "dev" || old.Version != Version || old.Status != "ok" || !HasCapability(old.Capabilities, CapResume) {
		t.Fatalf("old decode = %+v %v", old, err)
	}
	r, err := DecodeResumeHello(f.Payload)
	if err != nil || !r.Resumed || r.WindowMS != 60000 || r.Token != "00112233445566778899aabbccddeeff" {
		t.Fatalf("resume decode = %+v %v", r, err)
	}
	plain, _ := EncodeHello(TypeHello, HelloPayload{DeviceID: "old"})
	r, err = DecodeResumeHello(plain.Payload)
	if err != nil || r != (ResumeHello{}) {
		t.Fatalf("plain hello resume fields = %+v %v", r, err)
	}
	if HasCapability([]string{"forward", "reverse", "lan", "ipv6"}, CapResume) {
		t.Fatal("old capability list advertises resume")
	}
}

// TestResumeGolden pins the RESUME layout; android ResumeCoreTest checks the same bytes.
func TestResumeGolden(t *testing.T) {
	fr := EncodeResume([]ResumeStreamState{{StreamID: 1, RxBytes: 12345, CreditIssued: 7, Flags: ResumeStateFINReceived}})
	const want = "0101000100010000000000003039000000000000000701"
	if got := fmt.Sprintf("%x", fr[0].Payload); got != want || fr[0].Type != 0x52 {
		t.Fatalf("payload %s, want %s", got, want)
	}
	if TypeTCPAck != 0x25 {
		t.Fatal("TCP_ACK type changed")
	}
}
