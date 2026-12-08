// Package netstack implements TetherX's gVisor dual-stack (IPv4 + IPv6) userspace
// TCP/IP stack for Reverse Tether, Forward Tether TUN, DNS interception, ICMP relay,
// and Virtual LAN packet routing.
package netstack

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mdns "github.com/miekg/dns"
	"golang.org/x/net/icmp"
	xipv4 "golang.org/x/net/ipv4"
	xipv6 "golang.org/x/net/ipv6"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	tcpipicmp "gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/tetherx/tetherx/internal/dns"
	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/stealth"
)

const (
	defaultMTU          = 1500
	defaultChannelDepth = 1024
	defaultMaxInFlight  = 1024
	defaultDialTimeout  = 10 * time.Second
	defaultUDPIdle      = 60 * time.Second
	defaultDNSUDPIdle   = 5 * time.Second
	defaultICMPTimeout  = 2 * time.Second
	maxConcurrentICMP   = 32
	tunLANFlowTTL       = 5 * time.Minute
	maxTunLANFlows      = 4096
)

var (
	defaultSubnetV4  = netip.MustParsePrefix("10.214.0.0/24")
	defaultGatewayV4 = netip.MustParseAddr("10.214.0.1")
	defaultSubnetV6  = netip.MustParsePrefix("fd7e:7e40::/64")
	defaultGatewayV6 = netip.MustParseAddr("fd7e:7e40::1")
)

// Config configures the dual-stack gVisor netstack.
type Config struct {
	MTU           int
	SubnetV4      netip.Prefix
	SubnetV6      netip.Prefix
	GatewayV4     netip.Addr
	GatewayV6     netip.Addr
	IPv6Mode      string // "auto", "v4-only", "off"
	AllowLoopback bool   // allow external loopback src/dst in Reverse Tether (for tests/dev)
	MaskUserAgent bool   // mask plain HTTP User-Agent in Forward Tether
	UserAgent     string // optional override UA (defaults to connected peer's mobile UA)
	DialTCP       func(ctx context.Context, network, addr string) (net.Conn, error)
	DialUDP       func(ctx context.Context, network, addr string) (net.Conn, error)
	ICMPDialer    func(network string) (net.PacketConn, error)
}

// FlowInfo describes an active L4 flow tracked by Stack.
type FlowInfo struct {
	ID        uint64    `json:"id"`
	Direction string    `json:"direction"`
	Protocol  string    `json:"protocol"`
	Src       string    `json:"src"`
	Dst       string    `json:"dst"`
	Serial    string    `json:"serial,omitempty"`
	StartedAt time.Time `json:"started_at"`
	RxBytes   uint64    `json:"rx_bytes"`
	TxBytes   uint64    `json:"tx_bytes"`
}

type trackedFlow struct {
	info FlowInfo
	rx   atomic.Uint64
	tx   atomic.Uint64
}

type tunLANKey struct {
	proto     uint8
	localIP   netip.Addr
	localPort uint16
	peerIP    netip.Addr
	peerPort  uint16
}

// Stack wraps dual gVisor netstack instances for Reverse Tether / Virtual LAN
// and Forward Tether TUN traffic.
type Stack struct {
	cfg       Config
	v6Enabled bool
	mgr       *session.Manager
	dnsSrv    *dns.Server

	revStack *stack.Stack
	revEP    *channel.Endpoint
	fwdStack *stack.Stack
	fwdEP    *channel.Endpoint

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	closeMu sync.RWMutex
	closed  bool

	tunMu     sync.RWMutex
	tunWriter io.Writer

	srcMu        sync.RWMutex
	srcToSerial  map[netip.Addr]string
	serialToLast map[string]netip.Addr

	uaMu          sync.RWMutex
	maskUserAgent bool
	overrideUA    string

	flowsMu     sync.Mutex
	nextFlowID  atomic.Uint64
	flows       map[uint64]*trackedFlow
	closers     map[uint64]io.Closer
	nextCloseID atomic.Uint64

	tunLANMu    sync.Mutex
	tunLANFlows map[tunLANKey]time.Time

	icmpSem   chan struct{}
	closeOnce sync.Once
}

