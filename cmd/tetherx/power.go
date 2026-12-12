package main

import (
	"context"
	"github.com/tetherx/tetherx/internal/transport/wireless"
	"sync"

	"github.com/tetherx/tetherx/internal/power"
)

// startPower runs the keep-awake controller: it holds a logind sleep inhibitor
// while a phone session is active and kicks Wi-Fi reconnects after a resume.
func (d *daemonRuntime) startPower(ctx context.Context, wg *sync.WaitGroup) {
	c := power.New(power.Options{
		Settings: func() power.Settings {
			p := d.getConfig().Power
			return power.Settings{KeepAwake: p.KeepAwake, BatteryFloorPct: p.BatteryFloorPct}
		},
		ActiveSessions: d.activeSessionCount,
		OnResume:       d.kickWirelessAfterResume,
		Logf:           d.logf,
	})
	d.power.Store(c)
	wg.Add(1)
	go func() {
		defer wg.Done()
		c.Run(ctx)
	}()
}

// notifyPower tells the keep-awake controller that sessions changed.
func (d *daemonRuntime) notifyPower() {
	if c := d.power.Load(); c != nil {
		c.Notify()
	}
}

// powerStatus is the "power" object of /api/status.
func (d *daemonRuntime) powerStatus() power.Status {
	if c := d.power.Load(); c != nil {
		return c.Status()
	}
	return power.Status{BatteryPct: -1, Reason: "starting"}
}

func (d *daemonRuntime) activeSessionCount() int {
	n := 0
	for _, s := range d.mgr.All() {
		if !s.IsClosed() {
			n++
		}
	}
	return n
}

// kickWirelessAfterResume restarts the reconnect loop of every paired Wi-Fi
// phone without a live session, right away and with a fresh schedule: after a
// suspend the hotspot and phones come back at different times and waiting on
// old backoff or the periodic scan wastes minutes of everyone's internet.
func (d *daemonRuntime) kickWirelessAfterResume() {
	// wireless.Kick resets every reconnect loop to its fastest schedule, starts
	// loops for paired phones that have none and runs a scan now (see wireless_kick.go).
	wireless.Kick("resume")
}
