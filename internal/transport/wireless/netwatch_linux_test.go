//go:build linux

package wireless

import (
	"encoding/binary"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func rtattr(typ uint16, payload []byte) []byte {
	l := 4 + len(payload)
	b := make([]byte, (l+3)&^3)
	binary.NativeEndian.PutUint16(b[0:2], uint16(l))
	binary.NativeEndian.PutUint16(b[2:4], typ)
	copy(b[4:], payload)
	return b
}

func neighMsg(typ uint16, state uint16, ip, mac []byte) syscall.NetlinkMessage {
	nd := make([]byte, unix.SizeofNdMsg)
	nd[0] = unix.AF_INET
	binary.NativeEndian.PutUint32(nd[4:8], 7)
	binary.NativeEndian.PutUint16(nd[8:10], state)
	data := append(nd, rtattr(unix.NDA_DST, ip)...)
	if mac != nil {
		data = append(data, rtattr(unix.NDA_LLADDR, mac)...)
	}
	return syscall.NetlinkMessage{Header: syscall.NlMsghdr{Type: typ}, Data: data}
}

func TestNetWatchNeighborTransitions(t *testing.T) {
	w := newNetWatchState()
	name := func(int) string { return "wlp0s20f3" }
	ip := []byte{10, 42, 0, 70}
	mac := []byte{0x64, 0x9d, 0x38, 0x2b, 0xf2, 0xbe}

	if _, ok := w.parse(neighMsg(unix.RTM_NEWNEIGH, unix.NUD_INCOMPLETE, ip, nil), name); ok {
		t.Fatal("incomplete neighbor reported")
	}
	ev, ok := w.parse(neighMsg(unix.RTM_NEWNEIGH, unix.NUD_REACHABLE, ip, mac), name)
	if !ok || ev.Kind != NetNeighAppeared || ev.Addr != "10.42.0.70" || ev.MAC != "64:9d:38:2b:f2:be" || ev.Ifname != "wlp0s20f3" {
		t.Fatalf("got %+v %v", ev, ok)
	}
	if _, ok := w.parse(neighMsg(unix.RTM_NEWNEIGH, unix.NUD_STALE, ip, mac), name); ok {
		t.Fatal("REACHABLE->STALE reported again")
	}
	w.parse(neighMsg(unix.RTM_DELNEIGH, unix.NUD_STALE, ip, mac), name)
	if _, ok := w.parse(neighMsg(unix.RTM_NEWNEIGH, unix.NUD_STALE, ip, mac), name); !ok {
		t.Fatal("neighbor back after delete not reported")
	}
	if _, ok := w.parse(neighMsg(unix.RTM_NEWNEIGH, unix.NUD_REACHABLE, []byte{10, 214, 0, 10}, mac), func(int) string { return "tetherx0" }); ok {
		t.Fatal("tetherx0 neighbor reported")
	}
}

func TestNetWatchLinkAndAddr(t *testing.T) {
	w := newNetWatchState()
	name := func(int) string { return "wlp0s20f3" }
	link := func(flags uint32) syscall.NetlinkMessage {
		ifi := make([]byte, unix.SizeofIfInfomsg)
		binary.NativeEndian.PutUint32(ifi[4:8], 3)
		binary.NativeEndian.PutUint32(ifi[8:12], flags)
		return syscall.NetlinkMessage{Header: syscall.NlMsghdr{Type: unix.RTM_NEWLINK}, Data: append(ifi, rtattr(unix.IFLA_IFNAME, []byte("wlp0s20f3\x00"))...)}
	}
	if _, ok := w.parse(link(unix.IFF_UP), name); ok {
		t.Fatal("up but not running reported")
	}
	if ev, ok := w.parse(link(unix.IFF_UP|unix.IFF_RUNNING), name); !ok || ev.Kind != NetLinkUp || ev.Ifname != "wlp0s20f3" {
		t.Fatalf("link up: %+v %v", ev, ok)
	}
	if _, ok := w.parse(link(unix.IFF_UP|unix.IFF_RUNNING), name); ok {
		t.Fatal("still-up link reported twice")
	}

	ifa := make([]byte, unix.SizeofIfAddrmsg)
	ifa[0] = unix.AF_INET
	binary.NativeEndian.PutUint32(ifa[4:8], 3)
	addr := syscall.NetlinkMessage{Header: syscall.NlMsghdr{Type: unix.RTM_NEWADDR}, Data: append(ifa, rtattr(unix.IFA_LOCAL, []byte{10, 42, 0, 1})...)}
	if ev, ok := w.parse(addr, name); !ok || ev.Kind != NetAddrAdded || ev.Addr != "10.42.0.1" {
		t.Fatalf("addr: %+v %v", ev, ok)
	}
}
