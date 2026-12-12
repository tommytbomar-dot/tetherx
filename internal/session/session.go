// Package session implements the TX v1 multiplexed per-device session engine
// and multi-device primary/failover + virtual LAN manager.
package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/transport"
)

const (
	defaultKeepaliveInterval = 2 * time.Second
	defaultDeadTimeout       = 6 * time.Second
	defaultHandshakeTimeout  = 5 * time.Second
	defaultMTU               = 1500
	defaultMode              = "both"

	ctrlQueueSize = 256
	udpQueueSize  = 512
	dataQueueSize = 1024
	maxTCPChunk   = 64 * 1024
	ackThreshold  = 256 * 1024
	minDrainAck   = 32 * 1024
	maxBatchBytes = 64 * 1024
	maxBatchCount = 32

	// DefaultMobileUserAgent is used to mask desktop HTTP User-Agents when the
	// connected Android companion has not advertised its WebView User-Agent yet.
	DefaultMobileUserAgent = "Mozilla/5.0 (Linux; Android 15; Pixel) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Mobile Safari/537.36"
)

var (
	// ErrDeadLink indicates the peer stopped responding to keepalives within DeadTimeout.
	ErrDeadLink = errors.New("session: dead link timeout")
	// ErrSessionClosed indicates the session was closed locally or by transport EOF.
	ErrSessionClosed = errors.New("session: closed")
	// ErrHandshakeFailed indicates the TX v1 HELLO/HELLO_ACK negotiation failed.
	ErrHandshakeFailed = errors.New("session: handshake failed")
	// ErrStreamClosed indicates a multiplexed TCP stream is closed.
	ErrStreamClosed = errors.New("session: stream closed")
	// ErrStreamRefused indicates the peer rejected TCP_OPEN with a non-zero status code.
	ErrStreamRefused = errors.New("session: stream open refused")
	// ErrUnsupportedMode indicates an unrecognized TetherX session mode.
	ErrUnsupportedMode = errors.New("session: unsupported mode")
)

// ControlMsg carries live session mode, MTU, and DNS reconfiguration payloads.
type ControlMsg = proto.ControlPayload

// Options configures a Session over a transport.Link.
type Options struct {
	DeviceID          string
	DeviceName        string
	Capabilities      []string
	Mode              string
	IPv4              netip.Addr
	IPv6              netip.Addr
	MTU               int
	DNS               []string
	KeepaliveInterval time.Duration
	DeadTimeout       time.Duration
	HandshakeTimeout  time.Duration
	// Resume and ResumeVault configure session resume (docs/session-resume.md). The
	// vault is shared by all sessions of a daemon (see resume_session.go).
	Resume      ResumeConfig
	ResumeVault *ResumeVault

	// resumeClient makes this Session play the phone's role in resume (present
	// resumeClientToken in HELLO, learn the outcome from HELLO_ACK). Tests only.
	resumeClient      bool
	resumeClientToken string
}

// Snapshot captures a point-in-time telemetry view of a Session.
type Snapshot struct {
	Serial         string              `json:"serial"`
	DeviceID       string              `json:"device_id"`
	DeviceName     string              `json:"device_name"`
	Transport      transport.Kind      `json:"transport"`
	Mode           string              `json:"mode"`
	Capabilities   []string            `json:"capabilities,omitempty"`
	Status         string              `json:"status,omitempty"`
	IPv4           netip.Addr          `json:"ipv4,omitempty"`
	IPv6           netip.Addr          `json:"ipv6,omitempty"`
	MTU            int                 `json:"mtu"`
	Connected      bool                `json:"connected"`
	RTT            time.Duration       `json:"rtt_ns"`
	RTTMs          float64             `json:"rtt_ms"`
	RxBytes        uint64              `json:"rx_bytes"`
	TxBytes        uint64              `json:"tx_bytes"`
	RxFrames       uint64              `json:"rx_frames"`
	TxFrames       uint64              `json:"tx_frames"`
	DroppedPackets uint64              `json:"dropped_packets"`
	ActiveStreams  int                 `json:"active_streams"`
	LastPong       time.Time           `json:"last_pong,omitempty"`
	PeerStats      *proto.StatsPayload `json:"peer_stats,omitempty"`
}

// Session multiplexes TX v1 frames over a single transport.Link.
type Session struct {
	link      transport.Link
	opts      Options
	serial    string
	startTime time.Time

	ctrlCh chan proto.Frame
	udpCh  chan proto.Frame
	dataCh chan proto.Frame
	// sched queues TCP stream frames (DATA + FIN) per stream, served fairly (sched.go).
	sched *streamSched

	readyCh chan struct{}
	doneCh  chan struct{}

	mu                   sync.RWMutex
	started              bool
	connected            bool
	closed               bool
	stopErr              error
	mode                 string
	pendingModeTarget    string
	deviceID             string
	deviceName           string
	capabilities         []string
	status               string
	peerUserAgent        string
	ipv4                 netip.Addr
	ipv6                 netip.Addr
	mtu                  int
	rtt                  time.Duration
	minRTT               time.Duration   // lowest PONG RTT seen (sizes receive credit)
	rxRate               rxRateEstimator // TCP_DATA receive rate (sizes receive credit)
	lastPong             time.Time
	lastActivityUnixNano atomic.Int64
	peerStats            *proto.StatsPayload
	peerStatsHook        func(name string, st proto.StatsPayload) // signal coach (manager)

	inboundIPHandler func([]byte)
	udpHandler       func(flowID uint16, pkt proto.UDPDatagramPayload)
	controlHandler   func(ControlMsg)
	tcpOpenHandler   func(conn net.Conn, dst netip.AddrPort) error
	onCloseCallbacks []func()

	streamsMu    sync.Mutex
	nextStreamID uint16
	streams      map[uint16]*tcpStream
	openWaiters  map[uint16]openWaiter

	icmpMu      sync.Mutex
	nextICMPID  uint16
	icmpWaiters map[uint16]chan proto.ICMPPayload

	udpFlowMu       sync.Mutex
	nextUDP         uint16
	udpFlows        map[udpFlowKey]uint16
	nextDynUDP      uint16
	udpFlowHandlers map[uint16]func(flowID uint16, pkt proto.UDPDatagramPayload)

	pingMu    sync.Mutex
	pending   map[uint64]time.Time
	pingOrder []uint64

	winMu      sync.Mutex
	winPending map[uint16]*tcpStream
	winNotify  chan struct{}

	res sessionResume

	rxBytes        atomic.Uint64
	txBytes        atomic.Uint64
	rxFrames       atomic.Uint64
	txFrames       atomic.Uint64
	droppedPackets atomic.Uint64
}

type udpFlowKey struct {
	srcPort uint16
	dst     netip.AddrPort
}

type openWaiter struct {
	dst   netip.AddrPort
	ch    chan openAckResult
	rxWin uint32 // receive window advertised in TCP_OPEN
}

type openAckResult struct {
	stream *tcpStream
	ack    proto.TCPOpenAckPayload
	err    error
}

// New constructs a multiplexed TX v1 Session over link with cfg defaults applied.
func New(link transport.Link, cfg Options) *Session {
	if cfg.KeepaliveInterval <= 0 {
		cfg.KeepaliveInterval = defaultKeepaliveInterval
	}
	if cfg.DeadTimeout <= 0 {
		if cfg.KeepaliveInterval == defaultKeepaliveInterval {
			cfg.DeadTimeout = defaultDeadTimeout
		} else {
			cfg.DeadTimeout = 3 * cfg.KeepaliveInterval
		}
	}
	if cfg.HandshakeTimeout <= 0 {
		cfg.HandshakeTimeout = defaultHandshakeTimeout
	}
	if cfg.MTU <= 0 {
		cfg.MTU = defaultMTU
	}
	if cfg.Mode == "" {
		cfg.Mode = defaultMode
	}
	if len(cfg.Capabilities) == 0 {
		cfg.Capabilities = []string{"forward", "reverse", "lan", "ipv6"}
	} else {
		cfg.Capabilities = slices.Clone(cfg.Capabilities)
	}
	if len(cfg.DNS) > 0 {
		cfg.DNS = slices.Clone(cfg.DNS)
	}

	var serial string
	if link != nil {
		serial = link.Serial()
	}
	if serial == "" {
		serial = cfg.DeviceID
	}
	deviceID := cfg.DeviceID
	if deviceID == "" {
		deviceID = serial
	}

	return &Session{
		link:            link,
		opts:            cfg,
		serial:          serial,
		startTime:       time.Now(),
		ctrlCh:          make(chan proto.Frame, ctrlQueueSize),
		udpCh:           make(chan proto.Frame, udpQueueSize),
		dataCh:          make(chan proto.Frame, dataQueueSize),
		sched:           newStreamSched(sendQueueBytes),
		readyCh:         make(chan struct{}),
		doneCh:          make(chan struct{}),
		mode:            cfg.Mode,
		deviceID:        deviceID,
		deviceName:      cfg.DeviceName,
		capabilities:    slices.Clone(cfg.Capabilities),
		ipv4:            cfg.IPv4.Unmap(),
		ipv6:            cfg.IPv6.Unmap(),
		mtu:             cfg.MTU,
		nextStreamID:    1,
		streams:         make(map[uint16]*tcpStream),
		openWaiters:     make(map[uint16]openWaiter),
		nextICMPID:      1,
		icmpWaiters:     make(map[uint16]chan proto.ICMPPayload),
		nextUDP:         1,
		udpFlows:        make(map[udpFlowKey]uint16),
		nextDynUDP:      0x8000,
		udpFlowHandlers: make(map[uint16]func(flowID uint16, pkt proto.UDPDatagramPayload)),
		pending:         make(map[uint64]time.Time),
		winPending:      make(map[uint16]*tcpStream),
		winNotify:       make(chan struct{}, 1),
	}
}

