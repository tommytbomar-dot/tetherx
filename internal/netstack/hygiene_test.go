package netstack

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/session"
)

func TestIsNonUnicastDst(t *testing.T) {
	s := &Stack{cfg: Config{SubnetV4: defaultSubnetV4}}
	for addr, want := range map[string]bool{
		"239.255.255.250": true, "224.0.0.251": true, "255.255.255.255": true,
		"10.214.0.255": true, "0.0.0.0": true, "ff02::1": true, "ff05::c": true, "::": true,
		"10.214.0.10": false, "93.184.216.34": false, "fd7e:7e40::10": false, "2001:db8::1": false,
	} {
		if got := s.isNonUnicastDst(netip.MustParseAddr(addr)); got != want {
			t.Errorf("isNonUnicastDst(%s) = %v, want %v", addr, got, want)
		}
	}
}

// Host multicast/broadcast written into tetherx0 (WS-Discovery, SSDP, mDNS) must not
// open flows nor be reflected back into the TUN.
func TestForwardMulticastNotReflectedIntoTUN(t *testing.T) {
	mgr := session.NewManager(nil)
	linkPC, linkPhone := newPipeLinkPair("mc-dev")
	defer linkPC.Close()
	defer linkPhone.Close()
	stk, err := New(Config{}, mgr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stk.Close()
	tunOut := make(chan []byte, 32)
	stk.AttachTUN(chanWriter(tunOut))

	host := netip.MustParseAddr("10.214.0.1")
	for _, dst := range []string{"239.255.255.250", "224.0.0.251", "255.255.255.255", "10.214.0.255"} {
		stk.InjectForwardPacket(buildIPv4UDPPacket(host, netip.MustParseAddr(dst), 40000, 3702, []byte("<probe/>")))
	}
	stk.InjectForwardPacket(buildIPv6UDPPacket(netip.MustParseAddr("fd7e:7e40::1"), netip.MustParseAddr("ff02::c"), 40000, 3702, []byte("<probe/>")))
	stk.InjectReversePacket("mc-dev", buildIPv4UDPPacket(netip.MustParseAddr("10.214.0.10"), netip.MustParseAddr("224.0.0.251"), 5353, 5353, []byte("mdns")))

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	select {
	case pkt := <-tunOut:
		_, src, dst, _ := session.ParseIPAddrs(pkt)
		t.Fatalf("netstack reflected a packet into the TUN: %s -> %s (%d bytes)", src, dst, len(pkt))
	case <-ctx.Done():
	}
	if flows := stk.ActiveFlows(); len(flows) != 0 {
		t.Fatalf("multicast/broadcast opened %d flows: %+v", len(flows), flows)
	}
}
