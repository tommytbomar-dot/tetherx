package session

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/proto"
)

// cutLink is an in-memory one-way frame link that encodes real TX frames into a byte
// stream. cut() loses everything in flight, possibly mid-frame, like a dead transport.
type cutLink struct{ buf bytes.Buffer }

func (l *cutLink) send(t *testing.T, f proto.Frame) {
	t.Helper()
	if err := proto.EncodeFrame(&l.buf, f); err != nil {
		t.Fatal(err)
	}
}

// deliver decodes up to n whole frames.
func (l *cutLink) deliver(n int) []proto.Frame {
	var out []proto.Frame
	for i := 0; i < n; i++ {
		f, err := proto.DecodeFrame(&l.buf)
		if err != nil {
			break
		}
		out = append(out, f)
	}
	return out
}

// cut drops the in-flight bytes; a partial frame may already have been read.
func (l *cutLink) cut(rng *rand.Rand) {
	if l.buf.Len() > 0 {
		_, _ = io.CopyN(io.Discard, &l.buf, int64(rng.Intn(l.buf.Len())))
	}
	l.buf.Reset()
}

// streamPeer is one end of a resumable stream driven like Session drives tcpStream:
// sends limited by credit, receiver grants credit for consumed bytes, TCP_ACKs on receipt.
type streamPeer struct {
	rs      *resumeStream
	credit  uint64
	got     []byte
	pending uint64 // consumed bytes not yet credited
}

func (p *streamPeer) onFrame(t *testing.T, f proto.Frame, back *cutLink) {
	switch f.Type {
	case proto.TypeTCPData:
		total := p.rs.onReceive(len(f.Payload))
		p.got = append(p.got, f.Payload...)
		p.pending += uint64(len(f.Payload))
		if p.pending >= 4096 {
			p.rs.onCreditIssued(uint32(p.pending))
			back.send(t, proto.EncodeTCPWindow(p.rs.id, uint32(p.pending)))
			p.pending = 0
		}
		if total%3 == 0 {
			back.send(t, proto.EncodeTCPAck(p.rs.id, total))
		}
	case proto.TypeTCPWindow:
		d, _ := proto.DecodeTCPWindow(f.Payload)
		p.rs.onCreditReceived(d)
		p.credit += uint64(d)
	case proto.TypeTCPAck:
		v, _ := proto.DecodeTCPAck(f.Payload)
		p.rs.onAck(v)
	}
}

// exchangeResume runs the RESUME exchange over the wire codec and applies a's plan.
func exchangeResume(t *testing.T, a, b *streamPeer, ab *cutLink) {
	t.Helper()
	frames := proto.EncodeResume([]proto.ResumeStreamState{b.rs.state()})
	st, final, err := proto.DecodeResume(frames[0].Payload)
	if err != nil || !final || len(st) != 1 {
		t.Fatalf("resume decode: %v %v %v", st, final, err)
	}
	plan, err := a.rs.resume(st[0])
	if err != nil {
		t.Fatalf("resume plan: %v", err)
	}
	a.credit += uint64(plan.creditAdd)
	for off := 0; off < len(plan.retransmit); off += 1000 {
		end := min(off+1000, len(plan.retransmit))
		ab.send(t, proto.Frame{Type: proto.TypeTCPData, StreamID: a.rs.id, Payload: plan.retransmit[off:end]})
	}
}