// Serial returns the transport serial identifier for this session.
func (s *Session) Serial() string { return s.serial }

// DeviceID returns the negotiated device identifier.
func (s *Session) DeviceID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.deviceID
}

// IPv4 returns the session's assigned virtual LAN IPv4 address.
func (s *Session) IPv4() netip.Addr {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ipv4
}

// IPv6 returns the session's assigned virtual LAN IPv6 address.
func (s *Session) IPv6() netip.Addr {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ipv6
}

func (s *Session) setAssignedIPs(v4, v6 netip.Addr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v4.IsValid() {
		s.ipv4 = v4.Unmap()
	}
	if v6.IsValid() {
		s.ipv6 = v6.Unmap()
	}
}

// CanForward reports whether this session permits Forward Tether traffic.
func (s *Session) CanForward() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return false
	}
	return s.mode == "both" || s.mode == "forward"
}

// CanReverse reports whether this session permits Reverse Tether traffic.
func (s *Session) CanReverse() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return false
	}
	return s.mode == "both" || s.mode == "reverse"
}

// CanLAN reports whether this session participates in Virtual LAN routing.
func (s *Session) CanLAN() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.closed
}

// IsClosed reports whether the session has closed or terminated.
func (s *Session) IsClosed() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.closed
}

// Done returns a channel that closes when the session terminates.
func (s *Session) Done() <-chan struct{} {
	return s.doneCh
}

func (s *Session) addOnClose(fn func()) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	alreadyClosed := s.closed
	if !alreadyClosed {
		s.onCloseCallbacks = append(s.onCloseCallbacks, fn)
	}
	s.mu.Unlock()
	if alreadyClosed {
		fn()
	}
}

// Start runs the TX v1 handshake, single writer goroutine, keepalive watchdog, and frame reader
// until ctx is canceled, the link closes, or DeadTimeout triggers ErrDeadLink.
func (s *Session) Start(ctx context.Context) error {
	if s.link == nil {
		return errors.New("session: nil transport link")
	}

	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("session: already started")
	}
	if s.closed {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	s.started = true
	s.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.writerLoop()
	}()

	stopCancel := context.AfterFunc(ctx, func() {
		s.shutdown(ctx.Err())
	})
	defer stopCancel()

	if err := s.performHandshake(ctx); err != nil {
		s.shutdown(err)
		wg.Wait()
		return s.terminalErr(ctx)
	}

	s.mu.Lock()
	s.connected = true
	s.mu.Unlock()
	s.lastActivityUnixNano.Store(time.Now().UnixNano())
	s.startResumeExchange(ctx)
	close(s.readyCh)

	wg.Add(1)
	go func() {
		defer wg.Done()
		s.keepaliveLoop()
	}()

	readErr := s.readLoop()
	s.shutdown(readErr)
	wg.Wait()
	return s.terminalErr(ctx)
}

func (s *Session) terminalErr(ctx context.Context) error {
	s.mu.RLock()
	err := s.stopErr
	s.mu.RUnlock()
	if err != nil {
		return err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return ErrSessionClosed
}

// Close closes the session and its underlying transport link.
func (s *Session) Close() error {
	s.shutdown(ErrSessionClosed)
	return nil
}

func (s *Session) shutdown(err error) {
	if err == nil {
		err = ErrSessionClosed
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.connected = false
	if s.stopErr == nil {
		s.stopErr = err
	}
	termErr := s.stopErr
	callbacks := slices.Clone(s.onCloseCallbacks)
	s.onCloseCallbacks = nil
	s.mu.Unlock()

	// Parking happens before doneCh closes, so a stream blocked on doneCh always
	// sees its parked state when it wakes.
	parked := s.parkForResume(termErr)
	close(s.doneCh)
	if s.link != nil {
		_ = s.link.Close()
	}
	s.failWaitersAndStreams(termErr)
	if parked != nil {
		s.vaultParked(parked)
	}
	for _, fn := range callbacks {
		fn()
	}
}

func (s *Session) failWaitersAndStreams(err error) {
	s.streamsMu.Lock()
	waiters := make([]openWaiter, 0, len(s.openWaiters))
	for id, w := range s.openWaiters {
		waiters = append(waiters, w)
		delete(s.openWaiters, id)
	}
	streams := make([]*tcpStream, 0, len(s.streams))
	for id, st := range s.streams {
		streams = append(streams, st)
		delete(s.streams, id)
	}
	s.streamsMu.Unlock()

	for _, w := range waiters {
		select {
		case w.ch <- openAckResult{err: err}:
		default:
		}
	}
	for _, st := range streams {
		st.forceClose(err)
	}

	s.icmpMu.Lock()
	icmpWaiters := make([]chan proto.ICMPPayload, 0, len(s.icmpWaiters))
	for id, ch := range s.icmpWaiters {
		icmpWaiters = append(icmpWaiters, ch)
		delete(s.icmpWaiters, id)
	}
	s.icmpMu.Unlock()
	for _, ch := range icmpWaiters {
		close(ch)
	}

	s.udpFlowMu.Lock()
	clear(s.udpFlowHandlers)
	s.udpFlowMu.Unlock()
}

func (s *Session) performHandshake(ctx context.Context) error {
	s.mu.RLock()
	hello := proto.HelloPayload{
		Version:      proto.Version,
		DeviceID:     s.deviceID,
		DeviceName:   s.deviceName,
		Capabilities: slices.Clone(s.capabilities),
		Mode:         s.mode,
		MTU:          s.mtu,
		DNS:          slices.Clone(s.opts.DNS),
	}
	if s.ipv4.IsValid() {
		hello.IPv4 = s.ipv4.String()
	}
	if s.ipv6.IsValid() {
		hello.IPv6 = s.ipv6.String()
	}
	s.mu.RUnlock()

	frame, err := s.resumeHelloFrame(hello)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrHandshakeFailed, err)
	}
	if err := s.enqueueCtrl(ctx, frame); err != nil {
		return fmt.Errorf("%w: send hello: %v", ErrHandshakeFailed, err)
	}

	hsCtx, hsCancel := context.WithTimeout(ctx, s.opts.HandshakeTimeout)
	defer hsCancel()
	stopHS := context.AfterFunc(hsCtx, func() {
		if s.link != nil {
			_ = s.link.Close()
		}
	})
	defer stopHS()

	for {
		f, err := proto.DecodeFrame(s.link)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if hsCtx.Err() != nil {
				return fmt.Errorf("%w: %v", ErrHandshakeFailed, hsCtx.Err())
			}
			return fmt.Errorf("%w: %v", ErrHandshakeFailed, err)
		}
		s.rxFrames.Add(1)
		s.rxBytes.Add(uint64(proto.HeaderSize + len(f.Payload)))

		switch f.Type {
		case proto.TypeHello:
			peerHello, err := proto.DecodeHello(f.Payload)
			if err != nil {
				return fmt.Errorf("%w: decode peer hello: %v", ErrHandshakeFailed, err)
			}
			if peerHello.Version != 0 && peerHello.Version != proto.Version {
				return fmt.Errorf("%w: unsupported peer version %d", ErrHandshakeFailed, peerHello.Version)
			}
			s.applyPeerHello(peerHello)
			var ackFrame proto.Frame
			if rh, ok := s.resumeOnPeerHello(peerHello, f.Payload); ok {
				ackFrame, err = proto.EncodeHelloWithResume(proto.TypeHelloAck, s.buildHelloAck(), rh)
			} else {
				ackFrame, err = proto.EncodeHello(proto.TypeHelloAck, s.buildHelloAck())
			}
			if err != nil {
				return fmt.Errorf("%w: encode hello ack: %v", ErrHandshakeFailed, err)
			}
			if err := s.enqueueCtrl(hsCtx, ackFrame); err != nil {
				return fmt.Errorf("%w: send hello ack: %v", ErrHandshakeFailed, err)
			}
		case proto.TypeHelloAck:
			ack, err := proto.DecodeHello(f.Payload)
			if err != nil {
				return fmt.Errorf("%w: decode hello ack: %v", ErrHandshakeFailed, err)
			}
			if ack.Version != 0 && ack.Version != proto.Version {
				return fmt.Errorf("%w: unsupported peer version %d", ErrHandshakeFailed, ack.Version)
			}
			if ack.Error != "" || ack.Status == "error" || ack.Status == "rejected" {
				return fmt.Errorf("%w: peer rejected (%s %s)", ErrHandshakeFailed, ack.Status, ack.Error)
			}
			s.applyPeerHello(ack)
			s.resumeOnHelloAck(ack, f.Payload)
			return nil
		case proto.TypeResume:
			s.res.mu.Lock()
			s.res.early = append(s.res.early, f)
			s.res.mu.Unlock()
		case proto.TypePing:
			ts, err := proto.DecodePing(f.Payload)
			if err == nil {
				_ = s.enqueueCtrlNonBlock(proto.EncodePing(proto.TypePong, ts))
			}
		}
	}
}