// New initializes a dual-stack gVisor netstack wired to mgr and dnsSrv.
func New(cfg Config, mgr *session.Manager, dnsSrv *dns.Server) (*Stack, error) {
	if cfg.MTU <= 0 {
		cfg.MTU = defaultMTU
	}
	if !cfg.SubnetV4.IsValid() {
		cfg.SubnetV4 = defaultSubnetV4
	}
	if !cfg.GatewayV4.IsValid() {
		cfg.GatewayV4 = defaultGatewayV4
	} else {
		cfg.GatewayV4 = cfg.GatewayV4.Unmap()
	}
	if !cfg.SubnetV6.IsValid() {
		cfg.SubnetV6 = defaultSubnetV6
	}
	if !cfg.GatewayV6.IsValid() {
		cfg.GatewayV6 = defaultGatewayV6
	} else {
		cfg.GatewayV6 = cfg.GatewayV6.Unmap()
	}
	if cfg.IPv6Mode == "" {
		cfg.IPv6Mode = "auto"
	}
	var v6Enabled bool
	switch cfg.IPv6Mode {
	case "auto":
		v6Enabled = true
	case "v4-only", "off":
		v6Enabled = false
	default:
		return nil, fmt.Errorf("netstack: unsupported ipv6_mode %q", cfg.IPv6Mode)
	}

	if cfg.DialTCP == nil {
		d := &net.Dialer{Timeout: defaultDialTimeout}
		cfg.DialTCP = d.DialContext
	}
	if cfg.DialUDP == nil {
		d := &net.Dialer{Timeout: defaultDialTimeout}
		cfg.DialUDP = d.DialContext
	}
	if cfg.ICMPDialer == nil {
		cfg.ICMPDialer = func(network string) (net.PacketConn, error) {
			switch network {
			case "udp4":
				return icmp.ListenPacket("udp4", "0.0.0.0")
			case "udp6":
				return icmp.ListenPacket("udp6", "::")
			default:
				return nil, fmt.Errorf("unsupported ICMP network %q", network)
			}
		}
	}

	gwV4Prefix := netip.PrefixFrom(cfg.GatewayV4, cfg.SubnetV4.Bits())
	gwV6Prefix := netip.PrefixFrom(cfg.GatewayV6, cfg.SubnetV6.Bits())

	revStack, revEP, err := newGVisorStack(cfg.MTU, v6Enabled, cfg.AllowLoopback, gwV4Prefix, gwV6Prefix)
	if err != nil {
		return nil, fmt.Errorf("netstack: init reverse stack: %w", err)
	}
	fwdStack, fwdEP, err := newGVisorStack(cfg.MTU, v6Enabled, false, gwV4Prefix, gwV6Prefix)
	if err != nil {
		revEP.Close()
		revStack.Destroy()
		return nil, fmt.Errorf("netstack: init forward stack: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	s := &Stack{
		cfg:          cfg,
		v6Enabled:    v6Enabled,
		mgr:          mgr,
		dnsSrv:       dnsSrv,
		revStack:     revStack,
		revEP:        revEP,
		fwdStack:     fwdStack,
		fwdEP:        fwdEP,
		ctx:           ctx,
		cancel:        cancel,
		maskUserAgent: cfg.MaskUserAgent,
		overrideUA:    strings.TrimSpace(cfg.UserAgent),
		srcToSerial:   make(map[netip.Addr]string),
		serialToLast: make(map[string]netip.Addr),
		flows:        make(map[uint64]*trackedFlow),
		closers:      make(map[uint64]io.Closer),
		tunLANFlows:  make(map[tunLANKey]time.Time),
		icmpSem:      make(chan struct{}, maxConcurrentICMP),
	}

	revTCPFwd := tcp.NewForwarder(revStack, 2<<20, defaultMaxInFlight, s.handleReverseTCP)
	revUDPFwd := udp.NewForwarder(revStack, s.handleReverseUDP)
	revStack.SetTransportProtocolHandler(tcp.ProtocolNumber, revTCPFwd.HandlePacket)
	revStack.SetTransportProtocolHandler(udp.ProtocolNumber, revUDPFwd.HandlePacket)
	revStack.SetTransportProtocolHandler(tcpipicmp.ProtocolNumber4, s.handleReverseICMPv4)
	if v6Enabled {
		revStack.SetTransportProtocolHandler(tcpipicmp.ProtocolNumber6, s.handleReverseICMPv6)
	}

	fwdTCPFwd := tcp.NewForwarder(fwdStack, 2<<20, defaultMaxInFlight, s.handleForwardTCP)
	fwdUDPFwd := udp.NewForwarder(fwdStack, s.handleForwardUDP)
	fwdStack.SetTransportProtocolHandler(tcp.ProtocolNumber, fwdTCPFwd.HandlePacket)
	fwdStack.SetTransportProtocolHandler(udp.ProtocolNumber, fwdUDPFwd.HandlePacket)
	fwdStack.SetTransportProtocolHandler(tcpipicmp.ProtocolNumber4, s.handleForwardICMPv4)
	if v6Enabled {
		fwdStack.SetTransportProtocolHandler(tcpipicmp.ProtocolNumber6, s.handleForwardICMPv6)
	}

	if mgr != nil {
		mgr.SetInboundIPHandler(s.InjectReversePacket)
	}

	s.enterWG(func() {
		s.pumpOutbound(revEP, s.deliverReverseOutbound)
	})
	s.enterWG(func() {
		s.pumpOutbound(fwdEP, s.writeTUN)
	})

	return s, nil
}

func newGVisorStack(mtu int, v6Enabled, allowLoopback bool, gwV4, gwV6 netip.Prefix) (*stack.Stack, *channel.Endpoint, error) {
	netProtos := []stack.NetworkProtocolFactory{
		ipv4.NewProtocolWithOptions(ipv4.Options{
			AllowExternalLoopbackTraffic: allowLoopback,
		}),
	}
	transProtos := []stack.TransportProtocolFactory{
		tcp.NewProtocol,
		udp.NewProtocol,
		tcpipicmp.NewProtocol4,
	}
	if v6Enabled {
		netProtos = append(netProtos, ipv6.NewProtocolWithOptions(ipv6.Options{
			AllowExternalLoopbackTraffic: allowLoopback,
		}))
		transProtos = append(transProtos, tcpipicmp.NewProtocol6)
	}

	st := stack.New(stack.Options{
		NetworkProtocols:   netProtos,
		TransportProtocols: transProtos,
	})

	// Tune TCP for high-BDP cellular / 5G links (CUBIC, SACK, auto-tuned 1–8 MiB buffers).
	sackOpt := tcpip.TCPSACKEnabled(true)
	_ = st.SetTransportProtocolOption(tcp.ProtocolNumber, &sackOpt)
	modOpt := tcpip.TCPModerateReceiveBufferOption(true)
	_ = st.SetTransportProtocolOption(tcp.ProtocolNumber, &modOpt)
	ccOpt := tcpip.CongestionControlOption("cubic")
	_ = st.SetTransportProtocolOption(tcp.ProtocolNumber, &ccOpt)
	rcvRange := tcpip.TCPReceiveBufferSizeRangeOption{Min: 4 << 10, Default: 1 << 20, Max: 8 << 20}
	_ = st.SetTransportProtocolOption(tcp.ProtocolNumber, &rcvRange)
	sndRange := tcpip.TCPSendBufferSizeRangeOption{Min: 4 << 10, Default: 1 << 20, Max: 8 << 20}
	_ = st.SetTransportProtocolOption(tcp.ProtocolNumber, &sndRange)

	ep := channel.New(defaultChannelDepth, uint32(mtu), tcpip.LinkAddress("\x02tx\x00\x00\x01"))
	const nicID = tcpip.NICID(1)
	if err := st.CreateNICWithOptions(nicID, ep, stack.NICOptions{
		AllowExternalIPv4LoopbackTraffic: allowLoopback,
	}); err != nil {
		ep.Close()
		st.Destroy()
		return nil, nil, fmt.Errorf("create NIC: %s", err)
	}

	v4Addr := tcpip.ProtocolAddress{
		Protocol: ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{
			Address:   tcpip.AddrFrom4(gwV4.Addr().As4()),
			PrefixLen: gwV4.Bits(),
		},
	}
	if err := st.AddProtocolAddress(nicID, v4Addr, stack.AddressProperties{}); err != nil {
		ep.Close()
		st.Destroy()
		return nil, nil, fmt.Errorf("add v4 address: %s", err)
	}

	routes := []tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: nicID},
	}
	if v6Enabled {
		v6Addr := tcpip.ProtocolAddress{
			Protocol: ipv6.ProtocolNumber,
			AddressWithPrefix: tcpip.AddressWithPrefix{
				Address:   tcpip.AddrFrom16(gwV6.Addr().As16()),
				PrefixLen: gwV6.Bits(),
			},
		}
		if err := st.AddProtocolAddress(nicID, v6Addr, stack.AddressProperties{}); err != nil {
			ep.Close()
			st.Destroy()
			return nil, nil, fmt.Errorf("add v6 address: %s", err)
		}
		routes = append(routes, tcpip.Route{Destination: header.IPv6EmptySubnet, NIC: nicID})
	}

	if err := st.SetPromiscuousMode(nicID, true); err != nil {
		ep.Close()
		st.Destroy()
		return nil, nil, fmt.Errorf("set promiscuous: %s", err)
	}
	if err := st.SetSpoofing(nicID, true); err != nil {
		ep.Close()
		st.Destroy()
		return nil, nil, fmt.Errorf("set spoofing: %s", err)
	}
	st.SetRouteTable(routes)

	return st, ep, nil
}