// Data written across one or more link cuts arrives complete, in order, without
// duplicates, and credit accounting converges (no stall, no overrun).
func TestResumeCutMidTransferIntegrity(t *testing.T) {
	for seed := int64(1); seed <= 40; seed++ {
		rng := rand.New(rand.NewSource(seed))
		src := make([]byte, 200_000+rng.Intn(100_000))
		rng.Read(src)
		const window = 64 * 1024
		a := &streamPeer{rs: newResumeStream(7, 0), credit: window}
		b := &streamPeer{rs: newResumeStream(7, 0)}
		ab, ba := &cutLink{}, &cutLink{}
		sent := 0
		cuts := 0
		for steps := 0; len(b.got) < len(src); steps++ {
			if steps > 100000 {
				t.Fatalf("seed %d: stalled at %d/%d (credit %d)", seed, len(b.got), len(src), a.credit)
			}
			// a sends what credit allows, in random chunk sizes.
			for sent < len(src) && a.credit > 0 && rng.Intn(4) != 0 {
				n := min(1+rng.Intn(3000), len(src)-sent, int(a.credit))
				chunk := append([]byte(nil), src[sent:sent+n]...)
				if _, err := a.rs.onSend(chunk); err != nil {
					t.Fatal(err)
				}
				a.credit -= uint64(n)
				sent += n
				ab.send(t, proto.Frame{Type: proto.TypeTCPData, StreamID: 7, Payload: chunk})
			}
			for _, f := range ab.deliver(1 + rng.Intn(4)) {
				b.onFrame(t, f, ba)
			}
			for _, f := range ba.deliver(1 + rng.Intn(4)) {
				a.onFrame(t, f, ab)
			}
			if cuts < 3 && rng.Intn(40) == 0 {
				cuts++
				ab.cut(rng)
				ba.cut(rng)
				// b's unflushed credit is still owed; count it as issued (it would be
				// sent later) so resume restores it.
				exchangeResume(t, a, b, ab)
			}
		}
		if !bytes.Equal(b.got, src) {
			t.Fatalf("seed %d: data mismatch (got %d bytes, want %d, cuts %d)", seed, len(b.got), len(src), cuts)
		}
		if a.rs.creditGot != b.rs.creditIssued {
			// in-flight window frames may still be queued on ba; drain and recheck.
			for _, f := range ba.deliver(1 << 20) {
				a.onFrame(t, f, ab)
			}
			if a.rs.creditGot != b.rs.creditIssued {
				t.Fatalf("seed %d: credit got %d != issued %d", seed, a.rs.creditGot, b.rs.creditIssued)
			}
		}
		if a.rs.replay.base > uint64(len(b.got)) {
			t.Fatalf("seed %d: acked past received", seed)
		}
	}
}

func TestResumeGapNeverPatched(t *testing.T) {
	rs := newResumeStream(1, 0)
	_, _ = rs.onSend([]byte("hello world"))
	rs.onAck(6) // peer acknowledged "hello "
	if _, err := rs.resume(proto.ResumeStreamState{StreamID: 1, RxBytes: 3}); !errors.Is(err, ErrReplayGap) {
		t.Fatalf("rx below acked: err = %v", err)
	}
	if _, err := rs.resume(proto.ResumeStreamState{StreamID: 1, RxBytes: 50}); !errors.Is(err, ErrReplayGap) {
		t.Fatalf("rx beyond sent: err = %v", err)
	}
	plan, err := rs.resume(proto.ResumeStreamState{StreamID: 1, RxBytes: 6})
	if err != nil || string(plan.retransmit) != "world" {
		t.Fatalf("plan = %q %v", plan.retransmit, err)
	}
}

func TestResumeFINResend(t *testing.T) {
	rs := newResumeStream(1, 0)
	rs.finSent = true
	plan, err := rs.resume(proto.ResumeStreamState{StreamID: 1})
	if err != nil || !plan.resendFIN {
		t.Fatalf("fin not resent: %+v %v", plan, err)
	}
	plan, _ = rs.resume(proto.ResumeStreamState{StreamID: 1, Flags: proto.ResumeStateFINReceived})
	if plan.resendFIN {
		t.Fatal("fin resent although peer has it")
	}
}