func (s *Session) applyPeerHello(p proto.HelloPayload) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.DeviceID != "" && s.deviceID == "" {
		s.deviceID = p.DeviceID
	}
	if p.DeviceName != "" {
		s.deviceName = p.DeviceName
	}
	if len(p.Capabilities) > 0 {
		s.capabilities = slices.Clone(p.Capabilities)
	}
	if p.Status != "" {
		s.status = p.Status
	}
	if ua := strings.TrimSpace(p.UserAgent); ua != "" {
		s.peerUserAgent = ua
	}
	if !s.ipv4.IsValid() && p.IPv4 != "" {
		if addr, err := netip.ParseAddr(p.IPv4); err == nil {
			s.ipv4 = addr.Unmap()
		}
	}
	if !s.ipv6.IsValid() && p.IPv6 != "" {
		if addr, err := netip.ParseAddr(p.IPv6); err == nil {
			s.ipv6 = addr.Unmap()
		}
	}
	if p.MTU > 0 && s.mtu == 0 {
		s.mtu = p.MTU
	}
}

func (s *Session) buildHelloAck() proto.HelloPayload {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ack := proto.HelloPayload{
		Version:      proto.Version,
		DeviceID:     s.deviceID,
		DeviceName:   s.deviceName,
		Capabilities: slices.Clone(s.capabilities),
		Mode:         s.mode,
		MTU:          s.mtu,
		DNS:          slices.Clone(s.opts.DNS),
		Status:       "ok",
	}
	// The ack echoes the peer's capabilities; never echo "resume" back unless this side
	// negotiated it, or a new phone would believe the daemon supports it.
	if !s.resumeActive() || s.opts.resumeClient {
		ack.Capabilities = slices.DeleteFunc(ack.Capabilities, func(c string) bool { return c == proto.CapResume })
	}
	if s.ipv4.IsValid() {
		ack.IPv4 = s.ipv4.String()
	}
	if s.ipv6.IsValid() {
		ack.IPv6 = s.ipv6.String()
	}
	return ack
}

// PeerUserAgent returns the peer's advertised mobile User-Agent, or DefaultMobileUserAgent if unavailable.
func (s *Session) PeerUserAgent() string {
	if s == nil {
		return DefaultMobileUserAgent
	}
	s.mu.RLock()
	ua := s.peerUserAgent
	s.mu.RUnlock()
	if ua == "" {
		return DefaultMobileUserAgent
	}
	return ua
}

func (s *Session) writerLoop() {
	bw := bufio.NewWriterSize(s.link, 256*1024)
	var buf bytes.Buffer
	flushIfDirty := func() error {
		if bw.Buffered() > 0 {
			return bw.Flush()
		}
		return nil
	}
	// takeData pulls one IP/ICMP frame (coalescing queued IP packets).
	takeData := func(f proto.Frame) proto.Frame {
		if f.Type == proto.TypeIPPacket && f.Flags&proto.FlagBatch == 0 {
			f = s.coalesceIPPackets(bw, &buf, f)
		}
		return f
	}
	preferIP := false
	for {
		var f proto.Frame
		have, urgent := false, false
		select {
		case <-s.doneCh:
			return
		case <-s.winNotify:
			if err := s.flushPendingWindows(bw, &buf); err != nil {
				s.shutdown(err)
				return
			}
			if err := flushIfDirty(); err != nil {
				s.shutdown(err)
				return
			}
			continue
		case f = <-s.ctrlCh:
			have, urgent = true, true
		default:
		}
		if !have {
			select {
			case f = <-s.udpCh:
				have, urgent = true, true
			default:
			}
		}
		if !have && s.sched.hasPriority() {
			f, urgent, have = s.sched.dequeue(s.otherPending())
		}
		if !have {
			// Bulk: alternate between the IP/ICMP queue and the stream DRR.
			if preferIP {
				select {
				case f = <-s.dataCh:
					f, have = takeData(f), true
				default:
				}
			}
			if !have {
				f, urgent, have = s.sched.dequeue(s.otherPending())
			}
			if !have && !preferIP {
				select {
				case f = <-s.dataCh:
					f, have = takeData(f), true
				default:
				}
			}
			preferIP = !preferIP
		}
		if !have {
			if err := flushIfDirty(); err != nil {
				s.shutdown(err)
				return
			}
			select {
			case <-s.doneCh:
				return
			case <-s.winNotify:
				if err := s.flushPendingWindows(bw, &buf); err != nil {
					s.shutdown(err)
					return
				}
				if err := flushIfDirty(); err != nil {
					s.shutdown(err)
					return
				}
				continue
			case <-s.sched.ready:
				continue
			case f = <-s.ctrlCh:
				urgent = true
			case f = <-s.udpCh:
				urgent = true
			case f = <-s.dataCh:
				f = takeData(f)
			}
		}

		if err := s.writeSingleFrame(bw, &buf, f); err != nil {
			s.shutdown(err)
			return
		}
		if urgent || bw.Buffered() >= writerFlushBytes {
			if err := bw.Flush(); err != nil {
				s.shutdown(err)
				return
			}
		}
	}
}

// otherPending reports whether non-stream frames are waiting behind the scheduler.
func (s *Session) otherPending() bool {
	return len(s.ctrlCh) > 0 || len(s.udpCh) > 0 || len(s.dataCh) > 0
}

// enqueueStream queues a TCP_DATA or stream FIN frame on the fair scheduler,
// waiting (with ctxFn's context) while the per-link byte budget is used up.
func (s *Session) enqueueStream(ctxFn func() context.Context, f proto.Frame) error {
	select {
	case <-s.doneCh:
		return s.closeErr()
	default:
	}
	if err := s.sched.enqueue(ctxFn, s.doneCh, f); err != nil {
		if errors.Is(err, ErrSessionClosed) {
			return s.closeErr()
		}
		return err
	}
	return nil
}

func (s *Session) queueWindowAck(st *tcpStream, delta uint32) {
	if delta == 0 {
		return
	}
	st.pendingAck.Add(delta)
	s.winMu.Lock()
	if s.winPending == nil {
		s.winPending = make(map[uint16]*tcpStream)
	}
	s.winPending[st.id] = st
	s.winMu.Unlock()

	select {
	case s.winNotify <- struct{}{}:
	default:
	}
}

func (s *Session) flushPendingWindows(w io.Writer, buf *bytes.Buffer) error {
	s.winMu.Lock()
	if len(s.winPending) == 0 {
		s.winMu.Unlock()
		return nil
	}
	streams := make([]*tcpStream, 0, len(s.winPending))
	for id, st := range s.winPending {
		streams = append(streams, st)
		delete(s.winPending, id)
	}
	s.winMu.Unlock()

	for _, st := range streams {
		delta := st.pendingAck.Swap(0)
		if delta == 0 || st.isReadClosed() {
			continue
		}
		if st.sess() != s {
			// Stream moved to a resumed session; that session issues the credit.
			st.pendingAck.Add(delta)
			continue
		}
		if st.rs != nil {
			// Counted as issued even if the write fails: RESUME restores lost credit.
			st.rs.onCreditIssued(delta)
		}
		if err := s.writeSingleFrame(w, buf, proto.EncodeTCPWindow(st.id, delta)); err != nil {
			return err
		}
	}
	return nil
}

