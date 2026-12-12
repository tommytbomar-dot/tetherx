package main

import (
	"time"

	"github.com/tetherx/tetherx/internal/transport/wireless"
)

// Hard Wi-Fi loss signals. The 25 s dead timeout rides out a weak link, but some
// events mean the phone is certainly unreachable: the hotspot interface went down
// or was removed, or the laptop's hotspot address was removed. Those close the
// matching Wi-Fi links at once, so the gateway hold-down (and session resume)
// starts immediately instead of 25 s later. A failed ARP entry for the phone is
// softer (a stalled weak link can miss three ARP probes), so it only closes a link
// whose session has also been silent for neighFailedMinSilence.
const neighFailedMinSilence = 8 * time.Second

// onWirelessGoneEvent closes the Wi-Fi links an event proves dead; it reports
// whether ev was a "gone" event.
func (d *daemonRuntime) onWirelessGoneEvent(ev wireless.NetEvent) bool {
	match := wireless.GoneMatcher(ev)
	if match == nil {
		return ev.Kind == wireless.NetLinkGone || ev.Kind == wireless.NetAddrRemoved || ev.Kind == wireless.NetNeighFailed
	}
	if ev.Kind == wireless.NetNeighFailed {
		hard := match
		match = func(i wireless.LinkInfo) bool {
			return hard(i) && d.wirelessSilentFor(i.Serial) >= neighFailedMinSilence
		}
	}
	for _, l := range wireless.CloseLinks(match) {
		d.logf("warn", "Wi-Fi phone %s (%s) unreachable: %s; closing its session now", l.Serial, l.Phone, goneReason(ev))
	}
	return true
}

// wirelessSilentFor reports how long serial's session has not heard from the phone
// (0 when unknown, so an unknown session is never closed on a soft signal).
func (d *daemonRuntime) wirelessSilentFor(serial string) time.Duration {
	if d.mgr == nil {
		return 0
	}
	s := d.mgr.BySerial(serial)
	if s == nil {
		return 0
	}
	last := s.Stats().LastPong
	if last.IsZero() {
		return 0
	}
	return time.Since(last)
}

func goneReason(ev wireless.NetEvent) string {
	switch ev.Kind {
	case wireless.NetLinkGone:
		return "interface " + ev.Ifname + " went down"
	case wireless.NetAddrRemoved:
		return "address " + ev.Addr + " removed from " + ev.Ifname
	default:
		return "ARP for " + ev.Addr + " failed"
	}
}