// AttachTUN attaches w as the packet sink for outbound Forward Tether L3 packets
// destined back to the host Linux TUN interface (tetherx0).
func (s *Stack) AttachTUN(w io.Writer) {
	s.tunMu.Lock()
	s.tunWriter = w
	s.tunMu.Unlock()
}

// InjectReversePacket feeds an inbound L3 IPv4/IPv6 packet from device serial into
// Virtual LAN peer routing or the Reverse Tether gVisor stack.
func (s *Stack) InjectReversePacket(serial string, pkt []byte) {
	if s.ctx.Err() != nil {
		return
	}
	ver, srcIP, dstIP, ok := session.ParseIPAddrs(pkt)
	if !ok {
		return
	}
	if ver == 6 && !s.v6Enabled {
		return
	}
	if !s.cfg.AllowLoopback && (srcIP.IsLoopback() || dstIP.IsLoopback()) {
		return
	}
	if serial != "" && srcIP.IsValid() {
		s.recordSourceSerial(srcIP, serial)
	}

	if s.mgr != nil && dstIP != s.cfg.GatewayV4 && dstIP != s.cfg.GatewayV6 {
		if s.mgr.RouteLAN(serial, dstIP, pkt) {
			return
		}
	}

	if (dstIP == s.cfg.GatewayV4 || dstIP == s.cfg.GatewayV6) && s.hasTUN() {
		if isICMPEchoReply(ver, pkt) || s.matchTUNLANReply(ver, srcIP, dstIP, pkt) {
			s.writeTUN(pkt)
			return
		}
	}

	injectPacket(s.revEP, ver, pkt)
}

// InjectForwardPacket feeds an L3 IPv4/IPv6 packet read from the host TUN interface
// into Virtual LAN routing or the Forward Tether gVisor stack.
func (s *Stack) InjectForwardPacket(pkt []byte) {
	if s.ctx.Err() != nil {
		return
	}
	ver, srcIP, dstIP, ok := session.ParseIPAddrs(pkt)
	if !ok {
		return
	}
	if ver == 6 && !s.v6Enabled {
		return
	}

	if s.mgr != nil && dstIP != s.cfg.GatewayV4 && dstIP != s.cfg.GatewayV6 {
		if s.mgr.RouteLAN("", dstIP, pkt) {
			s.recordTUNLANFlow(ver, srcIP, dstIP, pkt)
			return
		}
	}

	injectPacket(s.fwdEP, ver, pkt)
}

func (s *Stack) recordTUNLANFlow(ver uint8, localIP, peerIP netip.Addr, pkt []byte) {
	l4Proto, sport, dport, ok := parseL4Ports(ver, pkt)
	if !ok {
		return
	}
	key := tunLANKey{
		proto:     l4Proto,
		localIP:   localIP.Unmap(),
		localPort: sport,
		peerIP:    peerIP.Unmap(),
		peerPort:  dport,
	}
	now := time.Now()
	s.tunLANMu.Lock()
	if len(s.tunLANFlows) >= maxTunLANFlows {
		for k, ts := range s.tunLANFlows {
			if now.Sub(ts) > tunLANFlowTTL {
				delete(s.tunLANFlows, k)
			}
		}
		if len(s.tunLANFlows) >= maxTunLANFlows {
			clear(s.tunLANFlows)
		}
	}
	s.tunLANFlows[key] = now
	s.tunLANMu.Unlock()
}

func (s *Stack) matchTUNLANReply(ver uint8, peerIP, localIP netip.Addr, pkt []byte) bool {
	l4Proto, sport, dport, ok := parseL4Ports(ver, pkt)
	if !ok || dport == 53 {
		return false
	}
	key := tunLANKey{
		proto:     l4Proto,
		localIP:   localIP.Unmap(),
		localPort: dport,
		peerIP:    peerIP.Unmap(),
		peerPort:  sport,
	}
	now := time.Now()
	s.tunLANMu.Lock()
	ts, found := s.tunLANFlows[key]
	if found {
		if now.Sub(ts) > tunLANFlowTTL {
			delete(s.tunLANFlows, key)
			found = false
		} else {
			s.tunLANFlows[key] = now
		}
	}
	s.tunLANMu.Unlock()
	return found
}