// coalesceIPPackets opportunistically packs immediately-queued IP_PACKET frames into a single
// FlagBatch frame without introducing artificial latency when the queue has a single packet.
func (s *Session) coalesceIPPackets(w io.Writer, buf *bytes.Buffer, first proto.Frame) proto.Frame {
	if len(s.dataCh) == 0 || len(first.Payload) > maxBatchBytes {
		return first
	}
	pkts := [][]byte{first.Payload}
	total := 2 + len(first.Payload)

	var deferred *proto.Frame
	for len(pkts) < maxBatchCount {
		select {
		case next := <-s.dataCh:
			if next.Type != proto.TypeIPPacket || next.Flags&proto.FlagBatch != 0 || total+2+len(next.Payload) > maxBatchBytes {
				deferred = &next
			} else {
				pkts = append(pkts, next.Payload)
				total += 2 + len(next.Payload)
				continue
			}
		default:
		}
		break
	}

	var batched proto.Frame
	if len(pkts) == 1 {
		batched = first
	} else {
		packed, err := proto.PackBatch(pkts)
		if err != nil {
			batched = first
			// Re-queue dropped items? PackBatch only fails if > MaxPayloadBytes, which total guards against.
		} else {
			batched = proto.Frame{
				Type:    proto.TypeIPPacket,
				Flags:   proto.FlagBatch,
				Payload: packed,
			}
		}
	}

	if deferred != nil {
		if err := s.writeSingleFrame(w, buf, batched); err != nil {
			s.shutdown(err)
			return *deferred
		}
		return *deferred
	}
	return batched
}

func (s *Session) writeSingleFrame(w io.Writer, buf *bytes.Buffer, f proto.Frame) error {
	buf.Reset()
	if err := proto.EncodeFrame(buf, f); err != nil {
		return err
	}
	raw := buf.Bytes()
	if err := writeFull(w, raw); err != nil {
		return err
	}
	s.txFrames.Add(1)
	s.txBytes.Add(uint64(len(raw)))
	return nil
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

func (s *Session) keepaliveLoop() {
	pingTicker := time.NewTicker(s.opts.KeepaliveInterval)
	defer pingTicker.Stop()

	// The dead-link watchdog is one timer armed for the moment the link would go
	// dead (last activity + DeadTimeout) instead of a 500 ms poll: same detection
	// time, ~12x fewer wakeups per session on an idle link.
	watch := time.NewTimer(s.deadWatchDelay())
	defer watch.Stop()

	for {
		select {
		case <-s.doneCh:
			return
		case <-pingTicker.C:
			ts := uint64(time.Since(s.startTime).Nanoseconds()) + 1
			s.recordPingSent(ts)
			_ = s.enqueueCtrlNonBlock(proto.EncodePing(proto.TypePing, ts))
			s.sendResumeAcks()
		case <-watch.C:
			d := s.deadWatchDelay()
			if d <= 0 {
				s.shutdown(ErrDeadLink)
				return
			}
			watch.Reset(d)
		}
	}
}

// deadWatchDelay returns how long until the link counts as dead (<= 0: already dead).
func (s *Session) deadWatchDelay() time.Duration {
	lastNano := s.lastActivityUnixNano.Load()
	d := s.opts.DeadTimeout - time.Since(time.Unix(0, lastNano))
	if d > 0 && d < 5*time.Millisecond {
		d = 5 * time.Millisecond
	}
	return d
}

func (s *Session) recordPingSent(ts uint64) {
	s.pingMu.Lock()
	defer s.pingMu.Unlock()
	s.pending[ts] = time.Now()
	s.pingOrder = append(s.pingOrder, ts)
	if len(s.pingOrder) > 64 {
		oldest := s.pingOrder[0]
		s.pingOrder = s.pingOrder[1:]
		delete(s.pending, oldest)
	}
}

func (s *Session) readLoop() error {
	br := bufio.NewReaderSize(s.link, 256*1024)
	for {
		f, err := proto.DecodeFrame(br)
		if err != nil {
			return err
		}
		s.rxFrames.Add(1)
		s.rxBytes.Add(uint64(proto.HeaderSize + len(f.Payload)))
		s.lastActivityUnixNano.Store(time.Now().UnixNano())

		s.dispatchFrame(f)
	}
}

func (s *Session) dispatchFrame(f proto.Frame) {
	switch f.Type {
	case proto.TypePing:
		ts, err := proto.DecodePing(f.Payload)
		if err == nil {
			_ = s.enqueueCtrlNonBlock(proto.EncodePing(proto.TypePong, ts))
		}
	case proto.TypePong:
		ts, err := proto.DecodePing(f.Payload)
		if err == nil {
			now := time.Now()
			s.pingMu.Lock()
			sentAt, ok := s.pending[ts]
			if ok {
				delete(s.pending, ts)
			}
			s.pingMu.Unlock()

			s.mu.Lock()
			s.lastPong = now
			if ok {
				s.rtt = now.Sub(sentAt)
				s.noteRTTLocked(s.rtt)
			}
			s.mu.Unlock()
		}
	case proto.TypeIPPacket:
		s.mu.RLock()
		fn := s.inboundIPHandler
		s.mu.RUnlock()
		if fn == nil {
			return
		}
		if f.Flags&proto.FlagBatch != 0 {
			pkts, err := proto.UnpackBatch(f.Payload)
			if err != nil {
				return
			}
			for _, pkt := range pkts {
				fn(pkt)
			}
			return
		}
		fn(f.Payload)
	case proto.TypeTCPOpen:
		s.handleIncomingTCPOpen(f)
	case proto.TypeTCPOpenAck:
		ack, err := proto.DecodeTCPOpenAck(f.Payload)
		s.streamsMu.Lock()
		waiter, ok := s.openWaiters[f.StreamID]
		if ok {
			delete(s.openWaiters, f.StreamID)
		}
		var st *tcpStream
		if ok && err == nil && ack.StatusCode == 0 && !s.IsClosed() {
			initWin := ack.InitialWindow
			if initWin == 0 {
				initWin = proto.InitialWindow
			}
			st = newTCPStream(s, f.StreamID, waiter.dst, initWin)
			st.setRecvWindow(waiter.rxWin)
			s.streams[f.StreamID] = st
		}
		s.streamsMu.Unlock()
		if ok {
			if err != nil {
				waiter.ch <- openAckResult{err: err}
			} else {
				waiter.ch <- openAckResult{stream: st, ack: ack}
			}
		}
	case proto.TypeTCPData:
		s.streamsMu.Lock()
		st := s.streams[f.StreamID]
		s.streamsMu.Unlock()
		s.rxRate.add(time.Now(), len(f.Payload))
		if st != nil {
			st.pushRX(f.Payload)
		} else if f.StreamID != 0 {
			_ = s.enqueueCtrlNonBlock(proto.EncodeTCPClose(f.StreamID, proto.TCPCloseRST))
		}
	case proto.TypeTCPWindow:
		delta, err := proto.DecodeTCPWindow(f.Payload)
		if err != nil {
			return
		}
		s.streamsMu.Lock()
		st := s.streams[f.StreamID]
		s.streamsMu.Unlock()
		if st != nil {
			st.addSendCredits(delta)
		}
	case proto.TypeTCPAck:
		rx, err := proto.DecodeTCPAck(f.Payload)
		if err != nil {
			return
		}
		s.streamsMu.Lock()
		st := s.streams[f.StreamID]
		s.streamsMu.Unlock()
		if st != nil && st.rs != nil {
			st.rs.onAck(rx)
		}
	case proto.TypeResume:
		s.handleResumeFrame(f)
	case proto.TypeTCPClose:
		flags, err := proto.DecodeTCPClose(f.Payload)
		if err != nil {
			return
		}
		s.streamsMu.Lock()
		st := s.streams[f.StreamID]
		s.streamsMu.Unlock()
		if st != nil {
			st.handleRemoteClose(flags)
		}
	case proto.TypeUDPDatagram:
		pkt, err := proto.DecodeUDPDatagram(f)
		if err != nil {
			return
		}
		s.udpFlowMu.Lock()
		flowFn := s.udpFlowHandlers[f.StreamID]
		s.udpFlowMu.Unlock()
		if flowFn != nil {
			flowFn(f.StreamID, pkt)
			return
		}
		s.mu.RLock()
		fn := s.udpHandler
		s.mu.RUnlock()
		if fn != nil {
			fn(f.StreamID, pkt)
		}
	case proto.TypeICMPReply:
		reply, err := proto.DecodeICMP(f)
		if err != nil {
			return
		}
		s.icmpMu.Lock()
		ch, ok := s.icmpWaiters[f.StreamID]
		if ok {
			delete(s.icmpWaiters, f.StreamID)
		}
		s.icmpMu.Unlock()
		if ok {
			ch <- reply
		}
	case proto.TypeControl:
		msg, err := proto.DecodeControl(f.Payload)
		if err != nil {
			return
		}
		s.mu.Lock()
		if msg.Mode != "" {
			if msg.Status == "applied" {
				if s.pendingModeTarget == "" || msg.Mode == s.pendingModeTarget {
					s.mode = msg.Mode
					s.pendingModeTarget = ""
				}
			} else {
				s.mode = msg.Mode
				s.pendingModeTarget = ""
			}
		}
		if msg.MTU > 0 {
			s.mtu = msg.MTU
		}
		if msg.Status != "" {
			s.status = msg.Status
		}
		fn := s.controlHandler
		s.mu.Unlock()
		if fn != nil {
			fn(msg)
		}
	case proto.TypeStats:
		st, err := proto.DecodeStats(f.Payload)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.peerStats = &st
		hook, name := s.peerStatsHook, s.deviceName
		s.mu.Unlock()
		if hook != nil {
			hook(name, st)
		}
	}
}

// setPeerStatsHook registers fn to receive each peer_stats report as it arrives.
func (s *Session) setPeerStatsHook(fn func(name string, st proto.StatsPayload)) {
	s.mu.Lock()
	s.peerStatsHook = fn
	s.mu.Unlock()
}

func (s *Session) handleIncomingTCPOpen(f proto.Frame) {
	req, err := proto.DecodeTCPOpen(f)
	if err != nil {
		_ = s.enqueueCtrlNonBlock(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{StatusCode: 1}))
		return
	}
	s.mu.RLock()
	handler := s.tcpOpenHandler
	s.mu.RUnlock()
	if handler == nil || f.StreamID == 0 {
		_ = s.enqueueCtrlNonBlock(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{StatusCode: 1}))
		return
	}

	initWin := req.InitialWindow
	if initWin == 0 {
		initWin = proto.InitialWindow
	}
	dst := netip.AddrPortFrom(req.DstIP, req.DstPort)
	st := newTCPStream(s, f.StreamID, dst, initWin)
	rxWin := s.openRecvWindow()
	st.setRecvWindow(rxWin)

	s.streamsMu.Lock()
	if s.IsClosed() {
		s.streamsMu.Unlock()
		return
	}
	if _, exists := s.streams[f.StreamID]; exists {
		s.streamsMu.Unlock()
		_ = s.enqueueCtrlNonBlock(proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{StatusCode: 1}))
		return
	}
	s.streams[f.StreamID] = st
	s.streamsMu.Unlock()

	ack := proto.EncodeTCPOpenAck(f.StreamID, proto.TCPOpenAckPayload{
		StatusCode:    0,
		InitialWindow: rxWin,
	})
	_ = s.enqueueCtrlNonBlock(ack)

	go func() {
		if err := handler(st, dst); err != nil {
			_ = st.Close()
		}
	}()
}

