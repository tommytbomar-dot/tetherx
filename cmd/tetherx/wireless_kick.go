package main

import (
	"context"
	"math/rand/v2"
	"net/netip"
	"time"

	"github.com/tetherx/tetherx/internal/transport"
	"github.com/tetherx/tetherx/internal/transport/wireless"
)

// Event-driven Wi-Fi reconnect. A phone on the laptop's hotspot comes back when
// (1) the hotspot interface is up again (NetworkManager restored it after a resume
// or restart), (2) the phone re-associated and took its DHCP lease (a new neighbor
// entry appears, dnsmasq/ARP), or (3) something else says so (wireless.Kick, e.g.
// a resume hook). Each of those resets every reconnect loop to its fast schedule
// and starts one for paired phones that had none, so the phone is redialed within
// a few hundred milliseconds of being reachable instead of on the next backoff tick.

// runWirelessWatch feeds host network events and wireless.Kick requests into
// kickWireless until ctx ends.
func (d *daemonRuntime) runWirelessWatch(ctx context.Context) {
	d.wg.Add(2)
	go func() {
		defer d.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case reason := <-wireless.Kicks():
				d.kickWireless(ctx, reason)
			}
		}
	}()
	go func() {
		defer d.wg.Done()
		if err := wireless.WatchNetwork(ctx, func(ev wireless.NetEvent) { d.onWirelessNetEvent(ctx, ev) }); err != nil && ctx.Err() == nil {
			d.logf("info", "network change events unavailable (%v); Wi-Fi phones are re-checked every few seconds instead", err)
		}
	}()
}

// onWirelessNetEvent kicks the reconnect loops for a host network change that may
// have made a paired phone reachable.
func (d *daemonRuntime) onWirelessNetEvent(ctx context.Context, ev wireless.NetEvent) {
	if d.onWirelessGoneEvent(ev) { // hard loss signals (wireless_gone.go)
		return
	}
	switch ev.Kind {
	case wireless.NetLinkUp:
		d.kickWireless(ctx, "interface "+ev.Ifname+" up")
	case wireless.NetAddrAdded:
		d.kickWireless(ctx, "address "+ev.Addr+" on "+ev.Ifname)
	case wireless.NetNeighAppeared:
		if a, err := netip.ParseAddr(ev.Addr); err != nil || !a.Is4() || !a.IsPrivate() {
			return
		}
		// Any new station may be a paired phone (possibly with a new DHCP address,
		// which the probe's neighbor scan then finds), so kick when one is missing.
		d.kickWireless(ctx, "neighbor "+ev.Addr+" on "+ev.Ifname)
	}
}

// kickWireless resets the reconnect backoff: every running reconnect loop retries
// right away, a loop is started for each paired phone that is not connected, and
// the periodic scan runs now. Cheap when nothing is missing.
func (d *daemonRuntime) kickWireless(ctx context.Context, reason string) {
	if d.wirelessStore == nil || ctx.Err() != nil {
		return
	}
	var missing []string
	for _, peer := range d.wirelessStore.List() {
		if s := d.mgr.BySerial(peer.DeviceID); s != nil && !s.IsClosed() && s.Stats().Transport == transport.KindWireless {
			continue
		}
		missing = append(missing, peer.DeviceID)
	}
	if len(missing) == 0 {
		return
	}
	d.devMu.Lock()
	scanNow := d.wirelessScanNow
	d.devMu.Unlock()
	if scanNow != nil {
		select {
		case scanNow <- struct{}{}:
		default:
		}
	}
	for _, serial := range missing {
		d.retryWirelessSoon(ctx, serial) // wakes a running loop, or starts one
	}
	_ = reason // kicks are frequent and cheap; not logged
}

// nextWirelessRetryDelay grows the reconnect delay by half, clamped to
// [wirelessRetryMin, wirelessRetryMax], with ±10% jitter so phones are not probed in
// lockstep. While nothing kicks the loop it settles at ~wirelessRetryMax for good.
func nextWirelessRetryDelay(delay time.Duration) time.Duration {
	next := min(max(wirelessRetryMin, delay*3/2), wirelessRetryMax)
	return time.Duration(float64(next) * (0.9 + 0.2*rand.Float64()))
}
