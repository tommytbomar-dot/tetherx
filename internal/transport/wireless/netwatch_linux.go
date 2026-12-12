//go:build linux

package wireless

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// WatchNetwork reports host network changes that mean "a phone may be reachable
// again" from an rtnetlink multicast socket (RTMGRP_LINK, RTMGRP_IPV4_IFADDR,
// RTMGRP_NEIGH; see rtnetlink(7)): interfaces coming up, IPv4 addresses added
// (the hotspot's 10.42.0.1 after NetworkManager restarts it), and neighbor entries
// becoming valid (a station that just took a DHCP lease or ARPed the gateway).
// Events on tetherx* and loopback are dropped. It blocks until ctx ends or the
// socket fails; receiving needs no privileges.
func WatchNetwork(ctx context.Context, fn func(NetEvent)) error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.NETLINK_ROUTE)
	if err != nil {
		return fmt.Errorf("wireless: netlink socket: %w", err)
	}
	sa := &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: unix.RTMGRP_LINK | unix.RTMGRP_IPV4_IFADDR | unix.RTMGRP_NEIGH}
	if err := unix.Bind(fd, sa); err != nil {
		_ = unix.Close(fd)
		return fmt.Errorf("wireless: netlink bind: %w", err)
	}
	f := os.NewFile(uintptr(fd), "rtnetlink")
	stop := context.AfterFunc(ctx, func() { _ = f.Close() })
	defer stop()
	defer f.Close()

	w := newNetWatchState()
	buf := make([]byte, 64<<10)
	for {
		n, err := f.Read(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, syscall.ENOBUFS) { // overrun: events were lost, treat as "something changed"
				fn(NetEvent{Kind: NetLinkUp})
				continue
			}
			return fmt.Errorf("wireless: netlink read: %w", err)
		}
		msgs, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			continue
		}
		for _, m := range msgs {
			if ev, ok := w.parse(m, ifaceName); ok {
				fn(ev)
			}
		}
	}
}

func ifaceName(index int) string {
	if ifi, err := net.InterfaceByIndex(index); err == nil {
		return ifi.Name
	}
	return ""
}

// netWatchState remembers what was already up/valid so only transitions are reported.
type netWatchState struct {
	linkUp      map[int32]bool
	neighSeen   map[string]bool // ip -> valid
	neighFailed map[string]bool // ip -> last state was FAILED
}

func newNetWatchState() *netWatchState {
	return &netWatchState{linkUp: make(map[int32]bool), neighSeen: make(map[string]bool), neighFailed: make(map[string]bool)}
}

const nudValid = unix.NUD_REACHABLE | unix.NUD_STALE | unix.NUD_DELAY | unix.NUD_PROBE | unix.NUD_PERMANENT | unix.NUD_NOARP

func ignoredIface(name string) bool {
	return name == "lo" || strings.HasPrefix(name, "tetherx")
}