// OpenTCP opens a multiplexed outbound TCP stream through this device session to dst.
func (s *Session) OpenTCP(ctx context.Context, dst netip.AddrPort) (net.Conn, error) {
	if !dst.IsValid() {
		return nil, errors.New("session: invalid destination addr:port")
	}
	if err := s.waitReady(ctx); err != nil {
		return nil, err
	}

	s.streamsMu.Lock()
	if s.IsClosed() {
		s.streamsMu.Unlock()
		return nil, ErrSessionClosed
	}
	streamID, err := s.allocStreamIDLocked()
	if err != nil {
		s.streamsMu.Unlock()
		return nil, err
	}
	waitCh := make(chan openAckResult, 1)
	rxWin := s.openRecvWindow()
	s.openWaiters[streamID] = openWaiter{dst: dst, ch: waitCh, rxWin: rxWin}
	s.streamsMu.Unlock()

	cleanupWaiter := func() {
		s.streamsMu.Lock()
		_, stillWaiting := s.openWaiters[streamID]
		if stillWaiting {
			delete(s.openWaiters, streamID)
			s.streamsMu.Unlock()
			return
		}
		st := s.streams[streamID]
		s.streamsMu.Unlock()
		if st != nil {
			_ = st.Close()
		}
	}

	openFrame, err := proto.EncodeTCPOpen(streamID, proto.TCPOpenPayload{
		DstIP:         dst.Addr().Unmap(),
		DstPort:       dst.Port(),
		InitialWindow: rxWin,
	})
	if err != nil {
		cleanupWaiter()
		return nil, err
	}
	if err := s.enqueueCtrl(ctx, openFrame); err != nil {
		cleanupWaiter()
		return nil, err
	}

	var res openAckResult
	select {
	case res = <-waitCh:
	case <-s.doneCh:
		cleanupWaiter()
		return nil, s.closeErr()
	case <-ctx.Done():
		cleanupWaiter()
		return nil, ctx.Err()
	}

	if res.err != nil {
		return nil, res.err
	}
	if res.ack.StatusCode != 0 {
		return nil, fmt.Errorf("%w: status=%d", ErrStreamRefused, res.ack.StatusCode)
	}
	if res.stream == nil {
		return nil, s.closeErr()
	}
	return res.stream, nil
}

func (s *Session) allocStreamIDLocked() (uint16, error) {
	for i := 0; i < 65535; i++ {
		id := s.nextStreamID
		s.nextStreamID++
		if s.nextStreamID == 0 {
			s.nextStreamID = 1
		}
		if id == 0 {
			continue
		}
		if _, exists := s.streams[id]; exists {
			continue
		}
		if _, waiting := s.openWaiters[id]; waiting {
			continue
		}
		return id, nil
	}
	return 0, errors.New("session: stream ID space exhausted")
}

// SendUDP sends a multiplexed UDP datagram over this device session.
func (s *Session) SendUDP(srcPort uint16, dst netip.AddrPort, payload []byte) error {
	if !dst.IsValid() {
		return errors.New("session: invalid UDP destination")
	}
	flowID := s.flowIDForUDP(srcPort, dst)
	return s.SendUDPFlow(flowID, srcPort, dst, payload)
}

// SendUDPFlow sends a multiplexed UDP datagram tagged with explicit flowID.
func (s *Session) SendUDPFlow(flowID, srcPort uint16, dst netip.AddrPort, payload []byte) error {
	if s.IsClosed() {
		return s.closeErr()
	}
	frame, err := proto.EncodeUDPDatagram(flowID, proto.UDPDatagramPayload{
		SrcPort: srcPort,
		DstIP:   dst.Addr().Unmap(),
		DstPort: dst.Port(),
		Data:    payload,
	})
	if err != nil {
		return err
	}
	return s.enqueueUDPNonBlock(frame)
}

func (s *Session) flowIDForUDP(srcPort uint16, dst netip.AddrPort) uint16 {
	key := udpFlowKey{srcPort: srcPort, dst: netip.AddrPortFrom(dst.Addr().Unmap(), dst.Port())}
	s.udpFlowMu.Lock()
	defer s.udpFlowMu.Unlock()
	if id, ok := s.udpFlows[key]; ok {
		return id
	}
	id := s.nextUDP
	if id == 0 || id >= 0x8000 {
		id = 1
	}
	s.nextUDP = id + 1
	if s.nextUDP == 0 || s.nextUDP >= 0x8000 {
		s.nextUDP = 1
	}
	if len(s.udpFlows) > 4096 {
		clear(s.udpFlows)
	}
	s.udpFlows[key] = id
	return id
}

// AllocUDPFlowHandler reserves a unique UDP flow ID on this session and routes
// inbound UDP_DATAGRAM frames for that flow ID directly to fn without overwriting
// SetUDPHandler. Callers must invoke release when the flow closes.
func (s *Session) AllocUDPFlowHandler(fn func(flowID uint16, pkt proto.UDPDatagramPayload)) (uint16, func(), error) {
	if fn == nil {
		return 0, func() {}, errors.New("session: nil UDP flow handler")
	}
	s.udpFlowMu.Lock()
	if s.IsClosed() {
		s.udpFlowMu.Unlock()
		return 0, func() {}, s.closeErr()
	}
	if s.udpFlowHandlers == nil {
		s.udpFlowHandlers = make(map[uint16]func(flowID uint16, pkt proto.UDPDatagramPayload))
	}
	if s.nextDynUDP < 0x8000 {
		s.nextDynUDP = 0x8000
	}
	var id uint16
	for i := 0; i < 0x8000; i++ {
		cand := s.nextDynUDP
		s.nextDynUDP++
		if s.nextDynUDP < 0x8000 {
			s.nextDynUDP = 0x8000
		}
		if _, used := s.udpFlowHandlers[cand]; !used {
			id = cand
			break
		}
	}
	if id == 0 {
		s.udpFlowMu.Unlock()
		return 0, func() {}, errors.New("session: UDP flow handler space exhausted")
	}
	s.udpFlowHandlers[id] = fn
	s.udpFlowMu.Unlock()

	var once sync.Once
	release := func() {
		once.Do(func() {
			s.udpFlowMu.Lock()
			delete(s.udpFlowHandlers, id)
			s.udpFlowMu.Unlock()
		})
	}
	return id, release, nil
}

