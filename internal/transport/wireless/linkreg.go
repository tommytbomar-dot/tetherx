package wireless

import (
	"net"
	"net/netip"
	"sync"
)

// LinkInfo describes a live Wi-Fi link: the phone's address, the laptop's local
// address on the hotspot, and that address's interface (resolved at dial time, so
// it is still known after the interface is gone).
type LinkInfo struct {
	Serial string
	Phone  netip.Addr
	Local  netip.Addr
	Ifname string
}

var liveLinks = struct {
	sync.Mutex
	m map[*tlsLink]LinkInfo
}{m: make(map[*tlsLink]LinkInfo)}

func trackLink(l *tlsLink) *tlsLink {
	info := LinkInfo{Serial: l.serial}
	if a, ok := l.conn.RemoteAddr().(*net.TCPAddr); ok {
		info.Phone = a.AddrPort().Addr().Unmap()
	}
	if a, ok := l.conn.LocalAddr().(*net.TCPAddr); ok {
		info.Local = a.AddrPort().Addr().Unmap()
		info.Ifname = ifaceOfAddr(info.Local)
	}
	liveLinks.Lock()
	liveLinks.m[l] = info
	liveLinks.Unlock()
	return l
}

func untrackLink(l *tlsLink) {
	liveLinks.Lock()
	delete(liveLinks.m, l)
	liveLinks.Unlock()
}

func ifaceOfAddr(a netip.Addr) string {
	ifs, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifi := range ifs {
		addrs, _ := ifi.Addrs()
		for _, ad := range addrs {
			if n, ok := ad.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(n.IP); ok && ip.Unmap() == a {
					return ifi.Name
				}
			}
		}
	}
	return ""
}

// LiveLinks lists the open Wi-Fi links.
func LiveLinks() []LinkInfo {
	liveLinks.Lock()
	defer liveLinks.Unlock()
	out := make([]LinkInfo, 0, len(liveLinks.m))
	for _, info := range liveLinks.m {
		out = append(out, info)
	}
	return out
}

// CloseLinks closes every open Wi-Fi link matching match (its session then ends at
// once instead of after the dead timeout) and returns the closed links.
func CloseLinks(match func(LinkInfo) bool) []LinkInfo {
	liveLinks.Lock()
	var hit []*tlsLink
	var infos []LinkInfo
	for l, info := range liveLinks.m {
		if match(info) {
			hit = append(hit, l)
			infos = append(infos, info)
		}
	}
	liveLinks.Unlock()
	for _, l := range hit {
		_ = l.Close()
	}
	return infos
}

// GoneMatcher maps a hard "phone unreachable" event to the links it kills: the
// hotspot interface went down/away (NetLinkGone), the laptop's address on it was
// removed (NetAddrRemoved), or the phone's ARP entry failed (NetNeighFailed).
// It returns nil for other events.
func GoneMatcher(ev NetEvent) func(LinkInfo) bool {
	switch ev.Kind {
	case NetLinkGone:
		if ev.Ifname == "" {
			return nil
		}
		return func(i LinkInfo) bool { return i.Ifname == ev.Ifname }
	case NetAddrRemoved, NetNeighFailed:
		a, err := netip.ParseAddr(ev.Addr)
		if err != nil {
			return nil
		}
		if ev.Kind == NetAddrRemoved {
			return func(i LinkInfo) bool { return i.Local == a }
		}
		return func(i LinkInfo) bool { return i.Phone == a }
	}
	return nil
}