func parseL4Ports(ver uint8, pkt []byte) (proto uint8, sport, dport uint16, ok bool) {
	switch ver {
	case 4:
		if len(pkt) < 20 {
			return 0, 0, 0, false
		}
		ihl := int(pkt[0]&0x0f) * 4
		if ihl < 20 || len(pkt) < ihl+4 {
			return 0, 0, 0, false
		}
		if binary.BigEndian.Uint16(pkt[6:8])&0x1fff != 0 {
			return 0, 0, 0, false
		}
		proto = pkt[9]
		if proto != 6 && proto != 17 {
			return 0, 0, 0, false
		}
		return proto, binary.BigEndian.Uint16(pkt[ihl : ihl+2]), binary.BigEndian.Uint16(pkt[ihl+2 : ihl+4]), true
	case 6:
		if len(pkt) < 40 {
			return 0, 0, 0, false
		}
		next := pkt[6]
		off := 40
		for next == 0 || next == 43 || next == 60 {
			if len(pkt) < off+2 {
				return 0, 0, 0, false
			}
			extLen := (int(pkt[off+1]) + 1) * 8
			next = pkt[off]
			off += extLen
		}
		if (next != 6 && next != 17) || len(pkt) < off+4 {
			return 0, 0, 0, false
		}
		return next, binary.BigEndian.Uint16(pkt[off : off+2]), binary.BigEndian.Uint16(pkt[off+2 : off+4]), true
	default:
		return 0, 0, 0, false
	}
}

