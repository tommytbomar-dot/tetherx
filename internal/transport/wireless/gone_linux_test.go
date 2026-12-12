//go:build linux

package wireless

import (
	"encoding/binary"
	"net"
	"net/netip"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestNetWatchGoneEvents(t *testing.T) {
	w := newNetWatchState()
	name := func(int) string { return "wlp0s20f3" }
	link := func(typ uint16, flags uint32) syscall.NetlinkMessage {
		ifi := make([]byte, unix.SizeofIfInfomsg)
		binary.NativeEndian.PutUint32(ifi[4:8], 3)
		binary.NativeEndian.PutUint32(ifi[8:12], flags)
		return syscall.NetlinkMessage{Header: syscall.NlMsghdr{Type: typ}, Data: append(ifi, rtattr(unix.IFLA_IFNAME, []byte("wlp0s20f3\x00"))...)}
	}
	w.parse(link(unix.RTM_NEWLINK, unix.IFF_UP|unix.IFF_RUNNING), name)
	if ev, ok := w.parse(link(unix.RTM_NEWLINK, unix.IFF_UP), name); !ok || ev.Kind != NetLinkGone || ev.Ifname != "wlp0s20f3" {
		t.Fatalf("carrier loss: %+v %v", ev, ok)
	}
	if _, ok := w.parse(link(unix.RTM_NEWLINK, 0), name); ok {
		t.Fatal("still-down link reported twice")
	}
	if ev, ok := w.parse(link(unix.RTM_DELLINK, 0), name); !ok || ev.Kind != NetLinkGone {
		t.Fatalf("dellink: %+v %v", ev, ok)
	}

	ifa := make([]byte, unix.SizeofIfAddrmsg)
	ifa[0] = unix.AF_INET
	binary.NativeEndian.PutUint32(ifa[4:8], 3)
	del := syscall.NetlinkMessage{Header: syscall.NlMsghdr{Type: unix.RTM_DELADDR}, Data: append(ifa, rtattr(unix.IFA_LOCAL, []byte{10, 42, 0, 1})...)}
	if ev, ok := w.parse(del, name); !ok || ev.Kind != NetAddrRemoved || ev.Addr != "10.42.0.1" {
		t.Fatalf("deladdr: %+v %v", ev, ok)
	}

	ip := []byte{10, 42, 0, 70}
	w.parse(neighMsg(unix.RTM_NEWNEIGH, unix.NUD_REACHABLE, ip, nil), name)
	if ev, ok := w.parse(neighMsg(unix.RTM_NEWNEIGH, unix.NUD_FAILED, ip, nil), name); !ok || ev.Kind != NetNeighFailed || ev.Addr != "10.42.0.70" {
		t.Fatalf("neigh failed: %+v %v", ev, ok)
	}
	if _, ok := w.parse(neighMsg(unix.RTM_NEWNEIGH, unix.NUD_FAILED, ip, nil), name); ok {
		t.Fatal("FAILED reported twice without a transition")
	}
	w.parse(neighMsg(unix.RTM_NEWNEIGH, unix.NUD_INCOMPLETE, ip, nil), name)
	if _, ok := w.parse(neighMsg(unix.RTM_NEWNEIGH, unix.NUD_FAILED, ip, nil), name); !ok {
		t.Fatal("FAILED after a re-probe not reported")
	}
}

func TestCloseLinksByGoneEvent(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	dial := func(serial string) *tlsLink {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		return trackLink(&tlsLink{conn: c, r: c, serial: serial})
	}
	a := dial("phone-a")
	defer a.Close()
	if info := LiveLinks(); len(info) != 1 || info[0].Phone != netip.MustParseAddr("127.0.0.1") || info[0].Ifname != "lo" {
		t.Fatalf("live links: %+v", info)
	}
	if got := CloseLinks(GoneMatcher(NetEvent{Kind: NetNeighFailed, Addr: "10.42.0.70"})); len(got) != 0 {
		t.Fatalf("closed unrelated links: %+v", got)
	}
	if GoneMatcher(NetEvent{Kind: NetLinkUp, Ifname: "lo"}) != nil {
		t.Fatal("link-up is not a gone event")
	}
	got := CloseLinks(GoneMatcher(NetEvent{Kind: NetLinkGone, Ifname: "lo"}))
	if len(got) != 1 || got[0].Serial != "phone-a" {
		t.Fatalf("closed %+v", got)
	}
	if _, err := a.Write([]byte("x")); err == nil {
		t.Fatal("link still open")
	}
	if len(LiveLinks()) != 0 {
		t.Fatal("closed link still registered")
	}
	b := dial("phone-b")
	if got := CloseLinks(GoneMatcher(NetEvent{Kind: NetAddrRemoved, Addr: "127.0.0.1"})); len(got) != 1 || got[0].Serial != "phone-b" {
		t.Fatalf("addr removed closed %+v", got)
	}
	_ = b.Close()
}
