package netstack

import (
	"net/netip"

	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
)

// isNonUnicastDst reports whether dst is a destination the netstack must never
// terminate, relay, or reflect: multicast (224.0.0.0/4, ff00::/8), the limited
// broadcast 255.255.255.255, the unspecified address, or the directed broadcast of
// the TetherX subnet. The host kernel sends such packets (SSDP 239.255.255.250,
// WS-Discovery :3702, mDNS, MLD/RS) into tetherx0; accepting them in promiscuous
// mode made the netstack open UDP flows for them and echo packets back into the TUN.
func (s *Stack) isNonUnicastDst(dst netip.Addr) bool {
	dst = dst.Unmap()
	if !dst.IsValid() || dst.IsUnspecified() || dst.IsMulticast() {
		return true
	}
	if dst.Is4() {
		if dst == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
			return true
		}
		if p := s.cfg.SubnetV4; p.IsValid() && p.Bits() < 31 && p.Contains(dst) && dst == lastAddr4(p) {
			return true
		}
	}
	return false
}

// lastAddr4 returns the all-ones host address (directed broadcast) of IPv4 prefix p.
func lastAddr4(p netip.Prefix) netip.Addr {
	a := p.Masked().Addr().As4()
	hostBits := 32 - p.Bits()
	v := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])
	v |= (uint32(1) << hostBits) - 1
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

// pktDstNonUnicast parses pkt's destination and reports whether it is non-unicast.
func (s *Stack) pktDstNonUnicast(pkt []byte) bool {
	_, _, dst, ok := parseDstFast(pkt)
	return ok && s.isNonUnicastDst(dst)
}

func parseDstFast(pkt []byte) (uint8, netip.Addr, netip.Addr, bool) {
	if len(pkt) < 1 {
		return 0, netip.Addr{}, netip.Addr{}, false
	}
	switch pkt[0] >> 4 {
	case 4:
		if len(pkt) < 20 {
			return 0, netip.Addr{}, netip.Addr{}, false
		}
		return 4, netip.AddrFrom4([4]byte(pkt[12:16])), netip.AddrFrom4([4]byte(pkt[16:20])), true
	case 6:
		if len(pkt) < 40 {
			return 0, netip.Addr{}, netip.Addr{}, false
		}
		return 6, netip.AddrFrom16([16]byte(pkt[8:24])), netip.AddrFrom16([16]byte(pkt[24:40])), true
	}
	return 0, netip.Addr{}, netip.Addr{}, false
}

// tunOutBuf flattens outbound packets for the TUN pump into one reused buffer
// (TUN writes are synchronous), instead of allocating a fresh slice per packet.
type tunOutBuf struct{ b []byte }

func (t *tunOutBuf) flatten(slices [][]byte, size int) []byte {
	if cap(t.b) < size {
		t.b = make([]byte, 0, max(size, 2048))
	}
	out := t.b[:0]
	for _, sl := range slices {
		out = append(out, sl...)
	}
	t.b = out
	return out
}

// pumpTUNOutbound drains Forward Tether packets to the TUN. It reuses one flatten
// buffer (the TUN write is synchronous) and drops non-unicast destinations, so
// gVisor-originated multicast (MLD/NDP) is never written into tetherx0.
func (s *Stack) pumpTUNOutbound(ep *channel.Endpoint) {
	var out tunOutBuf
	for {
		pb := ep.ReadContext(s.ctx)
		if pb == nil {
			return
		}
		raw := out.flatten(pb.AsSlices(), pb.Size())
		pb.DecRef()
		if len(raw) > 0 && !s.pktDstNonUnicast(raw) {
			s.writeTUN(raw)
		}
	}
}
