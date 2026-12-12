package proxy

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/dns"
	"github.com/tetherx/tetherx/internal/proto"
	"github.com/tetherx/tetherx/internal/session"
)

const (
	socksVersion   byte = 0x05
	socksAuthNone  byte = 0x00
	socksAuthNoAcc byte = 0xff

	socksCmdConnect      byte = 0x01
	socksCmdUDPAssociate byte = 0x03

	socksATYPIPv4   byte = 0x01
	socksATYPDomain byte = 0x03
	socksATYPIPv6   byte = 0x04

	socksRepSuccess         byte = 0x00
	socksRepFailure         byte = 0x01
	socksRepNotAllowed      byte = 0x02
	socksRepNetUnreachable  byte = 0x03
	socksRepHostUnreachable byte = 0x04
	socksRepConnRefused     byte = 0x05
	socksRepCmdUnsupported  byte = 0x07
	socksRepAddrUnsupported byte = 0x08
)

// SOCKS5 serves RFC 1928 no-authentication TCP CONNECT and UDP ASSOCIATE proxies
// over active TetherX sessions and the Virtual LAN.
type SOCKS5 struct {
	addr   string
	router *targetRouter

	lnMu sync.RWMutex
	ln   net.Listener
}

// NewSOCKS5 constructs a SOCKS5 proxy bound to addr, routing non-LAN traffic via
// selector and resolving hostnames through dnsSrv.
func NewSOCKS5(addr string, selector func() *session.Session, dnsSrv *dns.Server) *SOCKS5 {
	return &SOCKS5{
		addr:   addr,
		router: newTargetRouter(selector, dnsSrv),
	}
}

// SetManager configures the session Manager for Virtual LAN (10.214.0.0/24, fd7e:7e40::/64) lookup.
func (s *SOCKS5) SetManager(mgr *session.Manager) {
	s.router.setManager(mgr)
}

// SetForwardDialer routes Internet connections through fn (e.g. Manager.DialForward,
// which follows phone bonding) instead of the selector given at construction.
func (s *SOCKS5) SetForwardDialer(fn ForwardDialer) {
	s.router.setForwardDialer(fn)
}

// SetSubnets overrides the Virtual LAN IPv4 and IPv6 subnets recognized by the proxy.
func (s *SOCKS5) SetSubnets(v4, v6 netip.Prefix) {
	s.router.setSubnets(v4, v6)
}

// SetIPv6Mode sets the IPv6 DNS/routing mode ("auto", "v4-only", "off").
func (s *SOCKS5) SetIPv6Mode(mode string) {
	s.router.setIPv6Mode(mode)
}

// SetUserAgentMask enables/disables transparent plain-HTTP User-Agent masking.
func (s *SOCKS5) SetUserAgentMask(enabled bool, overrideUA string) {
	s.router.setUserAgentMask(enabled, overrideUA)
}

// Addr returns the active listening address once ListenAndServe or Serve has started.
func (s *SOCKS5) Addr() net.Addr {
	s.lnMu.RLock()
	defer s.lnMu.RUnlock()
	if s.ln == nil {
		return nil
	}
	return s.ln.Addr()
}

// ListenAndServe binds s.addr and serves SOCKS5 requests until ctx is canceled.
func (s *SOCKS5) ListenAndServe(ctx context.Context) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("socks5: listen %q: %w", s.addr, err)
	}
	defer ln.Close()
	return s.Serve(ctx, ln)
}

// Serve accepts and handles SOCKS5 connections on ln until ctx is canceled.
func (s *SOCKS5) Serve(ctx context.Context, ln net.Listener) error {
	s.lnMu.Lock()
	s.ln = ln
	s.lnMu.Unlock()
	return serveAcceptLoop(ctx, ln, s.HandleConn)
}