// ActiveFlows returns a snapshot of currently active TCP/UDP relay flows.
func (s *Stack) ActiveFlows() []FlowInfo {
	s.flowsMu.Lock()
	out := make([]FlowInfo, 0, len(s.flows))
	for _, f := range s.flows {
		info := f.info
		info.RxBytes = f.rx.Load()
		info.TxBytes = f.tx.Load()
		out = append(out, info)
	}
	s.flowsMu.Unlock()

	slices.SortFunc(out, func(a, b FlowInfo) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	return out
}

// Close shuts down both gVisor stacks, closes active flow sockets, and waits for worker exit.
func (s *Stack) Close() {
	s.closeOnce.Do(func() {
		s.closeMu.Lock()
		s.closed = true
		s.closeMu.Unlock()

		if s.mgr != nil {
			s.mgr.SetInboundIPHandler(nil)
		}
		s.cancel()
		s.closeTrackedClosers()
		s.revEP.Close()
		s.fwdEP.Close()
		s.revStack.Destroy()
		s.fwdStack.Destroy()
		s.wg.Wait()
	})
}

func (s *Stack) enterWG(fn func()) bool {
	s.closeMu.RLock()
	if s.closed {
		s.closeMu.RUnlock()
		return false
	}
	s.wg.Add(1)
	s.closeMu.RUnlock()
	go func() {
		defer s.wg.Done()
		fn()
	}()
	return true
}

func (s *Stack) beginInlineWG() bool {
	s.closeMu.RLock()
	if s.closed {
		s.closeMu.RUnlock()
		return false
	}
	s.wg.Add(1)
	s.closeMu.RUnlock()
	return true
}

func injectPacket(ep *channel.Endpoint, ver uint8, pkt []byte) {
	cp := make([]byte, len(pkt))
	copy(cp, pkt)
	pb := stack.NewPacketBuffer(stack.PacketBufferOptions{
		Payload: buffer.MakeWithData(cp),
	})
	defer pb.DecRef()

	var protoNum tcpip.NetworkProtocolNumber
	switch ver {
	case 4:
		protoNum = header.IPv4ProtocolNumber
	case 6:
		protoNum = header.IPv6ProtocolNumber
	default:
		return
	}
	ep.InjectInbound(protoNum, pb)
}

func (s *Stack) pumpOutbound(ep *channel.Endpoint, deliver func([]byte)) {
	for {
		pb := ep.ReadContext(s.ctx)
		if pb == nil {
			return
		}
		raw := flattenPacketBuffer(pb)
		pb.DecRef()
		if len(raw) > 0 {
			deliver(raw)
		}
	}
}

func flattenPacketBuffer(pb *stack.PacketBuffer) []byte {
	out := make([]byte, 0, pb.Size())
	for _, sl := range pb.AsSlices() {
		out = append(out, sl...)
	}
	return out
}

func (s *Stack) deliverReverseOutbound(pkt []byte) {
	if s.mgr == nil {
		return
	}
	_, _, dstIP, ok := session.ParseIPAddrs(pkt)
	if !ok {
		return
	}
	target := s.mgr.ByIP(dstIP)
	if target == nil {
		if serial := s.lookupSerial(dstIP); serial != "" {
			target = s.mgr.BySerial(serial)
		}
	}
	if target == nil {
		return
	}
	_ = target.SendIP(pkt)
}

func (s *Stack) hasTUN() bool {
	s.tunMu.RLock()
	has := s.tunWriter != nil
	s.tunMu.RUnlock()
	return has
}

func (s *Stack) writeTUN(pkt []byte) {
	s.tunMu.RLock()
	w := s.tunWriter
	s.tunMu.RUnlock()
	if w != nil {
		_, _ = w.Write(pkt)
	}
}

func (s *Stack) recordSourceSerial(ip netip.Addr, serial string) {
	ip = ip.Unmap()
	s.srcMu.RLock()
	cur := s.srcToSerial[ip]
	s.srcMu.RUnlock()
	if cur == serial {
		return
	}
	s.srcMu.Lock()
	s.srcToSerial[ip] = serial
	s.serialToLast[serial] = ip
	s.srcMu.Unlock()
}

func (s *Stack) lookupSerial(ip netip.Addr) string {
	ip = ip.Unmap()
	s.srcMu.RLock()
	serial := s.srcToSerial[ip]
	s.srcMu.RUnlock()
	return serial
}

func (s *Stack) handleReverseTCP(r *tcp.ForwarderRequest) {
	if !s.beginInlineWG() {
		r.Complete(true)
		return
	}
	defer s.wg.Done()

	id := r.ID()
	srcIP := tcpipAddrToNetip(id.RemoteAddress)
	dstIP := tcpipAddrToNetip(id.LocalAddress)
	serial := s.lookupSerial(srcIP)

	if !s.cfg.AllowLoopback && (srcIP.IsLoopback() || dstIP.IsLoopback()) {
		r.Complete(true)
		return
	}

	if s.dnsSrv != nil && id.LocalPort == 53 {
		var wq waiter.Queue
		ep, err := r.CreateEndpoint(&wq)
		r.Complete(false)
		if err != nil {
			return
		}
		localConn := gonet.NewTCPConn(&wq, ep)
		s.serveDNSTCP(localConn)
		return
	}

	network := "tcp4"
	if dstIP.Is6() {
		network = "tcp6"
	}
	dialCtx, cancel := context.WithTimeout(s.ctx, defaultDialTimeout)
	remoteConn, dialErr := s.cfg.DialTCP(dialCtx, network, net.JoinHostPort(dstIP.String(), strconv.Itoa(int(id.LocalPort))))
	cancel()
	if dialErr != nil {
		r.Complete(true)
		return
	}

	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	r.Complete(false)
	if err != nil {
		_ = remoteConn.Close()
		return
	}

	localConn := gonet.NewTCPConn(&wq, ep)
	srcAP := netip.AddrPortFrom(srcIP, id.RemotePort)
	dstAP := netip.AddrPortFrom(dstIP, id.LocalPort)
	s.relayConns("reverse", "tcp", serial, srcAP, dstAP, localConn, remoteConn, "")
}

func (s *Stack) handleForwardTCP(r *tcp.ForwarderRequest) {
	if !s.beginInlineWG() {
		r.Complete(true)
		return
	}
	defer s.wg.Done()

	id := r.ID()
	srcIP := tcpipAddrToNetip(id.RemoteAddress)
	dstIP := tcpipAddrToNetip(id.LocalAddress)

	if s.dnsSrv != nil && id.LocalPort == 53 {
		var wq waiter.Queue
		ep, err := r.CreateEndpoint(&wq)
		r.Complete(false)
		if err != nil {
			return
		}
		localConn := gonet.NewTCPConn(&wq, ep)
		s.serveDNSTCP(localConn)
		return
	}

	if s.mgr == nil {
		r.Complete(true)
		return
	}
	primary := s.mgr.PrimaryForward()
	if primary == nil {
		r.Complete(true)
		return
	}

	dstAP := netip.AddrPortFrom(dstIP, id.LocalPort)
	dialCtx, cancel := context.WithTimeout(s.ctx, defaultDialTimeout)
	remoteConn, dialErr := primary.OpenTCP(dialCtx, dstAP)
	cancel()
	if dialErr != nil {
		r.Complete(true)
		return
	}

	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	r.Complete(false)
	if err != nil {
		_ = remoteConn.Close()
		return
	}

	localConn := gonet.NewTCPConn(&wq, ep)
	srcAP := netip.AddrPortFrom(srcIP, id.RemotePort)
	s.relayConns("forward", "tcp", primary.Serial(), srcAP, dstAP, localConn, remoteConn, s.forwardMaskUA(primary))
}

// SetUserAgentMask updates Forward Tether plain-HTTP User-Agent masking at runtime.
func (s *Stack) SetUserAgentMask(enabled bool, overrideUA string) {
	s.uaMu.Lock()
	s.maskUserAgent = enabled
	s.overrideUA = strings.TrimSpace(overrideUA)
	s.uaMu.Unlock()
}

func (s *Stack) forwardMaskUA(sess *session.Session) string {
	s.uaMu.RLock()
	enabled := s.maskUserAgent
	ua := s.overrideUA
	s.uaMu.RUnlock()
	if !enabled {
		return ""
	}
	if ua != "" {
		return ua
	}
	return sess.PeerUserAgent()
}

func (s *Stack) relayConns(direction, protoName, serial string, src, dst netip.AddrPort, localConn, remoteConn net.Conn, maskUA string) {
	flow := s.addFlow(direction, protoName, serial, src.String(), dst.String())
	cID1 := s.trackCloser(localConn)
	cID2 := s.trackCloser(remoteConn)

	if !s.enterWG(func() {
		defer s.removeFlow(flow.info.ID)
		defer s.untrackCloser(cID1)
		defer s.untrackCloser(cID2)
		defer localConn.Close()
		defer remoteConn.Close()

		var copyWG sync.WaitGroup
		copyWG.Add(2)
		go func() {
			defer copyWG.Done()
			var (
				n   int64
				err error
			)
			if maskUA != "" {
				n, err = stealth.CopyWithHTTPUserAgentMask(remoteConn, localConn, maskUA)
			} else {
				n, err = io.Copy(remoteConn, localConn)
			}
			_ = err
			flow.tx.Add(uint64(n))
			if cw, ok := remoteConn.(interface{ CloseWrite() error }); ok {
				_ = cw.CloseWrite()
			} else {
				_ = remoteConn.Close()
			}
		}()
		go func() {
			defer copyWG.Done()
			n, _ := io.Copy(localConn, remoteConn)
			flow.rx.Add(uint64(n))
			if cw, ok := localConn.(interface{ CloseWrite() error }); ok {
				_ = cw.CloseWrite()
			} else {
				_ = localConn.Close()
			}
		}()
		copyWG.Wait()
	}) {
		s.removeFlow(flow.info.ID)
		s.untrackCloser(cID1)
		s.untrackCloser(cID2)
		_ = localConn.Close()
		_ = remoteConn.Close()
	}
}

func (s *Stack) handleReverseUDP(r *udp.ForwarderRequest) bool {
	id := r.ID()
	srcIP := tcpipAddrToNetip(id.RemoteAddress)
	dstIP := tcpipAddrToNetip(id.LocalAddress)
	if !s.cfg.AllowLoopback && (srcIP.IsLoopback() || dstIP.IsLoopback()) {
		return false
	}

	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	if err != nil {
		return false
	}
	conn := gonet.NewUDPConn(&wq, ep)

	if s.dnsSrv != nil && id.LocalPort == 53 {
		s.spawnDNSUDP(conn)
		return true
	}

	serial := s.lookupSerial(srcIP)
	network := "udp4"
	if dstIP.Is6() {
		network = "udp6"
	}
	dialCtx, cancel := context.WithTimeout(s.ctx, defaultDialTimeout)
	remoteConn, dialErr := s.cfg.DialUDP(dialCtx, network, net.JoinHostPort(dstIP.String(), strconv.Itoa(int(id.LocalPort))))
	cancel()
	if dialErr != nil {
		_ = conn.Close()
		return true
	}

	srcAP := netip.AddrPortFrom(srcIP, id.RemotePort)
	dstAP := netip.AddrPortFrom(dstIP, id.LocalPort)
	flow := s.addFlow("reverse", "udp", serial, srcAP.String(), dstAP.String())
	cID1 := s.trackCloser(conn)
	cID2 := s.trackCloser(remoteConn)

	if !s.enterWG(func() {
		defer s.removeFlow(flow.info.ID)
		defer s.untrackCloser(cID1)
		defer s.untrackCloser(cID2)
		defer conn.Close()
		defer remoteConn.Close()

		var relayWG sync.WaitGroup
		relayWG.Add(2)
		go func() {
			defer relayWG.Done()
			buf := make([]byte, 64*1024)
			for {
				_ = conn.SetReadDeadline(time.Now().Add(defaultUDPIdle))
				n, rerr := conn.Read(buf)
				if rerr != nil {
					_ = remoteConn.Close()
					return
				}
				if _, werr := remoteConn.Write(buf[:n]); werr != nil {
					return
				}
				flow.tx.Add(uint64(n))
			}
		}()
		go func() {
			defer relayWG.Done()
			buf := make([]byte, 64*1024)
			for {
				_ = remoteConn.SetReadDeadline(time.Now().Add(defaultUDPIdle))
				n, rerr := remoteConn.Read(buf)
				if rerr != nil {
					_ = conn.Close()
					return
				}
				if _, werr := conn.Write(buf[:n]); werr != nil {
					return
				}
				flow.rx.Add(uint64(n))
			}
		}()
		relayWG.Wait()
	}) {
		s.removeFlow(flow.info.ID)
		s.untrackCloser(cID1)
		s.untrackCloser(cID2)
		_ = conn.Close()
		_ = remoteConn.Close()
	}

	return true
}

func (s *Stack) handleForwardUDP(r *udp.ForwarderRequest) bool {
	id := r.ID()
	srcIP := tcpipAddrToNetip(id.RemoteAddress)
	dstIP := tcpipAddrToNetip(id.LocalAddress)

	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	if err != nil {
		return false
	}
	conn := gonet.NewUDPConn(&wq, ep)

	if s.dnsSrv != nil && id.LocalPort == 53 {
		s.spawnDNSUDP(conn)
		return true
	}

	if s.mgr == nil {
		_ = conn.Close()
		return true
	}
	primary := s.mgr.PrimaryForward()
	if primary == nil {
		_ = conn.Close()
		return true
	}

	srcAP := netip.AddrPortFrom(srcIP, id.RemotePort)
	dstAP := netip.AddrPortFrom(dstIP, id.LocalPort)
	flow := s.addFlow("forward", "udp", primary.Serial(), srcAP.String(), dstAP.String())

	flowID, releaseUDP, allocErr := primary.AllocUDPFlowHandler(func(_ uint16, pkt proto.UDPDatagramPayload) {
		n, werr := conn.Write(pkt.Data)
		if werr == nil {
			flow.rx.Add(uint64(n))
		}
	})
	if allocErr != nil {
		s.removeFlow(flow.info.ID)
		_ = conn.Close()
		return true
	}

	cID := s.trackCloser(conn)
	if !s.enterWG(func() {
		defer s.removeFlow(flow.info.ID)
		defer s.untrackCloser(cID)
		defer releaseUDP()
		defer conn.Close()

		buf := make([]byte, 64*1024)
		for {
			_ = conn.SetReadDeadline(time.Now().Add(defaultUDPIdle))
			n, rerr := conn.Read(buf)
			if rerr != nil {
				return
			}
			if serr := primary.SendUDPFlow(flowID, id.RemotePort, dstAP, buf[:n]); serr != nil {
				return
			}
			flow.tx.Add(uint64(n))
		}
	}) {
		s.removeFlow(flow.info.ID)
		s.untrackCloser(cID)
		releaseUDP()
		_ = conn.Close()
	}

	return true
}

func (s *Stack) spawnDNSUDP(conn *gonet.UDPConn) {
	cID := s.trackCloser(conn)
	if !s.enterWG(func() {
		defer s.untrackCloser(cID)
		defer conn.Close()

		buf := make([]byte, mdns.MaxMsgSize)
		for {
			_ = conn.SetReadDeadline(time.Now().Add(defaultDNSUDPIdle))
			n, err := conn.Read(buf)
			if err != nil {
				return
			}
			var req mdns.Msg
			if uerr := req.Unpack(buf[:n]); uerr != nil {
				continue
			}
			qCtx, qCancel := context.WithTimeout(s.ctx, defaultDialTimeout)
			resp, _, exErr := s.dnsSrv.Exchange(qCtx, &req)
			qCancel()
			if exErr != nil || resp == nil {
				resp = new(mdns.Msg)
				resp.SetRcode(&req, mdns.RcodeServerFailure)
			}
			wire, packErr := resp.Pack()
			if packErr != nil {
				continue
			}
			if _, werr := conn.Write(wire); werr != nil {
				return
			}
		}
	}) {
		s.untrackCloser(cID)
		_ = conn.Close()
	}
}

func (s *Stack) serveDNSTCP(conn *gonet.TCPConn) {
	cID := s.trackCloser(conn)
	if !s.enterWG(func() {
		defer s.untrackCloser(cID)
		defer conn.Close()

		var lenBuf [2]byte
		for {
			_ = conn.SetReadDeadline(time.Now().Add(defaultDNSUDPIdle))
			if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
				return
			}
			msgLen := int(binary.BigEndian.Uint16(lenBuf[:]))
			if msgLen == 0 || msgLen > mdns.MaxMsgSize {
				return
			}
			payload := make([]byte, msgLen)
			if _, err := io.ReadFull(conn, payload); err != nil {
				return
			}
			var req mdns.Msg
			if err := req.Unpack(payload); err != nil {
				return
			}
			qCtx, qCancel := context.WithTimeout(s.ctx, defaultDialTimeout)
			resp, _, exErr := s.dnsSrv.Exchange(qCtx, &req)
			qCancel()
			if exErr != nil || resp == nil {
				resp = new(mdns.Msg)
				resp.SetRcode(&req, mdns.RcodeServerFailure)
			}
			wire, err := resp.Pack()
			if err != nil || len(wire) > 0xffff {
				return
			}
			binary.BigEndian.PutUint16(lenBuf[:], uint16(len(wire)))
			if _, err := conn.Write(lenBuf[:]); err != nil {
				return
			}
			if _, err := conn.Write(wire); err != nil {
				return
			}
		}
	}) {
		s.untrackCloser(cID)
		_ = conn.Close()
	}
}