// SendICMP relays an ICMP echo request over the device session and awaits its reply payload.
func (s *Session) SendICMP(ctx context.Context, dst netip.Addr, id, seq uint16, payload []byte) ([]byte, error) {
	if !dst.IsValid() {
		return nil, errors.New("session: invalid ICMP destination")
	}
	if err := s.waitReady(ctx); err != nil {
		return nil, err
	}

	s.icmpMu.Lock()
	if s.IsClosed() {
		s.icmpMu.Unlock()
		return nil, s.closeErr()
	}
	var seqID uint16
	for i := 0; i < 65535; i++ {
		cand := s.nextICMPID
		s.nextICMPID++
		if s.nextICMPID == 0 {
			s.nextICMPID = 1
		}
		if cand == 0 {
			continue
		}
		if _, used := s.icmpWaiters[cand]; !used {
			seqID = cand
			break
		}
	}
	if seqID == 0 {
		s.icmpMu.Unlock()
		return nil, errors.New("session: ICMP sequence space exhausted")
	}
	waitCh := make(chan proto.ICMPPayload, 1)
	s.icmpWaiters[seqID] = waitCh
	s.icmpMu.Unlock()

	cleanup := func() {
		s.icmpMu.Lock()
		delete(s.icmpWaiters, seqID)
		s.icmpMu.Unlock()
	}

	frame, err := proto.EncodeICMP(proto.TypeICMPEcho, seqID, proto.ICMPPayload{
		DstIP:      dst.Unmap(),
		Identifier: id,
		Sequence:   seq,
		Data:       payload,
	})
	if err != nil {
		cleanup()
		return nil, err
	}
	if err := s.enqueueData(ctx, frame); err != nil {
		cleanup()
		return nil, err
	}

	select {
	case reply, ok := <-waitCh:
		if !ok {
			return nil, s.closeErr()
		}
		return reply.Data, nil
	case <-s.doneCh:
		cleanup()
		return nil, s.closeErr()
	case <-ctx.Done():
		cleanup()
		return nil, ctx.Err()
	}
}

// SendIP transmits a raw L3 IPv4/IPv6 packet over the session as a TX IP_PACKET frame.
func (s *Session) SendIP(pkt []byte) error {
	if len(pkt) == 0 {
		return nil
	}
	if s.IsClosed() {
		return s.closeErr()
	}
	if len(pkt) > proto.MaxPayloadBytes {
		return fmt.Errorf("%w: %d > %d", proto.ErrPayloadTooLarge, len(pkt), proto.MaxPayloadBytes)
	}
	cp := make([]byte, len(pkt))
	copy(cp, pkt)
	var flags uint16
	if pkt[0]>>4 == 6 {
		flags |= proto.FlagIPv6
	}
	return s.enqueueDataNonBlock(proto.Frame{
		Type:    proto.TypeIPPacket,
		Flags:   flags,
		Payload: cp,
	})
}

// SetInboundIPHandler registers the callback invoked for each inbound L3 IP packet.
func (s *Session) SetInboundIPHandler(fn func([]byte)) {
	s.mu.Lock()
	s.inboundIPHandler = fn
	s.mu.Unlock()
}

// SetUDPHandler registers the callback invoked for inbound UDP_DATAGRAM frames.
func (s *Session) SetUDPHandler(fn func(flowID uint16, pkt proto.UDPDatagramPayload)) {
	s.mu.Lock()
	s.udpHandler = fn
	s.mu.Unlock()
}

// SetControlHandler registers the callback invoked when CONTROL frames arrive from the peer.
func (s *Session) SetControlHandler(fn func(ControlMsg)) {
	s.mu.Lock()
	s.controlHandler = fn
	s.mu.Unlock()
}

// SetTCPOpenHandler registers an optional callback to handle peer-initiated TCP_OPEN streams.
func (s *Session) SetTCPOpenHandler(fn func(conn net.Conn, dst netip.AddrPort) error) {
	s.mu.Lock()
	s.tcpOpenHandler = fn
	s.mu.Unlock()
}

// UpdateMode sends a CONTROL frame switching the active tethering mode without dropping the link.
func (s *Session) UpdateMode(mode string) error {
	switch mode {
	case "both", "forward", "reverse", "lan":
	default:
		return fmt.Errorf("%w: %q", ErrUnsupportedMode, mode)
	}
	if s.IsClosed() {
		return s.closeErr()
	}
	enableFwd := mode == "both" || mode == "forward"
	enableRev := mode == "both" || mode == "reverse"
	frame, err := proto.EncodeControl(proto.ControlPayload{
		Mode:          mode,
		EnableForward: &enableFwd,
		EnableReverse: &enableRev,
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.mode = mode
	s.pendingModeTarget = mode
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), s.opts.HandshakeTimeout)
	defer cancel()
	return s.enqueueCtrl(ctx, frame)
}

// Stats returns a snapshot of session state, RTT, throughput counters, and peer telemetry.
func (s *Session) Stats() Snapshot {
	s.streamsMu.Lock()
	activeStreams := len(s.streams)
	s.streamsMu.Unlock()

	s.mu.RLock()
	defer s.mu.RUnlock()
	var peerCopy *proto.StatsPayload
	if s.peerStats != nil {
		cp := *s.peerStats
		peerCopy = &cp
	}
	var kind transport.Kind
	if s.link != nil {
		kind = s.link.Kind()
	}
	return Snapshot{
		Serial:         s.serial,
		DeviceID:       s.deviceID,
		DeviceName:     s.deviceName,
		Transport:      kind,
		Mode:           s.mode,
		Capabilities:   slices.Clone(s.capabilities),
		Status:         s.status,
		IPv4:           s.ipv4,
		IPv6:           s.ipv6,
		MTU:            s.mtu,
		Connected:      s.connected,
		RTT:            s.rtt,
		RTTMs:          float64(s.rtt) / float64(time.Millisecond),
		RxBytes:        s.rxBytes.Load(),
		TxBytes:        s.txBytes.Load(),
		RxFrames:       s.rxFrames.Load(),
		TxFrames:       s.txFrames.Load(),
		DroppedPackets: s.droppedPackets.Load(),
		ActiveStreams:  activeStreams,
		LastPong:       s.lastPong,
		PeerStats:      peerCopy,
	}
}