// HandleConn processes a single SOCKS5 client connection from greeting through relay.
func (s *SOCKS5) HandleConn(ctx context.Context, conn net.Conn) {
	closedByRelay := false
	defer func() {
		if !closedByRelay {
			_ = conn.Close()
		}
	}()

	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return
	}
	if err := negotiateNoAuth(conn); err != nil {
		return
	}

	cmd, host, port, err := readSOCKS5Request(conn)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		var repErr socksReplyErr
		if errors.As(err, &repErr) {
			_ = writeSOCKS5Reply(conn, repErr.code, netip.AddrFrom4([4]byte{}), 0)
		}
		return
	}

	switch cmd {
	case socksCmdConnect:
		remote, sess, _, dialErr := s.router.dialTCP(ctx, host, port)
		if dialErr != nil {
			_ = writeSOCKS5Reply(conn, mapDialErrorToSOCKS(dialErr), netip.AddrFrom4([4]byte{}), 0)
			return
		}
		if err := writeSOCKS5Reply(conn, socksRepSuccess, localBindIP(conn.LocalAddr()), 0); err != nil {
			_ = remote.Close()
			return
		}
		closedByRelay = true
		relayBidirectional(ctx, conn, remote, s.router.effectiveUserAgent(sess))

	case socksCmdUDPAssociate:
		s.handleUDPAssociate(ctx, conn)

	default:
		_ = writeSOCKS5Reply(conn, socksRepCmdUnsupported, netip.AddrFrom4([4]byte{}), 0)
	}
}

func negotiateNoAuth(conn net.Conn) error {
	var hdr [2]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return err
	}
	if hdr[0] != socksVersion || hdr[1] == 0 {
		return errors.New("socks5: invalid greeting")
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(conn, methods); err != nil {
		return err
	}
	for _, m := range methods {
		if m == socksAuthNone {
			_, err := conn.Write([]byte{socksVersion, socksAuthNone})
			return err
		}
	}
	_, _ = conn.Write([]byte{socksVersion, socksAuthNoAcc})
	return errors.New("socks5: client did not offer no-auth")
}

type socksReplyErr struct {
	code byte
	msg  string
}

func (e socksReplyErr) Error() string { return e.msg }

func readSOCKS5Request(r io.Reader) (cmd byte, host string, port uint16, err error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, "", 0, err
	}
	if hdr[0] != socksVersion {
		return 0, "", 0, errors.New("socks5: bad request version")
	}
	host, port, err = readSOCKS5AddrPort(r, hdr[3])
	if err != nil {
		return 0, "", 0, err
	}
	return hdr[1], host, port, nil
}

func readSOCKS5AddrPort(r io.Reader, atyp byte) (string, uint16, error) {
	var host string
	switch atyp {
	case socksATYPIPv4:
		var ip4 [4]byte
		if _, err := io.ReadFull(r, ip4[:]); err != nil {
			return "", 0, err
		}
		host = netip.AddrFrom4(ip4).String()
	case socksATYPDomain:
		var lenBuf [1]byte
		if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
			return "", 0, err
		}
		dom := make([]byte, lenBuf[0])
		if _, err := io.ReadFull(r, dom); err != nil {
			return "", 0, err
		}
		host = string(dom)
	case socksATYPIPv6:
		var ip16 [16]byte
		if _, err := io.ReadFull(r, ip16[:]); err != nil {
			return "", 0, err
		}
		host = netip.AddrFrom16(ip16).Unmap().String()
	default:
		return "", 0, socksReplyErr{code: socksRepAddrUnsupported, msg: fmt.Sprintf("socks5: unsupported atyp 0x%02x", atyp)}
	}
	var portBuf [2]byte
	if _, err := io.ReadFull(r, portBuf[:]); err != nil {
		return "", 0, err
	}
	return host, binary.BigEndian.Uint16(portBuf[:]), nil
}

func writeSOCKS5Reply(w io.Writer, rep byte, bindIP netip.Addr, bindPort uint16) error {
	bindIP = bindIP.Unmap()
	if !bindIP.IsValid() {
		bindIP = netip.AddrFrom4([4]byte{})
	}
	var msg []byte
	if bindIP.Is4() {
		a := bindIP.As4()
		msg = make([]byte, 10)
		msg[0] = socksVersion
		msg[1] = rep
		msg[2] = 0x00
		msg[3] = socksATYPIPv4
		copy(msg[4:8], a[:])
		binary.BigEndian.PutUint16(msg[8:10], bindPort)
	} else {
		a := bindIP.As16()
		msg = make([]byte, 22)
		msg[0] = socksVersion
		msg[1] = rep
		msg[2] = 0x00
		msg[3] = socksATYPIPv6
		copy(msg[4:20], a[:])
		binary.BigEndian.PutUint16(msg[20:22], bindPort)
	}
	_, err := w.Write(msg)
	return err
}

func localBindIP(addr net.Addr) netip.Addr {
	if addr == nil {
		return netip.AddrFrom4([4]byte{127, 0, 0, 1})
	}
	if ta, ok := addr.(*net.TCPAddr); ok {
		if ip, ok := netip.AddrFromSlice(ta.IP); ok {
			return ip.Unmap()
		}
	}
	return netip.AddrFrom4([4]byte{127, 0, 0, 1})
}

