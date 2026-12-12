// Package proto implements the clean-room TX v1 binary wire protocol and credit flow control.
package proto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
)

const (
	// Magic is the 2-byte "TX" header magic value.
	Magic uint16 = 0x5458
	// Version is the TX v1 wire protocol version.
	Version uint8 = 1
	// HeaderSize is the fixed 12-byte big-endian frame header size.
	HeaderSize = 12
	// MaxPayloadBytes bounds frame payloads to 256 KiB.
	MaxPayloadBytes = 262144
	// InitialWindow is the default per-stream TCP flow-control credit window (256 KiB).
	InitialWindow uint32 = 262144
	// DefaultStreamWindow is the negotiated per-stream TCP window (2 MiB) for high-BDP 5G links.
	DefaultStreamWindow uint32 = 2 * 1024 * 1024
)

// Frame types for TX v1.
const (
	TypeHello       uint8 = 0x01
	TypeHelloAck    uint8 = 0x02
	TypePing        uint8 = 0x03
	TypePong        uint8 = 0x04
	TypeIPPacket    uint8 = 0x10
	TypeTCPOpen     uint8 = 0x20
	TypeTCPOpenAck  uint8 = 0x21
	TypeTCPData     uint8 = 0x22
	TypeTCPWindow   uint8 = 0x23
	TypeTCPClose    uint8 = 0x24
	TypeUDPDatagram uint8 = 0x30
	TypeICMPEcho    uint8 = 0x40
	TypeICMPReply   uint8 = 0x41
	TypeControl     uint8 = 0x50
	TypeStats       uint8 = 0x51
)

// Frame header flags.
const (
	FlagBatch uint16 = 0x0001
	FlagIPv6  uint16 = 0x0002
)

// TCP_CLOSE sub-flags.
const (
	TCPCloseFIN uint8 = 0x01
	TCPCloseRST uint8 = 0x02
)

// Address family tags carried inside binary L4/ICMP payloads.
const (
	AddrFamilyIPv4 uint8 = 4
	AddrFamilyIPv6 uint8 = 6
)

var (
	// ErrInvalidMagic indicates a frame header without the 0x5458 ("TX") magic.
	ErrInvalidMagic = errors.New("invalid TX frame magic")
	// ErrUnsupportedVersion indicates a TX protocol version other than Version.
	ErrUnsupportedVersion = errors.New("unsupported TX protocol version")
	// ErrPayloadTooLarge indicates a frame payload exceeding MaxPayloadBytes.
	ErrPayloadTooLarge = errors.New("TX frame payload exceeds maximum size")
	// ErrInvalidBatch indicates malformed length-prefixed packets inside a batched payload.
	ErrInvalidBatch = errors.New("invalid TX batch payload")
	// ErrInvalidPayload indicates a malformed typed frame payload.
	ErrInvalidPayload = errors.New("invalid TX frame payload")
)

// Frame represents a single TX v1 wire message.
type Frame struct {
	Type     uint8
	Flags    uint16
	StreamID uint16
	Payload  []byte
}

// EncodeFrame writes f to w with its 12-byte big-endian TX v1 header.
func EncodeFrame(w io.Writer, f Frame) error {
	if len(f.Payload) > MaxPayloadBytes {
		return fmt.Errorf("%w: %d > %d", ErrPayloadTooLarge, len(f.Payload), MaxPayloadBytes)
	}
	var hdr [HeaderSize]byte
	binary.BigEndian.PutUint16(hdr[0:2], Magic)
	hdr[2] = Version
	hdr[3] = f.Type
	binary.BigEndian.PutUint16(hdr[4:6], f.Flags)
	binary.BigEndian.PutUint16(hdr[6:8], f.StreamID)
	binary.BigEndian.PutUint32(hdr[8:12], uint32(len(f.Payload)))

	if err := writeFull(w, hdr[:]); err != nil {
		return err
	}
	if len(f.Payload) > 0 {
		if err := writeFull(w, f.Payload); err != nil {
			return err
		}
	}
	return nil
}