func (s *Session) waitReady(ctx context.Context) error {
	select {
	case <-s.readyCh:
		if s.IsClosed() {
			return s.closeErr()
		}
		return nil
	case <-s.doneCh:
		return s.closeErr()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Session) closeErr() error {
	s.mu.RLock()
	err := s.stopErr
	s.mu.RUnlock()
	if err != nil {
		return err
	}
	return ErrSessionClosed
}

func (s *Session) enqueueCtrl(ctx context.Context, f proto.Frame) error {
	select {
	case <-s.doneCh:
		return s.closeErr()
	case <-ctx.Done():
		return ctx.Err()
	case s.ctrlCh <- f:
		return nil
	}
}

func (s *Session) enqueueCtrlNonBlock(f proto.Frame) error {
	select {
	case <-s.doneCh:
		return s.closeErr()
	case s.ctrlCh <- f:
		return nil
	default:
		s.droppedPackets.Add(1)
		return errors.New("session: control queue full")
	}
}

func (s *Session) enqueueData(ctx context.Context, f proto.Frame) error {
	select {
	case <-s.doneCh:
		return s.closeErr()
	case <-ctx.Done():
		return ctx.Err()
	case s.dataCh <- f:
		return nil
	}
}

func (s *Session) enqueueDataNonBlock(f proto.Frame) error {
	select {
	case <-s.doneCh:
		return s.closeErr()
	case s.dataCh <- f:
		return nil
	default:
		s.droppedPackets.Add(1)
		return errors.New("session: data queue full")
	}
}

func (s *Session) enqueueUDPNonBlock(f proto.Frame) error {
	select {
	case <-s.doneCh:
		return s.closeErr()
	case s.udpCh <- f:
		return nil
	default:
		s.droppedPackets.Add(1)
		return errors.New("session: udp queue full")
	}
}

func (s *Session) removeStream(id uint16) {
	s.streamsMu.Lock()
	delete(s.streams, id)
	s.streamsMu.Unlock()
	s.sched.forget(id)
}

type tcpStream struct {
	// sessp is the Session currently carrying the stream. Session resume swaps it
	// (under sendMu) when a parked stream is adopted by a new Session.
	sessp  atomic.Pointer[Session]
	id     uint16
	remote netip.AddrPort

	// rs is the resume accounting (nil unless resume was negotiated for the session
	// that created the stream). sendMu orders data enqueue + replay recording against
	// a session swap and the resume retransmit.
	rs     *resumeStream
	sendMu sync.Mutex
	// parkMu guards parkCh: non-nil (and open) while the stream is parked waiting
	// for a resumed session; closed and cleared by unpark.
	parkMu  sync.Mutex
	parkCh  chan struct{}
	closed  atomic.Bool   // Close was called (never resumed)
	ackSent atomic.Uint64 // last TCP_ACK value sent (resume only)

	sendWin *proto.CreditWindow

	rxMu     sync.Mutex
	rxBuf    []byte
	rxOff    int // bytes of rxBuf already consumed by Read
	rxNotify chan struct{}
	rxEOF    bool
	rxErr    error
	// rxGranted is the credit granted to the peer (initial window + TCP_WINDOW
	// deltas queued); rxConsumed counts bytes Read consumed. See recvwin.go.
	rxGranted  uint64
	rxConsumed uint64
	rxWinCap   uint32 // upper bound on the credit window (resume: the initial window)
	pendingAck atomic.Uint32

	writeMu     sync.Mutex
	writeClosed bool
	writeDone   chan struct{}

	dlMu          sync.Mutex
	readTimer     *time.Timer
	readCancelCh  chan struct{}
	writeTimer    *time.Timer
	writeCancelCh chan struct{}

	closeOnce sync.Once
}

func newTCPStream(s *Session, id uint16, remote netip.AddrPort, peerInitialWin uint32) *tcpStream {
	st := &tcpStream{
		id:            id,
		remote:        remote,
		sendWin:       proto.NewCreditWindow(peerInitialWin),
		rxNotify:      make(chan struct{}),
		writeDone:     make(chan struct{}),
		readCancelCh:  make(chan struct{}),
		writeCancelCh: make(chan struct{}),
	}
	st.sessp.Store(s)
	if s.resumeActive() {
		st.rs = newResumeStream(id, 0)
		st.rs.owner = st
	}
	return st
}

// sess returns the Session currently carrying the stream.
func (st *tcpStream) sess() *Session { return st.sessp.Load() }

// parkChan returns a channel closed when the stream leaves the parked state, or nil if
// the stream is not parked.
func (st *tcpStream) parkChan() <-chan struct{} {
	st.parkMu.Lock()
	defer st.parkMu.Unlock()
	if st.parkCh == nil {
		return nil
	}
	return st.parkCh
}

func (st *tcpStream) isParked() bool { return st.parkChan() != nil }

// park marks the stream as waiting for a resumed session (Read/Write block). A
// re-park replaces the channel so a stale resume cannot unpark it (unparkIf).
func (st *tcpStream) park() {
	st.parkMu.Lock()
	old := st.parkCh
	st.parkCh = make(chan struct{})
	st.parkMu.Unlock()
	if old != nil {
		close(old)
	}
}

// unpark wakes Read/Write waiters (after a successful resume or a reset).
func (st *tcpStream) unpark() {
	st.parkMu.Lock()
	if st.parkCh != nil {
		close(st.parkCh)
		st.parkCh = nil
	}
	st.parkMu.Unlock()
}

func (st *tcpStream) pushRX(data []byte) {
	if len(data) == 0 {
		return
	}
	st.rxMu.Lock()
	if st.rxErr != nil || st.rxEOF {
		st.rxMu.Unlock()
		return
	}
	if len(st.rxBuf)-st.rxOff+len(data) > 2*int(proto.DefaultStreamWindow) {
		st.rxErr = ErrStreamClosed
		close(st.rxNotify)
		st.rxNotify = make(chan struct{})
		st.rxMu.Unlock()
		_ = st.sess().enqueueCtrlNonBlock(proto.EncodeTCPClose(st.id, proto.TCPCloseRST))
		return
	}
	if st.rxOff > 0 && cap(st.rxBuf)-len(st.rxBuf) < len(data) {
		// Compact only when out of room: amortized instead of per-Read shifting.
		m := copy(st.rxBuf, st.rxBuf[st.rxOff:])
		st.rxBuf = st.rxBuf[:m]
		st.rxOff = 0
	}
	st.rxBuf = append(st.rxBuf, data...)
	close(st.rxNotify)
	st.rxNotify = make(chan struct{})
	st.rxMu.Unlock()
	if st.rs != nil {
		total := st.rs.onReceive(len(data))
		if total-st.ackSent.Load() >= resumeAckEvery {
			st.sendTCPAck(total)
		}
	}
}

func (st *tcpStream) addSendCredits(delta uint32) {
	if st.rs != nil {
		st.rs.onCreditReceived(delta)
	}
	st.sendWin.Add(delta)
}

func (st *tcpStream) handleRemoteClose(flags uint8) {
	if flags&proto.TCPCloseRST != 0 {
		st.rxMu.Lock()
		if st.rxErr == nil {
			st.rxErr = io.ErrUnexpectedEOF
		}
		st.rxEOF = true
		close(st.rxNotify)
		st.rxNotify = make(chan struct{})
		st.rxMu.Unlock()

		st.closeWriteSide(io.ErrUnexpectedEOF)
		st.sess().removeStream(st.id)
		return
	}

	if st.rs != nil {
		st.rs.mu.Lock()
		st.rs.finReceived = true
		st.rs.mu.Unlock()
	}
	st.rxMu.Lock()
	st.rxEOF = true
	close(st.rxNotify)
	st.rxNotify = make(chan struct{})
	st.rxMu.Unlock()
}

func (st *tcpStream) forceClose(err error) {
	if err == nil {
		err = ErrSessionClosed
	}
	st.rxMu.Lock()
	if st.rxErr == nil {
		st.rxErr = err
	}
	close(st.rxNotify)
	st.rxNotify = make(chan struct{})
	st.rxMu.Unlock()

	st.closeWriteSide(err)
	st.unpark()
}

func (st *tcpStream) closeWriteSide(err error) {
	st.writeMu.Lock()
	if !st.writeClosed {
		st.writeClosed = true
		close(st.writeDone)
	}
	st.writeMu.Unlock()
	st.sendWin.Close()
}

func (st *tcpStream) isReadClosed() bool {
	st.rxMu.Lock()
	closed := st.rxErr != nil
	st.rxMu.Unlock()
	return closed
}

func (st *tcpStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		deadline := st.readDeadlineCh()
		select {
		case <-deadline:
			return 0, st.timeoutOpErr("read")
		default:
		}

		st.rxMu.Lock()
		if len(st.rxBuf) > st.rxOff {
			n := copy(p, st.rxBuf[st.rxOff:])
			st.rxOff += n
			if st.rxOff == len(st.rxBuf) {
				st.rxBuf = st.rxBuf[:0]
				st.rxOff = 0
			}
			st.rxConsumed += uint64(n)
			var sendAck uint32
			if !st.rxEOF && st.rxErr == nil {
				sendAck = st.creditOwedLocked(len(st.rxBuf) == st.rxOff)
			}
			st.rxMu.Unlock()

			if sendAck > 0 {
				st.sess().queueWindowAck(st, sendAck)
			}
			return n, nil
		}
		if st.rxErr != nil {
			err := st.rxErr
			st.rxMu.Unlock()
			return 0, err
		}
		if st.rxEOF {
			st.rxMu.Unlock()
			return 0, io.EOF
		}
		notify := st.rxNotify
		st.rxMu.Unlock()

		sess := st.sess()
		select {
		case <-deadline:
			return 0, st.timeoutOpErr("read")
		case <-sess.doneCh:
			// A parked stream waits for its resumed session instead of failing.
			if pc := st.parkChan(); pc != nil {
				select {
				case <-deadline:
					return 0, st.timeoutOpErr("read")
				case <-pc:
				case <-notify:
				}
				continue
			}
			if st.sess() != sess {
				continue
			}
			return 0, sess.closeErr()
		case <-notify:
		}
	}
}

