package proto

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
)

// Session-resume wire extension (see docs/session-resume.md).
//
// Everything here is negotiated: a peer only sends these frames or hello fields after
// both HELLOs advertised CapResume. Old peers never see them. Should one arrive anyway,
// old Go and Kotlin dispatchers ignore unknown frame types and unknown JSON hello keys.
const (
	// CapResume is the hello capability string that advertises session resume v1.
	CapResume = "resume"

	// TypeTCPAck carries a cumulative count of TCP stream bytes received (uint64 BE).
	// It lets the sender trim its replay buffer before the receiver consumes the data.
	TypeTCPAck uint8 = 0x25
	// TypeResume carries per-stream resume state after a resumed handshake.
	TypeResume uint8 = 0x52

	// ResumeVersion is the RESUME payload layout version.
	ResumeVersion uint8 = 1
	// ResumeFlagFinal marks the last RESUME frame of a resume exchange.
	ResumeFlagFinal uint8 = 0x01
	// ResumeStateFINReceived marks a stream whose peer FIN was already received.
	ResumeStateFINReceived uint8 = 0x01
	// ResumeStateFINSent marks a stream that already sent its FIN (resend if unacked).
	ResumeStateFINSent uint8 = 0x02

	resumeHeaderSize = 4
	resumeEntrySize  = 2 + 8 + 8 + 1
	// maxResumeEntries keeps one RESUME frame below MaxPayloadBytes.
	maxResumeEntries = (MaxPayloadBytes - resumeHeaderSize) / resumeEntrySize
)

// ResumeHello holds the resume fields carried in HELLO / HELLO_ACK JSON next to
// HelloPayload. They are separate so frame.go's HelloPayload stays untouched.
type ResumeHello struct {
	// Token is the 128-bit resume token (32 lowercase hex chars). In a HELLO it names
	// the parked session the sender wants to resume; in the daemon's HELLO_ACK it is
	// the token of this session (resumed or freshly minted).
	Token string `json:"resume_token,omitempty"`
	// Resumed is set in the daemon's HELLO_ACK when the session resumes Token.
	Resumed bool `json:"resumed,omitempty"`
	// WindowMS is how long the sender keeps parked stream state after a link loss.
	WindowMS int `json:"resume_window_ms,omitempty"`
}

// EncodeHelloWithResume builds a HELLO or HELLO_ACK whose JSON carries HelloPayload
// plus ResumeHello fields. Old peers ignore the extra keys.
func EncodeHelloWithResume(frameType uint8, p HelloPayload, r ResumeHello) (Frame, error) {
	if frameType != TypeHello && frameType != TypeHelloAck {
		return Frame{}, fmt.Errorf("%w: invalid hello frame type 0x%02x", ErrInvalidPayload, frameType)
	}
	if p.Version == 0 {
		p.Version = Version
	}
	return encodeJSONFrame(frameType, 0, struct {
		HelloPayload
		ResumeHello
	}{p, r})
}

// DecodeResumeHello extracts the resume fields from a HELLO / HELLO_ACK payload.
// A payload from an old peer yields the zero value.
func DecodeResumeHello(payload []byte) (ResumeHello, error) {
	var r ResumeHello
	if err := json.Unmarshal(payload, &r); err != nil {
		return ResumeHello{}, fmt.Errorf("%w: %v", ErrInvalidPayload, err)
	}
	return r, nil
}

// HasCapability reports whether caps contains c.
func HasCapability(caps []string, c string) bool {
	for _, v := range caps {
		if v == c {
			return true
		}
	}
	return false
}

// EncodeTCPAck builds a TypeTCPAck frame: rxTotal bytes of streamID received so far.
func EncodeTCPAck(streamID uint16, rxTotal uint64) Frame {
	buf := make([]byte, 8)
	binary.BigEndian.PutUint64(buf, rxTotal)
	return Frame{Type: TypeTCPAck, StreamID: streamID, Payload: buf}
}

// DecodeTCPAck parses a TypeTCPAck payload.
func DecodeTCPAck(payload []byte) (uint64, error) {
	if len(payload) != 8 {
		return 0, fmt.Errorf("%w: tcp_ack length %d != 8", ErrInvalidPayload, len(payload))
	}
	return binary.BigEndian.Uint64(payload), nil
}

// ResumeStreamState is one stream's entry in a RESUME exchange.
type ResumeStreamState struct {
	StreamID uint16
	// RxBytes is the total number of stream bytes received; the peer resends from here.
	RxBytes uint64
	// CreditIssued is the total TCP_WINDOW credit this side has issued for the stream;
	// the peer adds CreditIssued minus the credit it actually received.
	CreditIssued uint64
	Flags        uint8
}

// EncodeResume splits states into one or more TypeResume frames; the last one carries
// ResumeFlagFinal. An empty state list still produces one (final) frame.
func EncodeResume(states []ResumeStreamState) []Frame {
	var frames []Frame
	for {
		n := len(states)
		if n > maxResumeEntries {
			n = maxResumeEntries
		}
		final := n == len(states)
		buf := make([]byte, resumeHeaderSize+n*resumeEntrySize)
		buf[0] = ResumeVersion
		if final {
			buf[1] = ResumeFlagFinal
		}
		binary.BigEndian.PutUint16(buf[2:4], uint16(n))
		off := resumeHeaderSize
		for _, st := range states[:n] {
			binary.BigEndian.PutUint16(buf[off:off+2], st.StreamID)
			binary.BigEndian.PutUint64(buf[off+2:off+10], st.RxBytes)
			binary.BigEndian.PutUint64(buf[off+10:off+18], st.CreditIssued)
			buf[off+18] = st.Flags
			off += resumeEntrySize
		}
		frames = append(frames, Frame{Type: TypeResume, Payload: buf})
		states = states[n:]
		if final {
			return frames
		}
	}
}

// DecodeResume parses one TypeResume payload.
func DecodeResume(payload []byte) (states []ResumeStreamState, final bool, err error) {
	if len(payload) < resumeHeaderSize {
		return nil, false, fmt.Errorf("%w: resume payload too short", ErrInvalidPayload)
	}
	if payload[0] != ResumeVersion {
		return nil, false, fmt.Errorf("%w: resume version %d", ErrInvalidPayload, payload[0])
	}
	n := int(binary.BigEndian.Uint16(payload[2:4]))
	if len(payload) != resumeHeaderSize+n*resumeEntrySize {
		return nil, false, fmt.Errorf("%w: resume length %d for %d entries", ErrInvalidPayload, len(payload), n)
	}
	states = make([]ResumeStreamState, n)
	off := resumeHeaderSize
	for i := range states {
		states[i] = ResumeStreamState{
			StreamID:     binary.BigEndian.Uint16(payload[off : off+2]),
			RxBytes:      binary.BigEndian.Uint64(payload[off+2 : off+10]),
			CreditIssued: binary.BigEndian.Uint64(payload[off+10 : off+18]),
			Flags:        payload[off+18],
		}
		off += resumeEntrySize
	}
	return states, payload[1]&ResumeFlagFinal != 0, nil
}