// DecodeFrame reads and validates a single TX v1 frame from r.
func DecodeFrame(r io.Reader) (Frame, error) {
	var hdr [HeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Frame{}, err
	}
	if magic := binary.BigEndian.Uint16(hdr[0:2]); magic != Magic {
		return Frame{}, fmt.Errorf("%w: 0x%04x", ErrInvalidMagic, magic)
	}
	if ver := hdr[2]; ver != Version {
		return Frame{}, fmt.Errorf("%w: %d", ErrUnsupportedVersion, ver)
	}
	length := binary.BigEndian.Uint32(hdr[8:12])
	if length > MaxPayloadBytes {
		return Frame{}, fmt.Errorf("%w: %d > %d", ErrPayloadTooLarge, length, MaxPayloadBytes)
	}

	var payload []byte
	if length > 0 {
		payload = make([]byte, length)
		if _, err := io.ReadFull(r, payload); err != nil {
			return Frame{}, err
		}
	}

	return Frame{
		Type:     hdr[3],
		Flags:    binary.BigEndian.Uint16(hdr[4:6]),
		StreamID: binary.BigEndian.Uint16(hdr[6:8]),
		Payload:  payload,
	}, nil
}

// PackBatch encodes multiple sub-packets as consecutive [uint16_be len][bytes] entries.
func PackBatch(pkts [][]byte) ([]byte, error) {
	total := 0
	for _, p := range pkts {
		if len(p) > math.MaxUint16 {
			return nil, fmt.Errorf("%w: sub-packet length %d exceeds uint16", ErrInvalidBatch, len(p))
		}
		total += 2 + len(p)
		if total > MaxPayloadBytes {
			return nil, fmt.Errorf("%w: %d > %d", ErrPayloadTooLarge, total, MaxPayloadBytes)
		}
	}
	out := make([]byte, 0, total)
	var lenBuf [2]byte
	for _, p := range pkts {
		binary.BigEndian.PutUint16(lenBuf[:], uint16(len(p)))
		out = append(out, lenBuf[:]...)
		out = append(out, p...)
	}
	return out, nil
}

// UnpackBatch decodes a batch payload produced by PackBatch.
func UnpackBatch(payload []byte) ([][]byte, error) {
	if len(payload) > MaxPayloadBytes {
		return nil, fmt.Errorf("%w: %d > %d", ErrPayloadTooLarge, len(payload), MaxPayloadBytes)
	}
	var pkts [][]byte
	off := 0
	for off < len(payload) {
		if len(payload)-off < 2 {
			return nil, fmt.Errorf("%w: truncated packet length at offset %d", ErrInvalidBatch, off)
		}
		pktLen := int(binary.BigEndian.Uint16(payload[off : off+2]))
		off += 2
		if len(payload)-off < pktLen {
			return nil, fmt.Errorf("%w: truncated packet body at offset %d (need %d, have %d)", ErrInvalidBatch, off, pktLen, len(payload)-off)
		}
		pkt := make([]byte, pktLen)
		copy(pkt, payload[off:off+pktLen])
		pkts = append(pkts, pkt)
		off += pktLen
	}
	return pkts, nil
}