func (st *tcpStream) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	deadline := st.writeDeadlineCh()
	select {
	case <-deadline:
		return 0, st.timeoutOpErr("write")
	default:
	}

	// The wait context costs a goroutine; only build it if a send would block. It is
	// tied to one Session (rebuilt if a resume swaps the session).
	var ctx context.Context
	var cancel context.CancelFunc
	var ctxSess *Session
	defer func() {
		if cancel != nil {
			cancel()
		}
	}()
	waitCtx := func(sess *Session) context.Context {
		if ctx == nil || ctxSess != sess {
			if cancel != nil {
				cancel()
			}
			ctx, cancel = st.writeWaitContext(sess, deadline)
			ctxSess = sess
		}
		return ctx
	}
	// waitParked blocks while the stream is parked. It reports false if the
	// deadline fired or the write side closed while waiting.
	waitParked := func() error {
		for {
			pc := st.parkChan()
			if pc == nil {
				return nil
			}
			select {
			case <-deadline:
				return st.timeoutOpErr("write")
			case <-st.writeDone:
				return ErrStreamClosed
			case <-pc:
			}
		}
	}

	total := 0
	for len(p) > 0 {
		select {
		case <-deadline:
			return total, st.timeoutOpErr("write")
		default:
		}

		st.writeMu.Lock()
		wClosed := st.writeClosed
		st.writeMu.Unlock()
		if wClosed {
			return total, ErrStreamClosed
		}
		if err := waitParked(); err != nil {
			return total, err
		}
		sess := st.sess()

		maxLen := uint32(len(p))
		if maxLen > maxTCPChunk {
			maxLen = maxTCPChunk
		}

		granted, ok := st.sendWin.TryAcquireUpTo(maxLen)
		var err error
		if !ok {
			granted, err = st.sendWin.AcquireUpTo(waitCtx(sess), maxLen)
		}
		if err != nil {
			select {
			case <-deadline:
				return total, st.timeoutOpErr("write")
			default:
			}
			if sess.IsClosed() {
				if st.isParked() || st.sess() != sess {
					continue // resume pending: retry on the next session
				}
				return total, sess.closeErr()
			}
			return total, ErrStreamClosed
		}
		chunkLen := int(granted)
		chunk := p[:chunkLen]

		payload := make([]byte, chunkLen)
		copy(payload, chunk)
		frame := proto.Frame{
			Type:     proto.TypeTCPData,
			StreamID: st.id,
			Payload:  payload,
		}
		// Enqueue then record, under the send lock: a cancelled enqueue never enters
		// the replay buffer, and a resume swap never interleaves with a chunk.
		for {
			if err := waitParked(); err != nil {
				return total, err
			}
			st.sendMu.Lock()
			if st.isParked() {
				st.sendMu.Unlock()
				continue
			}
			cur := st.sess()
			qerr := cur.enqueueStream(func() context.Context { return waitCtx(cur) }, frame)
			if qerr == nil {
				if st.rs != nil {
					_, _ = st.rs.onSend(payload)
				}
				st.sendMu.Unlock()
				break
			}
			st.sendMu.Unlock()
			select {
			case <-deadline:
				return total, st.timeoutOpErr("write")
			default:
			}
			if cur.IsClosed() && (st.isParked() || st.sess() != cur) {
				continue // session died mid-write: retry this chunk after resume
			}
			return total, qerr
		}

		total += chunkLen
		p = p[chunkLen:]
	}
	return total, nil
}

func (st *tcpStream) writeWaitContext(sess *Session, deadline <-chan struct{}) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-ctx.Done():
		case <-deadline:
			cancel()
		case <-st.writeDone:
			cancel()
		case <-sess.doneCh:
			cancel()
		}
	}()
	return ctx, cancel
}

// CloseWrite half-closes the write side by sending TCP_CLOSE(FIN).
// FIN is queued on dataCh so it never overtakes previously enqueued TCP_DATA frames.
func (st *tcpStream) CloseWrite() error {
	st.writeMu.Lock()
	alreadyClosed := st.writeClosed
	if !alreadyClosed {
		st.writeClosed = true
		close(st.writeDone)
	}
	st.writeMu.Unlock()
	st.sendWin.Close()
	if !alreadyClosed {
		finFrame := proto.EncodeTCPClose(st.id, proto.TCPCloseFIN)
		// Under the send lock so FIN stays behind data and any resume retransmit.
		// finSent is recorded first: if this enqueue is lost, resume resends FIN.
		st.sendMu.Lock()
		if st.rs != nil {
			st.rs.mu.Lock()
			st.rs.finSent = true
			st.rs.mu.Unlock()
		}
		sess := st.sess()
		if st.isParked() {
			st.sendMu.Unlock()
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), sess.opts.HandshakeTimeout)
		err := sess.enqueueStream(func() context.Context { return ctx }, finFrame)
		cancel()
		st.sendMu.Unlock()
		if err != nil && !sess.IsClosed() {
			_ = sess.enqueueCtrlNonBlock(finFrame)
		}
	}
	return nil
}

// Close terminates both directions of the stream and removes it from the session.
func (st *tcpStream) Close() error {
	st.closeOnce.Do(func() {
		st.closed.Store(true)
		st.rxMu.Lock()
		if st.rxErr == nil {
			st.rxErr = net.ErrClosed
		}
		needRST := !st.rxEOF || len(st.rxBuf) > st.rxOff
		close(st.rxNotify)
		st.rxNotify = make(chan struct{})
		st.rxMu.Unlock()

		st.sess().removeStream(st.id)

		if needRST {
			st.writeMu.Lock()
			alreadyClosed := st.writeClosed
			if !alreadyClosed {
				st.writeClosed = true
				close(st.writeDone)
			}
			st.writeMu.Unlock()
			st.sendWin.Close()
			_ = st.sess().enqueueCtrlNonBlock(proto.EncodeTCPClose(st.id, proto.TCPCloseRST))
			return
		}
		_ = st.CloseWrite()
	})
	return nil
}

func (st *tcpStream) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(10, 214, 0, 1)}
}

func (st *tcpStream) RemoteAddr() net.Addr {
	return net.TCPAddrFromAddrPort(st.remote)
}

func (st *tcpStream) SetDeadline(t time.Time) error {
	_ = st.SetReadDeadline(t)
	return st.SetWriteDeadline(t)
}

func (st *tcpStream) SetReadDeadline(t time.Time) error {
	st.dlMu.Lock()
	setTimerDeadline(&st.readCancelCh, &st.readTimer, t)
	st.dlMu.Unlock()
	return nil
}

func (st *tcpStream) SetWriteDeadline(t time.Time) error {
	st.dlMu.Lock()
	setTimerDeadline(&st.writeCancelCh, &st.writeTimer, t)
	st.dlMu.Unlock()
	return nil
}

func (st *tcpStream) readDeadlineCh() <-chan struct{} {
	st.dlMu.Lock()
	ch := st.readCancelCh
	st.dlMu.Unlock()
	return ch
}

func (st *tcpStream) writeDeadlineCh() <-chan struct{} {
	st.dlMu.Lock()
	ch := st.writeCancelCh
	st.dlMu.Unlock()
	return ch
}

func (st *tcpStream) timeoutOpErr(op string) error {
	return &net.OpError{
		Op:   op,
		Net:  "tcp",
		Addr: st.RemoteAddr(),
		Err:  context.DeadlineExceeded,
	}
}

func setTimerDeadline(cancelCh *chan struct{}, timer **time.Timer, t time.Time) {
	if *timer != nil && !(*timer).Stop() {
		*cancelCh = make(chan struct{})
	}
	select {
	case <-*cancelCh:
		*cancelCh = make(chan struct{})
	default:
	}
	if t.IsZero() {
		*timer = nil
		return
	}
	d := time.Until(t)
	if d <= 0 {
		close(*cancelCh)
		return
	}
	ch := *cancelCh
	*timer = time.AfterFunc(d, func() {
		close(ch)
	})
}

// ParseIPAddrs extracts network version (4 or 6), source IP, and destination IP from a raw L3 packet.
func ParseIPAddrs(pkt []byte) (version uint8, src, dst netip.Addr, ok bool) {
	if len(pkt) < 1 {
		return 0, netip.Addr{}, netip.Addr{}, false
	}
	switch pkt[0] >> 4 {
	case 4:
		if len(pkt) < 20 {
			return 0, netip.Addr{}, netip.Addr{}, false
		}
		ihl := int(pkt[0]&0x0f) * 4
		total := int(binary.BigEndian.Uint16(pkt[2:4]))
		if ihl < 20 || len(pkt) < ihl || total < ihl || len(pkt) < total {
			return 0, netip.Addr{}, netip.Addr{}, false
		}
		return 4, netip.AddrFrom4([4]byte(pkt[12:16])), netip.AddrFrom4([4]byte(pkt[16:20])), true
	case 6:
		if len(pkt) < 40 {
			return 0, netip.Addr{}, netip.Addr{}, false
		}
		payLen := int(binary.BigEndian.Uint16(pkt[4:6]))
		if len(pkt) < 40+payLen {
			return 0, netip.Addr{}, netip.Addr{}, false
		}
		return 6, netip.AddrFrom16([16]byte(pkt[8:24])).Unmap(), netip.AddrFrom16([16]byte(pkt[24:40])).Unmap(), true
	default:
		return 0, netip.Addr{}, netip.Addr{}, false
	}
}