func (s *Stack) handleReverseICMPv4(id stack.TransportEndpointID, pkt *stack.PacketBuffer) bool {
	hdr := header.ICMPv4(pkt.TransportHeader().Slice())
	if len(hdr) < header.ICMPv4MinimumSize || hdr.Type() != header.ICMPv4Echo {
		return false
	}
	dstIP := tcpipAddrToNetip(id.LocalAddress)
	srcIP := tcpipAddrToNetip(id.RemoteAddress)
	if dstIP == s.cfg.GatewayV4 {
		return false
	}
	if !s.cfg.AllowLoopback && (srcIP.IsLoopback() || dstIP.IsLoopback()) {
		return true
	}
	ident, seq := hdr.Ident(), hdr.Sequence()
	payload := extractPacketData(pkt)
	s.spawnICMPTask(func() {
		replyData, err := s.relayHostICMP("udp4", dstIP, ident, seq, payload)
		if err != nil {
			return
		}
		replyPkt := buildICMPv4EchoReply(dstIP, srcIP, ident, seq, replyData)
		s.deliverReverseOutbound(replyPkt)
	})
	return true
}

func (s *Stack) handleReverseICMPv6(id stack.TransportEndpointID, pkt *stack.PacketBuffer) bool {
	hdr := header.ICMPv6(pkt.TransportHeader().Slice())
	if len(hdr) < header.ICMPv6EchoMinimumSize || hdr.Type() != header.ICMPv6EchoRequest {
		return false
	}
	dstIP := tcpipAddrToNetip(id.LocalAddress)
	srcIP := tcpipAddrToNetip(id.RemoteAddress)
	if dstIP == s.cfg.GatewayV6 {
		return false
	}
	if !s.cfg.AllowLoopback && (srcIP.IsLoopback() || dstIP.IsLoopback()) {
		return true
	}
	ident, seq := hdr.Ident(), hdr.Sequence()
	payload := extractPacketData(pkt)
	s.spawnICMPTask(func() {
		replyData, err := s.relayHostICMP("udp6", dstIP, ident, seq, payload)
		if err != nil {
			return
		}
		replyPkt := buildICMPv6EchoReply(dstIP, srcIP, ident, seq, replyData)
		s.deliverReverseOutbound(replyPkt)
	})
	return true
}