// HelloPayload carries session negotiation metadata for HELLO and HELLO_ACK frames.
type HelloPayload struct {
	Version      uint8    `json:"version"`
	DeviceID     string   `json:"device_id,omitempty"`
	DeviceName   string   `json:"device_name,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	Mode         string   `json:"mode,omitempty"`
	IPv4         string   `json:"ipv4,omitempty"`
	IPv6         string   `json:"ipv6,omitempty"`
	MTU          int      `json:"mtu,omitempty"`
	DNS          []string `json:"dns,omitempty"`
	UserAgent    string   `json:"user_agent,omitempty"`
	Status       string   `json:"status,omitempty"`
	Error        string   `json:"error,omitempty"`
}

// EncodeHello builds a TypeHello or TypeHelloAck frame with JSON payload.
func EncodeHello(frameType uint8, p HelloPayload) (Frame, error) {
	if frameType != TypeHello && frameType != TypeHelloAck {
		return Frame{}, fmt.Errorf("%w: invalid hello frame type 0x%02x", ErrInvalidPayload, frameType)
	}
	if p.Version == 0 {
		p.Version = Version
	}
	return encodeJSONFrame(frameType, 0, p)
}

// DecodeHello decodes a HELLO or HELLO_ACK JSON payload.
func DecodeHello(payload []byte) (HelloPayload, error) {
	var p HelloPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return HelloPayload{}, fmt.Errorf("%w: %v", ErrInvalidPayload, err)
	}
	return p, nil
}

// EncodePing builds a TypePing or TypePong frame carrying an 8-byte monotonic timestamp.
func EncodePing(frameType uint8, timestampNS uint64) Frame {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], timestampNS)
	return Frame{
		Type:    frameType,
		Payload: buf[:],
	}
}

// DecodePing extracts the 8-byte monotonic timestamp from a PING or PONG payload.
func DecodePing(payload []byte) (uint64, error) {
	if len(payload) != 8 {
		return 0, fmt.Errorf("%w: ping payload length %d != 8", ErrInvalidPayload, len(payload))
	}
	return binary.BigEndian.Uint64(payload), nil
}

// TCPOpenPayload requests opening an outbound TCP stream on the peer.
type TCPOpenPayload struct {
	DstIP         netip.Addr
	DstPort       uint16
	InitialWindow uint32
}

// EncodeTCPOpen serializes a TypeTCPOpen frame, setting FlagIPv6 when DstIP is IPv6.
func EncodeTCPOpen(streamID uint16, p TCPOpenPayload) (Frame, error) {
	fam, addrBytes, isV6, err := encodeAddr(p.DstIP)
	if err != nil {
		return Frame{}, err
	}
	buf := make([]byte, 1+len(addrBytes)+2+4)
	buf[0] = fam
	copy(buf[1:], addrBytes)
	off := 1 + len(addrBytes)
	binary.BigEndian.PutUint16(buf[off:off+2], p.DstPort)
	binary.BigEndian.PutUint32(buf[off+2:off+6], p.InitialWindow)

	var flags uint16
	if isV6 {
		flags |= FlagIPv6
	}
	return Frame{
		Type:     TypeTCPOpen,
		Flags:    flags,
		StreamID: streamID,
		Payload:  buf,
	}, nil
}

// DecodeTCPOpen parses a TypeTCPOpen frame payload.
func DecodeTCPOpen(f Frame) (TCPOpenPayload, error) {
	ip, n, err := decodeAddr(f.Payload, f.Flags&FlagIPv6 != 0)
	if err != nil {
		return TCPOpenPayload{}, err
	}
	if len(f.Payload)-n != 6 {
		return TCPOpenPayload{}, fmt.Errorf("%w: tcp_open trailing bytes %d != 6", ErrInvalidPayload, len(f.Payload)-n)
	}
	return TCPOpenPayload{
		DstIP:         ip,
		DstPort:       binary.BigEndian.Uint16(f.Payload[n : n+2]),
		InitialWindow: binary.BigEndian.Uint32(f.Payload[n+2 : n+6]),
	}, nil
}

// TCPOpenAckPayload acknowledges a TCP_OPEN request.
type TCPOpenAckPayload struct {
	StatusCode    uint32
	InitialWindow uint32
}

// EncodeTCPOpenAck builds a TypeTCPOpenAck frame.
func EncodeTCPOpenAck(streamID uint16, p TCPOpenAckPayload) Frame {
	buf := make([]byte, 8)
	binary.BigEndian.PutUint32(buf[0:4], p.StatusCode)
	binary.BigEndian.PutUint32(buf[4:8], p.InitialWindow)
	return Frame{
		Type:     TypeTCPOpenAck,
		StreamID: streamID,
		Payload:  buf,
	}
}

// DecodeTCPOpenAck parses a TypeTCPOpenAck payload.
func DecodeTCPOpenAck(payload []byte) (TCPOpenAckPayload, error) {
	if len(payload) != 8 {
		return TCPOpenAckPayload{}, fmt.Errorf("%w: tcp_open_ack length %d != 8", ErrInvalidPayload, len(payload))
	}
	return TCPOpenAckPayload{
		StatusCode:    binary.BigEndian.Uint32(payload[0:4]),
		InitialWindow: binary.BigEndian.Uint32(payload[4:8]),
	}, nil
}

// EncodeTCPWindow builds a TypeTCPWindow credit replenishment frame.
func EncodeTCPWindow(streamID uint16, creditDelta uint32) Frame {
	buf := make([]byte, 4)
	binary.BigEndian.PutUint32(buf, creditDelta)
	return Frame{
		Type:     TypeTCPWindow,
		StreamID: streamID,
		Payload:  buf,
	}
}

// DecodeTCPWindow parses a TypeTCPWindow credit delta.
func DecodeTCPWindow(payload []byte) (uint32, error) {
	if len(payload) != 4 {
		return 0, fmt.Errorf("%w: tcp_window length %d != 4", ErrInvalidPayload, len(payload))
	}
	return binary.BigEndian.Uint32(payload), nil
}

// EncodeTCPClose builds a TypeTCPClose frame with FIN/RST close flags.
func EncodeTCPClose(streamID uint16, closeFlags uint8) Frame {
	return Frame{
		Type:     TypeTCPClose,
		StreamID: streamID,
		Payload:  []byte{closeFlags},
	}
}

// DecodeTCPClose parses the close flags from a TypeTCPClose payload.
func DecodeTCPClose(payload []byte) (uint8, error) {
	if len(payload) != 1 {
		return 0, fmt.Errorf("%w: tcp_close length %d != 1", ErrInvalidPayload, len(payload))
	}
	return payload[0], nil
}

// UDPDatagramPayload carries a multiplexed UDP datagram for Forward Tether NAT.
type UDPDatagramPayload struct {
	SrcPort uint16
	DstIP   netip.Addr
	DstPort uint16
	Data    []byte
}

// EncodeUDPDatagram serializes a TypeUDPDatagram frame.
func EncodeUDPDatagram(flowID uint16, p UDPDatagramPayload) (Frame, error) {
	fam, addrBytes, isV6, err := encodeAddr(p.DstIP)
	if err != nil {
		return Frame{}, err
	}
	hdrLen := 1 + 2 + len(addrBytes) + 2
	if hdrLen+len(p.Data) > MaxPayloadBytes {
		return Frame{}, fmt.Errorf("%w: %d > %d", ErrPayloadTooLarge, hdrLen+len(p.Data), MaxPayloadBytes)
	}
	buf := make([]byte, hdrLen+len(p.Data))
	buf[0] = fam
	binary.BigEndian.PutUint16(buf[1:3], p.SrcPort)
	copy(buf[3:], addrBytes)
	off := 3 + len(addrBytes)
	binary.BigEndian.PutUint16(buf[off:off+2], p.DstPort)
	copy(buf[off+2:], p.Data)

	var flags uint16
	if isV6 {
		flags |= FlagIPv6
	}
	return Frame{
		Type:     TypeUDPDatagram,
		Flags:    flags,
		StreamID: flowID,
		Payload:  buf,
	}, nil
}

// DecodeUDPDatagram parses a TypeUDPDatagram frame payload.
func DecodeUDPDatagram(f Frame) (UDPDatagramPayload, error) {
	if len(f.Payload) < 3 {
		return UDPDatagramPayload{}, fmt.Errorf("%w: udp payload too short", ErrInvalidPayload)
	}
	fam := f.Payload[0]
	srcPort := binary.BigEndian.Uint16(f.Payload[1:3])
	ip, n, err := decodeAddrWithFamily(fam, f.Payload[3:], f.Flags&FlagIPv6 != 0)
	if err != nil {
		return UDPDatagramPayload{}, err
	}
	rest := f.Payload[3+n:]
	if len(rest) < 2 {
		return UDPDatagramPayload{}, fmt.Errorf("%w: missing udp dst port", ErrInvalidPayload)
	}
	dstPort := binary.BigEndian.Uint16(rest[0:2])
	data := make([]byte, len(rest)-2)
	copy(data, rest[2:])
	return UDPDatagramPayload{
		SrcPort: srcPort,
		DstIP:   ip,
		DstPort: dstPort,
		Data:    data,
	}, nil
}

// ICMPPayload carries an ICMP echo request or reply relay message.
type ICMPPayload struct {
	DstIP      netip.Addr
	Identifier uint16
	Sequence   uint16
	Data       []byte
}

// EncodeICMP serializes a TypeICMPEcho or TypeICMPReply frame.
func EncodeICMP(frameType uint8, seqID uint16, p ICMPPayload) (Frame, error) {
	if frameType != TypeICMPEcho && frameType != TypeICMPReply {
		return Frame{}, fmt.Errorf("%w: invalid icmp frame type 0x%02x", ErrInvalidPayload, frameType)
	}
	fam, addrBytes, isV6, err := encodeAddr(p.DstIP)
	if err != nil {
		return Frame{}, err
	}
	hdrLen := 1 + len(addrBytes) + 4
	if hdrLen+len(p.Data) > MaxPayloadBytes {
		return Frame{}, fmt.Errorf("%w: %d > %d", ErrPayloadTooLarge, hdrLen+len(p.Data), MaxPayloadBytes)
	}
	buf := make([]byte, hdrLen+len(p.Data))
	buf[0] = fam
	copy(buf[1:], addrBytes)
	off := 1 + len(addrBytes)
	binary.BigEndian.PutUint16(buf[off:off+2], p.Identifier)
	binary.BigEndian.PutUint16(buf[off+2:off+4], p.Sequence)
	copy(buf[off+4:], p.Data)

	var flags uint16
	if isV6 {
		flags |= FlagIPv6
	}
	return Frame{
		Type:     frameType,
		Flags:    flags,
		StreamID: seqID,
		Payload:  buf,
	}, nil
}

// DecodeICMP parses a TypeICMPEcho or TypeICMPReply frame payload.
func DecodeICMP(f Frame) (ICMPPayload, error) {
	ip, n, err := decodeAddr(f.Payload, f.Flags&FlagIPv6 != 0)
	if err != nil {
		return ICMPPayload{}, err
	}
	rest := f.Payload[n:]
	if len(rest) < 4 {
		return ICMPPayload{}, fmt.Errorf("%w: missing icmp header fields", ErrInvalidPayload)
	}
	data := make([]byte, len(rest)-4)
	copy(data, rest[4:])
	return ICMPPayload{
		DstIP:      ip,
		Identifier: binary.BigEndian.Uint16(rest[0:2]),
		Sequence:   binary.BigEndian.Uint16(rest[2:4]),
		Data:       data,
	}, nil
}

// ControlPayload carries live session mode, MTU, and DNS reconfiguration commands.
type ControlPayload struct {
	Mode          string   `json:"mode,omitempty"`
	EnableForward *bool    `json:"enable_forward,omitempty"`
	EnableReverse *bool    `json:"enable_reverse,omitempty"`
	MTU           int      `json:"mtu,omitempty"`
	DNSServers    []string `json:"dns_servers,omitempty"`
	Status        string   `json:"status,omitempty"`
}

// EncodeControl builds a TypeControl frame with JSON payload.
func EncodeControl(p ControlPayload) (Frame, error) {
	return encodeJSONFrame(TypeControl, 0, p)
}

// DecodeControl parses a TypeControl JSON payload.
func DecodeControl(payload []byte) (ControlPayload, error) {
	var p ControlPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return ControlPayload{}, fmt.Errorf("%w: %v", ErrInvalidPayload, err)
	}
	return p, nil
}

// StatsPayload carries periodic Android companion telemetry snapshots.
type StatsPayload struct {
	BatteryPct   int    `json:"battery_pct"`
	ThermalState string `json:"thermal_state,omitempty"`
	NetworkType  string `json:"network_type,omitempty"`
	RxBytes      uint64 `json:"rx_bytes"`
	TxBytes      uint64 `json:"tx_bytes"`

	// Optional radio/battery telemetry (signal coach). Old peers omit these and old
	// daemons ignore them.
	Cell          *CellStats `json:"cell,omitempty"`
	BatteryTempC  *float64   `json:"battery_temp_c,omitempty"`
	Charging      *bool      `json:"charging,omitempty"`
	ThermalStatus *int       `json:"thermal_status,omitempty"` // PowerManager.THERMAL_STATUS_* 0..6
}

// CellStats is the phone's serving-cell radio quality as Android reports it
// (SignalStrength / CellInfo). Every field is optional: a phone without the
// location permission sends signal levels but no cell identity (PCI, band, ARFCN).
type CellStats struct {
	RAT     string `json:"rat,omitempty"`      // "lte", "nr", "wcdma", "gsm"
	NRState string `json:"nr_state,omitempty"` // "sa", "nsa", "nsa_restricted", "none"
	Carrier string `json:"carrier,omitempty"`
	Level   *int   `json:"level,omitempty"` // Android 0..4 bars
	// LTE (or the LTE anchor under 5G NSA).
	RSRP *int `json:"rsrp,omitempty"` // dBm
	RSRQ *int `json:"rsrq,omitempty"` // dB
	SINR *int `json:"sinr,omitempty"` // dB (RSSNR)
	RSSI *int `json:"rssi,omitempty"` // dBm
	// 5G NR (SS-*).
	NRRSRP *int `json:"nr_rsrp,omitempty"` // dBm
	NRRSRQ *int `json:"nr_rsrq,omitempty"` // dB
	NRSINR *int `json:"nr_sinr,omitempty"` // dB
	// Serving cell identity (needs ACCESS_FINE_LOCATION on the phone).
	Band   string `json:"band,omitempty"` // e.g. "n41", "b66"
	ARFCN  int    `json:"arfcn,omitempty"`
	PCI    *int   `json:"pci,omitempty"`
	CellID int64  `json:"cell_id,omitempty"`
	// Note explains missing data, e.g. "no_location_permission".
	Note string `json:"note,omitempty"`
}

// EncodeStats builds a TypeStats frame with JSON payload.
func EncodeStats(p StatsPayload) (Frame, error) {
	return encodeJSONFrame(TypeStats, 0, p)
}

// DecodeStats parses a TypeStats JSON payload.
func DecodeStats(payload []byte) (StatsPayload, error) {
	var p StatsPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return StatsPayload{}, fmt.Errorf("%w: %v", ErrInvalidPayload, err)
	}
	return p, nil
}

func encodeJSONFrame(frameType uint8, streamID uint16, v any) (Frame, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return Frame{}, fmt.Errorf("marshal frame 0x%02x: %w", frameType, err)
	}
	if len(raw) > MaxPayloadBytes {
		return Frame{}, fmt.Errorf("%w: %d > %d", ErrPayloadTooLarge, len(raw), MaxPayloadBytes)
	}
	return Frame{
		Type:     frameType,
		StreamID: streamID,
		Payload:  raw,
	}, nil
}

func encodeAddr(ip netip.Addr) (uint8, []byte, bool, error) {
	ip = ip.Unmap()
	if !ip.IsValid() {
		return 0, nil, false, fmt.Errorf("%w: invalid IP address", ErrInvalidPayload)
	}
	if ip.Is4() {
		a := ip.As4()
		return AddrFamilyIPv4, a[:], false, nil
	}
	a := ip.As16()
	return AddrFamilyIPv6, a[:], true, nil
}

func decodeAddr(data []byte, flagV6 bool) (netip.Addr, int, error) {
	if len(data) < 1 {
		return netip.Addr{}, 0, fmt.Errorf("%w: missing address family", ErrInvalidPayload)
	}
	ip, n, err := decodeAddrWithFamily(data[0], data[1:], flagV6)
	if err != nil {
		return netip.Addr{}, 0, err
	}
	return ip, 1 + n, nil
}

func decodeAddrWithFamily(fam uint8, addrData []byte, flagV6 bool) (netip.Addr, int, error) {
	switch fam {
	case AddrFamilyIPv4:
		if flagV6 {
			return netip.Addr{}, 0, fmt.Errorf("%w: address family IPv4 conflicts with FlagIPv6", ErrInvalidPayload)
		}
		if len(addrData) < 4 {
			return netip.Addr{}, 0, fmt.Errorf("%w: truncated IPv4 address", ErrInvalidPayload)
		}
		return netip.AddrFrom4([4]byte(addrData[:4])), 4, nil
	case AddrFamilyIPv6:
		if len(addrData) < 16 {
			return netip.Addr{}, 0, fmt.Errorf("%w: truncated IPv6 address", ErrInvalidPayload)
		}
		return netip.AddrFrom16([16]byte(addrData[:16])), 16, nil
	default:
		return netip.Addr{}, 0, fmt.Errorf("%w: unknown address family %d", ErrInvalidPayload, fam)
	}
}

func writeFull(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}