func mapDialErrorToSOCKS(err error) byte {
	switch {
	case errors.Is(err, errBlocked):
		return socksRepNotAllowed
	case errors.Is(err, errNoSession):
		return socksRepNetUnreachable
	case errors.Is(err, errLANUnreachable):
		return socksRepHostUnreachable
	case errors.Is(err, session.ErrStreamRefused):
		return socksRepConnRefused
	default:
		return socksRepFailure
	}
}

func (s *SOCKS5) handleUDPAssociate(ctx context.Context, ctrlConn net.Conn) {
	bindIP := localBindIP(ctrlConn.LocalAddr())
	if bindIP.IsUnspecified() {
		bindIP = netip.AddrFrom4([4]byte{127, 0, 0, 1})
	}
	pc, err := net.ListenPacket("udp", net.JoinHostPort(bindIP.String(), "0"))
	if err != nil {
		_ = writeSOCKS5Reply(ctrlConn, socksRepFailure, bindIP, 0)
		return
	}
	defer pc.Close()

	udpAddr, ok := pc.LocalAddr().(*net.UDPAddr)
	if !ok {
		_ = writeSOCKS5Reply(ctrlConn, socksRepFailure, bindIP, 0)
		return
	}
	boundIP, _ := netip.AddrFromSlice(udpAddr.IP)
	boundIP = boundIP.Unmap()
	if !boundIP.IsValid() {
		boundIP = bindIP
	}
	if err := writeSOCKS5Reply(ctrlConn, socksRepSuccess, boundIP, uint16(udpAddr.Port)); err != nil {
		return
	}

	var expectedPeerIP netip.Addr
	if ta, ok := ctrlConn.RemoteAddr().(*net.TCPAddr); ok {
		if ip, ok := netip.AddrFromSlice(ta.IP); ok {
			expectedPeerIP = ip.Unmap()
		}
	}

	assoc := &socksUDPAssoc{
		socks:  s,
		pc:     pc,
		peerIP: expectedPeerIP,
		flows:  make(map[udpAssocFlowKey]udpAssocBinding),
	}
	defer assoc.cleanup()

	assocCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	stop := context.AfterFunc(assocCtx, func() {
		_ = pc.Close()
		_ = ctrlConn.Close()
	})
	defer stop()

	// RFC 1928 §7: UDP association terminates when the TCP control connection closes.
	go func() {
		defer cancel()
		var buf [64]byte
		for {
			if _, err := ctrlConn.Read(buf[:]); err != nil {
				return
			}
		}
	}()

	buf := make([]byte, 64*1024)
	for {
		n, senderAddr, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		udpSender, ok := senderAddr.(*net.UDPAddr)
		if !ok {
			continue
		}
		senderIP, ok := netip.AddrFromSlice(udpSender.IP)
		if !ok {
			continue
		}
		senderIP = senderIP.Unmap()
		if assoc.peerIP.IsValid() && senderIP != assoc.peerIP {
			continue
		}

		frag, host, port, payload, err := parseSOCKS5UDPDatagram(buf[:n])
		if err != nil || frag != 0 || port == 0 {
			continue
		}
		assoc.recordClientAddr(udpSender)

		ips, err := s.router.resolveHost(assocCtx, host)
		if err != nil || len(ips) == 0 {
			continue
		}
		dstIP := ips[0]
		sess, _, selErr := s.router.selectSession(dstIP)
		if selErr != nil || sess == nil {
			continue
		}
		dstAP := netip.AddrPortFrom(dstIP, port)
		flowID, ok := assoc.ensureFlow(sess, uint16(udpSender.Port), dstAP)
		if !ok {
			continue
		}
		_ = sess.SendUDPFlow(flowID, uint16(udpSender.Port), dstAP, payload)
	}
}

type udpAssocFlowKey struct {
	sess    *session.Session
	srcPort uint16
	dst     netip.AddrPort
}

type udpAssocBinding struct {
	flowID  uint16
	release func()
}

type socksUDPAssoc struct {
	socks *SOCKS5
	pc    net.PacketConn

	mu         sync.Mutex
	peerIP     netip.Addr
	clientAddr *net.UDPAddr
	flows      map[udpAssocFlowKey]udpAssocBinding
}

func (a *socksUDPAssoc) recordClientAddr(addr *net.UDPAddr) {
	a.mu.Lock()
	a.clientAddr = addr
	a.mu.Unlock()
}