func (s *Stack) handleForwardICMPv4(id stack.TransportEndpointID, pkt *stack.PacketBuffer) bool {
	hdr := header.ICMPv4(pkt.TransportHeader().Slice())
	if len(hdr) < header.ICMPv4MinimumSize || hdr.Type() != header.ICMPv4Echo {
		return false
	}
	dstIP := tcpipAddrToNetip(id.LocalAddress)
	srcIP := tcpipAddrToNetip(id.RemoteAddress)
	if dstIP == s.cfg.GatewayV4 {
		return false
	}
	if s.mgr == nil {
		return false
	}
	primary := s.mgr.PrimaryForward()
	if primary == nil {
		return false
	}
	ident, seq := hdr.Ident(), hdr.Sequence()
	payload := extractPacketData(pkt)
	s.spawnICMPTask(func() {
		ctx, cancel := context.WithTimeout(s.ctx, defaultICMPTimeout)
		defer cancel()
		replyData, err := primary.SendICMP(ctx, dstIP, ident, seq, payload)
		if err != nil {
			return
		}
		replyPkt := buildICMPv4EchoReply(dstIP, srcIP, ident, seq, replyData)
		s.writeTUN(replyPkt)
	})
	return true
}

func (s *Stack) handleForwardICMPv6(id stack.TransportEndpointID, pkt *stack.PacketBuffer) bool {
	hdr := header.ICMPv6(pkt.TransportHeader().Slice())
	if len(hdr) < header.ICMPv6EchoMinimumSize || hdr.Type() != header.ICMPv6EchoRequest {
		return false
	}
	dstIP := tcpipAddrToNetip(id.LocalAddress)
	srcIP := tcpipAddrToNetip(id.RemoteAddress)
	if dstIP == s.cfg.GatewayV6 {
		return false
	}
	if s.mgr == nil {
		return false
	}
	primary := s.mgr.PrimaryForward()
	if primary == nil {
		return false
	}
	ident, seq := hdr.Ident(), hdr.Sequence()
	payload := extractPacketData(pkt)
	s.spawnICMPTask(func() {
		ctx, cancel := context.WithTimeout(s.ctx, defaultICMPTimeout)
		defer cancel()
		replyData, err := primary.SendICMP(ctx, dstIP, ident, seq, payload)
		if err != nil {
			return
		}
		replyPkt := buildICMPv6EchoReply(dstIP, srcIP, ident, seq, replyData)
		s.writeTUN(replyPkt)
	})
	return true
}

func (s *Stack) spawnICMPTask(fn func()) {
	select {
	case s.icmpSem <- struct{}{}:
	default:
		return
	}
	if !s.enterWG(func() {
		defer func() { <-s.icmpSem }()
		fn()
	}) {
		<-s.icmpSem
	}
}