// parse turns one rtnetlink message into an event, reporting only transitions.
func (w *netWatchState) parse(m syscall.NetlinkMessage, name func(int) string) (NetEvent, bool) {
	ne := binary.NativeEndian
	switch m.Header.Type {
	case unix.RTM_NEWLINK, unix.RTM_DELLINK:
		if len(m.Data) < unix.SizeofIfInfomsg {
			return NetEvent{}, false
		}
		index := int32(ne.Uint32(m.Data[4:8]))
		flags := ne.Uint32(m.Data[8:12])
		up := m.Header.Type == unix.RTM_NEWLINK && flags&unix.IFF_UP != 0 && flags&unix.IFF_RUNNING != 0
		was := w.linkUp[index]
		w.linkUp[index] = up
		if m.Header.Type == unix.RTM_DELLINK {
			delete(w.linkUp, index)
		}
		if !up {
			// Its neighbors are flushed with it; let them count as new when they return.
			for ip := range w.neighSeen {
				delete(w.neighSeen, ip)
			}
			if !was && m.Header.Type != unix.RTM_DELLINK {
				return NetEvent{}, false // was not up: no transition
			}
			ifname := attrString(m.Data[unix.SizeofIfInfomsg:], unix.IFLA_IFNAME)
			if ifname == "" && m.Header.Type == unix.RTM_NEWLINK {
				ifname = name(int(index))
			}
			if ifname == "" || ignoredIface(ifname) {
				return NetEvent{}, false
			}
			return NetEvent{Kind: NetLinkGone, Ifname: ifname}, true
		}
		if was {
			return NetEvent{}, false
		}
		ifname := attrString(m.Data[unix.SizeofIfInfomsg:], unix.IFLA_IFNAME)
		if ifname == "" {
			ifname = name(int(index))
		}
		if ignoredIface(ifname) {
			return NetEvent{}, false
		}
		return NetEvent{Kind: NetLinkUp, Ifname: ifname}, true
	case unix.RTM_NEWADDR, unix.RTM_DELADDR:
		if len(m.Data) < unix.SizeofIfAddrmsg || m.Data[0] != unix.AF_INET {
			return NetEvent{}, false
		}
		index := int(ne.Uint32(m.Data[4:8]))
		attrs := m.Data[unix.SizeofIfAddrmsg:]
		raw := attrBytes(attrs, unix.IFA_LOCAL)
		if raw == nil {
			raw = attrBytes(attrs, unix.IFA_ADDRESS)
		}
		addr, ok := netip.AddrFromSlice(raw)
		if !ok || addr.IsLoopback() {
			return NetEvent{}, false
		}
		ifname := name(index)
		if ignoredIface(ifname) {
			return NetEvent{}, false
		}
		kind := NetAddrAdded
		if m.Header.Type == unix.RTM_DELADDR {
			kind = NetAddrRemoved
		}
		return NetEvent{Kind: kind, Ifname: ifname, Addr: addr.Unmap().String()}, true
	case unix.RTM_NEWNEIGH, unix.RTM_DELNEIGH:
		if len(m.Data) < unix.SizeofNdMsg || m.Data[0] != unix.AF_INET {
			return NetEvent{}, false
		}
		index := int(ne.Uint32(m.Data[4:8]))
		state := ne.Uint16(m.Data[8:10])
		attrs := m.Data[unix.SizeofNdMsg:]
		addr, ok := netip.AddrFromSlice(attrBytes(attrs, unix.NDA_DST))
		if !ok {
			return NetEvent{}, false
		}
		ip := addr.Unmap().String()
		valid := m.Header.Type == unix.RTM_NEWNEIGH && state&nudValid != 0
		was := w.neighSeen[ip]
		failed := m.Header.Type == unix.RTM_NEWNEIGH && state&unix.NUD_FAILED != 0
		wasFailed := w.neighFailed[ip]
		if failed {
			w.neighFailed[ip] = true
		} else {
			delete(w.neighFailed, ip)
		}
		if !valid {
			delete(w.neighSeen, ip)
			if failed && !wasFailed {
				if ifname := name(index); !ignoredIface(ifname) {
					return NetEvent{Kind: NetNeighFailed, Ifname: ifname, Addr: ip}, true
				}
			}
			return NetEvent{}, false
		}
		w.neighSeen[ip] = true
		if was {
			return NetEvent{}, false
		}
		ifname := name(index)
		if ignoredIface(ifname) {
			return NetEvent{}, false
		}
		var mac string
		if hw := attrBytes(attrs, unix.NDA_LLADDR); len(hw) == 6 {
			mac = net.HardwareAddr(hw).String()
		}
		return NetEvent{Kind: NetNeighAppeared, Ifname: ifname, Addr: ip, MAC: mac}, true
	}
	return NetEvent{}, false
}

// attrBytes returns the payload of the first rtattr of type typ in b.
func attrBytes(b []byte, typ uint16) []byte {
	ne := binary.NativeEndian
	for len(b) >= 4 {
		l := int(ne.Uint16(b[0:2]))
		t := ne.Uint16(b[2:4]) &^ unix.NLA_F_NESTED
		if l < 4 || l > len(b) {
			return nil
		}
		if t == typ {
			return b[4:l]
		}
		adv := (l + 3) &^ 3
		if adv > len(b) {
			return nil
		}
		b = b[adv:]
	}
	return nil
}

func attrString(b []byte, typ uint16) string {
	return strings.TrimRight(string(attrBytes(b, typ)), "\x00")
}