func (a *socksUDPAssoc) currentClientAddr() *net.UDPAddr {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.clientAddr
}

func (a *socksUDPAssoc) ensureFlow(sess *session.Session, srcPort uint16, dst netip.AddrPort) (uint16, bool) {
	key := udpAssocFlowKey{sess: sess, srcPort: srcPort, dst: dst}
	a.mu.Lock()
	if existing, ok := a.flows[key]; ok {
		a.mu.Unlock()
		return existing.flowID, true
	}
	a.mu.Unlock()

	flowID, release, err := sess.AllocUDPFlowHandler(func(_ uint16, pkt proto.UDPDatagramPayload) {
		remoteIP := pkt.DstIP.Unmap()
		if !remoteIP.IsValid() {
			remoteIP = dst.Addr()
		}
		remotePort := pkt.SrcPort
		if remotePort == 0 {
			remotePort = dst.Port()
		}
		a.sendReply(remoteIP, remotePort, pkt.Data)
	})
	if err != nil {
		return 0, false
	}

	a.mu.Lock()
	if existing, ok := a.flows[key]; ok {
		a.mu.Unlock()
		release()
		return existing.flowID, true
	}
	a.flows[key] = udpAssocBinding{flowID: flowID, release: release}
	a.mu.Unlock()
	return flowID, true
}

func (a *socksUDPAssoc) cleanup() {
	a.mu.Lock()
	bindings := make([]udpAssocBinding, 0, len(a.flows))
	for _, b := range a.flows {
		bindings = append(bindings, b)
	}
	clear(a.flows)
	a.mu.Unlock()

	for _, b := range bindings {
		b.release()
	}
}

func (a *socksUDPAssoc) sendReply(remoteIP netip.Addr, remotePort uint16, data []byte) {
	client := a.currentClientAddr()
	if client == nil {
		return
	}
	pkt := encodeSOCKS5UDPDatagram(remoteIP, remotePort, data)
	_, _ = a.pc.WriteTo(pkt, client)
}

func parseSOCKS5UDPDatagram(pkt []byte) (frag byte, host string, port uint16, payload []byte, err error) {
	if len(pkt) < 10 {
		return 0, "", 0, nil, errors.New("socks5: UDP packet too short")
	}
	if pkt[0] != 0 || pkt[1] != 0 {
		return 0, "", 0, nil, errors.New("socks5: non-zero UDP RSV")
	}
	frag = pkt[2]
	atyp := pkt[3]
	off := 4
	switch atyp {
	case socksATYPIPv4:
		if len(pkt) < off+4+2 {
			return 0, "", 0, nil, errors.New("socks5: truncated IPv4 UDP packet")
		}
		host = netip.AddrFrom4([4]byte(pkt[off : off+4])).String()
		off += 4
	case socksATYPDomain:
		if len(pkt) < off+1 {
			return 0, "", 0, nil, errors.New("socks5: truncated domain UDP packet")
		}
		dlen := int(pkt[off])
		off++
		if len(pkt) < off+dlen+2 {
			return 0, "", 0, nil, errors.New("socks5: truncated domain UDP body")
		}
		host = string(pkt[off : off+dlen])
		off += dlen
	case socksATYPIPv6:
		if len(pkt) < off+16+2 {
			return 0, "", 0, nil, errors.New("socks5: truncated IPv6 UDP packet")
		}
		host = netip.AddrFrom16([16]byte(pkt[off : off+16])).Unmap().String()
		off += 16
	default:
		return 0, "", 0, nil, errors.New("socks5: unsupported UDP ATYP")
	}
	port = binary.BigEndian.Uint16(pkt[off : off+2])
	off += 2
	return frag, host, port, pkt[off:], nil
}

func encodeSOCKS5UDPDatagram(ip netip.Addr, port uint16, data []byte) []byte {
	ip = ip.Unmap()
	if !ip.IsValid() {
		ip = netip.AddrFrom4([4]byte{})
	}
	var hdr []byte
	if ip.Is4() {
		a := ip.As4()
		hdr = make([]byte, 10+len(data))
		hdr[3] = socksATYPIPv4
		copy(hdr[4:8], a[:])
		binary.BigEndian.PutUint16(hdr[8:10], port)
		copy(hdr[10:], data)
		return hdr
	}
	a := ip.As16()
	hdr = make([]byte, 22+len(data))
	hdr[3] = socksATYPIPv6
	copy(hdr[4:20], a[:])
	binary.BigEndian.PutUint16(hdr[20:22], port)
	copy(hdr[22:], data)
	return hdr
}