func TestReplayBufferOverflow(t *testing.T) {
	r := newReplayBuffer(10)
	if _, err := r.append(make([]byte, 8)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.append(make([]byte, 3)); !errors.Is(err, ErrReplayOverflow) {
		t.Fatalf("err = %v", err)
	}
	r.ack(5)
	if seq, err := r.append(make([]byte, 3)); err != nil || seq != 8 {
		t.Fatalf("seq=%d err=%v", seq, err)
	}
	r.ack(100) // clamped to what was sent
	if r.base != 11 || r.held() != 0 {
		t.Fatalf("base=%d held=%d", r.base, r.held())
	}
}

func parkedWith(id uint16, n int) map[uint16]*resumeStream {
	rs := newResumeStream(id, 0)
	_, _ = rs.onSend(make([]byte, n))
	return map[uint16]*resumeStream{id: rs}
}

func TestResumeVaultClaimExpiryAndBinding(t *testing.T) {
	v := newResumeVault(ResumeConfig{Enabled: true, Window: 50 * time.Millisecond})
	tok, err := NewResumeToken()
	if err != nil || !ValidResumeToken(tok) {
		t.Fatalf("token %q %v", tok, err)
	}
	var mu sync.Mutex
	var dropErr error
	dropped := make(chan struct{})
	v.park(tok, "phone-A", parkedWith(3, 10), func(err error) {
		mu.Lock()
		dropErr = err
		mu.Unlock()
		close(dropped)
	})
	if _, ok := v.claim(tok, "phone-B"); ok {
		t.Fatal("claimed with wrong identity")
	}
	if _, ok := v.claim("not-a-token", "phone-A"); ok {
		t.Fatal("claimed with malformed token")
	}
	select {
	case <-dropped:
	case <-time.After(2 * time.Second):
		t.Fatal("parked session never expired")
	}
	mu.Lock()
	if !errors.Is(dropErr, ErrResumeExpired) {
		t.Fatalf("drop err = %v", dropErr)
	}
	mu.Unlock()
	if _, ok := v.claim(tok, "phone-A"); ok || v.size() != 0 {
		t.Fatal("expired session still claimable")
	}

	// A claim inside the window wins and stops the expiry.
	tok2, _ := NewResumeToken()
	v.park(tok2, "phone-A", parkedWith(4, 10), func(error) { t.Error("claimed session dropped") })
	streams, ok := v.claim(tok2, "phone-A")
	if !ok || streams[4] == nil {
		t.Fatal("claim failed")
	}
	time.Sleep(100 * time.Millisecond)
}

func TestResumeVaultBudgetEvictsOldest(t *testing.T) {
	v := newResumeVault(ResumeConfig{Enabled: true, Window: time.Minute, Budget: 100})
	base := time.Now()
	v.now = func() time.Time { return base }
	var got []string
	var mu sync.Mutex
	drop := func(name string) func(error) {
		return func(err error) {
			if !errors.Is(err, ErrReplayOverflow) {
				t.Errorf("%s: err = %v", name, err)
			}
			mu.Lock()
			got = append(got, name)
			mu.Unlock()
		}
	}
	t1, _ := NewResumeToken()
	t2, _ := NewResumeToken()
	t3, _ := NewResumeToken()
	v.park(t1, "a", parkedWith(1, 60), drop("old"))
	v.now = func() time.Time { return base.Add(time.Second) }
	v.park(t2, "b", parkedWith(1, 30), drop("mid"))
	v.now = func() time.Time { return base.Add(2 * time.Second) }
	v.park(t3, "c", parkedWith(1, 30), drop("new"))
	mu.Lock()
	if len(got) != 1 || got[0] != "old" {
		t.Fatalf("evicted %v, want [old]", got)
	}
	mu.Unlock()
	if v.park("ffffffffffffffffffffffffffffffff", "d", parkedWith(1, 500), drop("huge")); v.size() != 2 {
		t.Fatalf("size = %d", v.size())
	}
	v.dropBound("b", ErrReplayOverflow)
	if _, ok := v.claim(t2, "b"); ok {
		t.Fatal("dropBound left session")
	}
	if _, ok := v.claim(t3, "c"); !ok {
		t.Fatal("unrelated session dropped")
	}
}

func TestNegotiateResumeOldPeer(t *testing.T) {
	on := ResumeConfig{Enabled: true}
	newCaps := []string{"forward", "reverse", "lan", "ipv6", proto.CapResume}
	oldCaps := []string{"forward", "reverse", "lan", "ipv6"}
	if NegotiateResume(on, newCaps, oldCaps) || NegotiateResume(on, oldCaps, newCaps) {
		t.Fatal("resume negotiated with an old peer")
	}
	if NegotiateResume(ResumeConfig{}, newCaps, newCaps) {
		t.Fatal("resume negotiated while disabled")
	}
	if !NegotiateResume(on, newCaps, newCaps) {
		t.Fatal("resume not negotiated between new peers")
	}
	// Session defaults never advertise resume: wire behavior is unchanged.
	s := New(nil, Options{DeviceID: "x"})
	if proto.HasCapability(s.capabilities, proto.CapResume) {
		t.Fatal("default session advertises resume")
	}
}

// The daemon's HELLO_ACK echoes the peer's capabilities; until resume is wired and
// negotiated it must never echo "resume", or a new phone app would think it is active.
func TestHelloAckNeverEchoesResume(t *testing.T) {
	s := New(nil, Options{DeviceID: "dev"})
	s.applyPeerHello(proto.HelloPayload{Capabilities: []string{"forward", proto.CapResume, "lan"}})
	ack := s.buildHelloAck()
	if proto.HasCapability(ack.Capabilities, proto.CapResume) {
		t.Fatalf("hello ack echoed resume: %v", ack.Capabilities)
	}
	if !proto.HasCapability(ack.Capabilities, "forward") || !proto.HasCapability(ack.Capabilities, "lan") {
		t.Fatalf("hello ack lost other capabilities: %v", ack.Capabilities)
	}
	if NewResumeVault(ResumeConfig{}).Parked() != 0 {
		t.Fatal("new vault not empty")
	}
}
