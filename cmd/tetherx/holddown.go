package main

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/control"
	"github.com/tetherx/tetherx/internal/dns"
	"github.com/tetherx/tetherx/internal/health"
	"github.com/tetherx/tetherx/internal/session"
	"github.com/tetherx/tetherx/internal/uplink"
)

// Gateway hold-down (make-before-break). When the last Forward phone drops, the
// system-wide gateway (default routes + DNS on tetherx0) stays up for
// [network] hold_down_seconds. Meanwhile new connections wait (bounded) for a phone
// instead of failing, and a phone coming back (same or other transport) just
// resumes them: apps, the hotspot TV and the browser never see the network vanish.
// Only when no phone returns in time are host routes restored, as before.

const holdHealthID = "gateway.holddown"

// holdDownUnit scales hold_down_seconds; tests shrink it.
var holdDownUnit = time.Second

type holdState int

const (
	holdIdle    holdState = iota
	holdHolding           // gateway kept up, no phone, timer running
	holdExpired           // hold ran out; gateway released until a phone returns
)

// gatewayHold is guarded by daemonRuntime.gwMu.
type gatewayHold struct {
	gate       *uplink.Gate
	state      holdState
	since      time.Time
	gen        uint64
	timer      *time.Timer
	releaseNow bool // next teardown skips the hold (explicit user action)
}

func holdDownFor(cfg config.Config) time.Duration {
	if cfg.Network.HoldDownSeconds <= 0 {
		return 0
	}
	return time.Duration(cfg.Network.HoldDownSeconds) * holdDownUnit
}

func holdWaitFor(cfg config.Config) time.Duration {
	if cfg.Network.HoldWaitSeconds <= 0 {
		return uplink.DefaultMaxWait
	}
	return time.Duration(cfg.Network.HoldWaitSeconds) * holdDownUnit
}

// noteUplinkLocked ends a hold when a Forward phone is present again. Call with gwMu.
func (d *daemonRuntime) noteUplinkLocked(hasForward bool, tunName string) {
	if !hasForward {
		return
	}
	h := &d.hold
	h.releaseNow = false
	switch h.state {
	case holdHolding:
		if h.timer != nil {
			h.timer.Stop()
			h.timer = nil
		}
		d.logf("info", "phone link back after %s; gateway on %s kept up (no network change)", time.Since(h.since).Round(100*time.Millisecond), tunName)
		if tunName != "" {
			d.setTUNStatus(control.TUNInfo{Available: true, Name: tunName, Reason: "gateway active"})
		}
		fallthrough
	case holdExpired:
		h.state = holdIdle
		health.Clear(holdHealthID)
	}
}

// holdGatewayLocked decides whether a gateway with no Forward phone stays up.
// It starts the hold-down on the first call; returns false when the gateway should
// be released now (hold disabled, explicit user action, or hold expired).
func (d *daemonRuntime) holdGatewayLocked(tunName string) bool {
	h := &d.hold
	holdDown := holdDownFor(d.getConfig())
	switch {
	case h.state == holdHolding:
		return true
	case h.state == holdExpired:
		return false
	case h.releaseNow || holdDown <= 0 || d.failoverEngaged():
		h.releaseNow = false
		health.Clear(holdHealthID)
		return false
	}
	h.state = holdHolding
	h.since = time.Now()
	h.gen++
	gen := h.gen
	h.timer = time.AfterFunc(holdDown, func() { d.expireGatewayHold(gen) })
	health.Set(holdHealthID, health.Warn,
		fmt.Sprintf("Phone link lost — holding connections for %ds", int(holdDown.Round(time.Second)/time.Second)),
		"The internet route stays up while TetherX waits for a phone; new connections pause instead of failing.",
		"Reconnect the phone (USB or Wi-Fi) or open the TetherX app on it.")
	d.setTUNStatus(control.TUNInfo{Available: true, Name: tunName, Reason: fmt.Sprintf("holding gateway (phone link lost, up to %s)", holdDown)})
	d.logf("warn", "phone link lost; keeping gateway on %s for up to %s so connections resume when a phone returns", tunName, holdDown)
	return true
}

// expireGatewayHold releases the gateway when no phone came back within the hold.
func (d *daemonRuntime) expireGatewayHold(gen uint64) {
	d.gwMu.Lock()
	h := &d.hold
	if h.gen != gen || h.state != holdHolding {
		d.gwMu.Unlock()
		return
	}
	h.state = holdExpired
	h.timer = nil
	held := time.Since(h.since).Round(time.Second)
	d.gwMu.Unlock()

	health.Set(holdHealthID, health.Crit,
		"No phone connected — internet is off",
		fmt.Sprintf("No phone came back within %s; host routes and DNS were restored.", held),
		"Reconnect a phone over USB or Wi-Fi.")
	d.logf("warn", "no phone returned within %s hold-down; releasing gateway", held)
	d.syncGateway()
	d.notifyFailover()
}

// updateUplinkGateLocked opens the waiting room while the gateway is up with a
// hold-down configured, and wakes waiters so they re-check for a phone.
func (d *daemonRuntime) updateUplinkGateLocked() {
	g := d.hold.gate
	if g == nil {
		return
	}
	cfg := d.getConfig()
	g.SetLimits(uplink.DefaultMaxWaiters, holdWaitFor(cfg))
	g.SetOpen(d.netMgr != nil && d.netMgr.Active() && holdDownFor(cfg) > 0)
}

// releaseGatewayHold makes the next "no Forward phone" teardown immediate (explicit
// user disconnect or mode change) and ends a hold in progress.
func (d *daemonRuntime) releaseGatewayHold() {
	d.gwMu.Lock()
	h := &d.hold
	h.releaseNow = true
	if h.state == holdHolding {
		if h.timer != nil {
			h.timer.Stop()
			h.timer = nil
		}
		h.state = holdIdle
		health.Clear(holdHealthID)
	}
	d.gwMu.Unlock()
}

// stopGatewayHoldLocked cancels any hold (daemon shutdown). Call with gwMu.
func (d *daemonRuntime) stopGatewayHoldLocked() {
	h := &d.hold
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	if h.state != holdIdle {
		health.Clear(holdHealthID)
	}
	h.state = holdIdle
	h.gen++
	if h.gate != nil {
		h.gate.SetOpen(false)
	}
}

// holdDNSDialer makes DNS upstream dials wait for a phone during the hold-down
// instead of falling back to the host route (which points back into tetherx0).
func holdDNSDialer(inner dns.DialFunc, mgr *session.Manager, gate *uplink.Gate) dns.DialFunc {
	ready := func() bool { return mgr.PrimaryForward() != nil }
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if gate.Open() && !ready() {
			if err := gate.Wait(ctx, ready); err != nil {
				return nil, fmt.Errorf("dns upstream %s: %w", addr, err)
			}
		}
		return inner(ctx, network, addr)
	}
}