func (s *Stack) relayHostICMP(network string, dst netip.Addr, ident, seq uint16, payload []byte) ([]byte, error) {
	pc, err := s.cfg.ICMPDialer(network)
	if err != nil {
		return nil, err
	}
	defer pc.Close()

	stop := context.AfterFunc(s.ctx, func() { _ = pc.Close() })
	defer stop()
	_ = pc.SetDeadline(time.Now().Add(defaultICMPTimeout))

	var msgType icmp.Type = xipv4.ICMPTypeEcho
	protoNum := 1
	if network == "udp6" {
		msgType = xipv6.ICMPTypeEchoRequest
		protoNum = 58
	}
	msg := icmp.Message{
		Type: msgType,
		Code: 0,
		Body: &icmp.Echo{
			ID:   int(ident),
			Seq:  int(seq),
			Data: payload,
		},
	}
	wire, err := msg.Marshal(nil)
	if err != nil {
		return nil, err
	}
	if _, err := pc.WriteTo(wire, &net.UDPAddr{IP: dst.AsSlice()}); err != nil {
		return nil, err
	}

	buf := make([]byte, 2048)
	for {
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			return nil, err
		}
		parsed, err := icmp.ParseMessage(protoNum, buf[:n])
		if err != nil {
			continue
		}
		echo, ok := parsed.Body.(*icmp.Echo)
		if !ok {
			continue
		}
		if (network == "udp4" && parsed.Type == xipv4.ICMPTypeEchoReply) ||
			(network == "udp6" && parsed.Type == xipv6.ICMPTypeEchoReply) {
			if echo.Seq == int(seq) {
				return append([]byte(nil), echo.Data...), nil
			}
		}
	}
}

func extractPacketData(pkt *stack.PacketBuffer) []byte {
	v := pkt.Data().ToBuffer()
	defer v.Release()
	return append([]byte(nil), v.Flatten()...)
}

func isICMPEchoReply(ver uint8, pkt []byte) bool {
	switch ver {
	case 4:
		if len(pkt) < 28 || pkt[9] != 1 {
			return false
		}
		ihl := int(pkt[0]&0x0f) * 4
		return len(pkt) > ihl && pkt[ihl] == 0
	case 6:
		if len(pkt) < 48 || pkt[6] != 58 {
			return false
		}
		return pkt[40] == 129
	default:
		return false
	}
}

func buildICMPv4EchoReply(src, dst netip.Addr, ident, seq uint16, data []byte) []byte {
	total := header.IPv4MinimumSize + header.ICMPv4MinimumSize + len(data)
	pkt := make([]byte, total)
	ipHdr := header.IPv4(pkt[:header.IPv4MinimumSize])
	ipHdr.Encode(&header.IPv4Fields{
		TotalLength: uint16(total),
		TTL:         64,
		Protocol:    uint8(header.ICMPv4ProtocolNumber),
		SrcAddr:     tcpip.AddrFrom4(src.As4()),
		DstAddr:     tcpip.AddrFrom4(dst.As4()),
	})
	ipHdr.SetChecksum(^ipHdr.CalculateChecksum())

	icmpHdr := header.ICMPv4(pkt[header.IPv4MinimumSize:])
	icmpHdr.SetType(header.ICMPv4EchoReply)
	icmpHdr.SetCode(0)
	icmpHdr.SetIdent(ident)
	icmpHdr.SetSequence(seq)
	copy(icmpHdr.Payload(), data)
	icmpHdr.SetChecksum(0)
	icmpHdr.SetChecksum(header.ICMPv4Checksum(icmpHdr, 0))
	return pkt
}

func buildICMPv6EchoReply(src, dst netip.Addr, ident, seq uint16, data []byte) []byte {
	icmpLen := header.ICMPv6EchoMinimumSize + len(data)
	total := header.IPv6MinimumSize + icmpLen
	pkt := make([]byte, total)
	srcAddr := tcpip.AddrFrom16(src.As16())
	dstAddr := tcpip.AddrFrom16(dst.As16())

	ipHdr := header.IPv6(pkt[:header.IPv6MinimumSize])
	ipHdr.Encode(&header.IPv6Fields{
		PayloadLength:     uint16(icmpLen),
		TransportProtocol: header.ICMPv6ProtocolNumber,
		HopLimit:          64,
		SrcAddr:           srcAddr,
		DstAddr:           dstAddr,
	})

	icmpHdr := header.ICMPv6(pkt[header.IPv6MinimumSize:])
	icmpHdr.SetType(header.ICMPv6EchoReply)
	icmpHdr.SetCode(0)
	icmpHdr.SetIdent(ident)
	icmpHdr.SetSequence(seq)
	copy(icmpHdr.Payload(), data)
	icmpHdr.SetChecksum(0)
	icmpHdr.SetChecksum(header.ICMPv6Checksum(header.ICMPv6ChecksumParams{
		Header: icmpHdr,
		Src:    srcAddr,
		Dst:    dstAddr,
	}))
	return pkt
}

func tcpipAddrToNetip(addr tcpip.Address) netip.Addr {
	switch addr.BitLen() {
	case 32:
		return netip.AddrFrom4(addr.As4())
	case 128:
		return netip.AddrFrom16(addr.As16()).Unmap()
	default:
		return netip.Addr{}
	}
}

func (s *Stack) addFlow(direction, protoName, serial, src, dst string) *trackedFlow {
	id := s.nextFlowID.Add(1)
	f := &trackedFlow{
		info: FlowInfo{
			ID:        id,
			Direction: direction,
			Protocol:  protoName,
			Src:       src,
			Dst:       dst,
			Serial:    serial,
			StartedAt: time.Now(),
		},
	}
	s.flowsMu.Lock()
	s.flows[id] = f
	s.flowsMu.Unlock()
	return f
}

func (s *Stack) removeFlow(id uint64) {
	s.flowsMu.Lock()
	delete(s.flows, id)
	s.flowsMu.Unlock()
}

func (s *Stack) trackCloser(c io.Closer) uint64 {
	id := s.nextCloseID.Add(1)
	s.flowsMu.Lock()
	s.closers[id] = c
	s.flowsMu.Unlock()
	return id
}

func (s *Stack) untrackCloser(id uint64) {
	s.flowsMu.Lock()
	delete(s.closers, id)
	s.flowsMu.Unlock()
}

func (s *Stack) closeTrackedClosers() {
	s.flowsMu.Lock()
	list := make([]io.Closer, 0, len(s.closers))
	for id, c := range s.closers {
		list = append(list, c)
		delete(s.closers, id)
	}
	s.flowsMu.Unlock()
	for _, c := range list {
		_ = c.Close()
	}
}
