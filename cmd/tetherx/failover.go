package main

import (
	"context"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/failover"
	"github.com/tetherx/tetherx/internal/transport"
)

// "Never offline": when the gateway hold-down runs out with no phone session,
// internal/failover brings up a backup uplink (phone's native USB tethering,
// an existing NM uplink, or a named NM connection) and switches back once a
// TetherX session has been healthy for [failover] recover_seconds.

// failoverADB adapts the daemon's adb client and device list.
type failoverADB struct{ d *daemonRuntime }

func (a failoverADB) Devices(ctx context.Context) ([]string, error) {
	devs, err := a.d.listDevices(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, dv := range devs {
		if dv.Transport == transport.KindADB && dv.State == "device" {
			out = append(out, dv.Serial)
		}
	}
	return out, nil
}

func (a failoverADB) Shell(ctx context.Context, serial, cmd string) (string, error) {
	return a.d.adb.Shell(ctx, serial, cmd)
}

func (d *daemonRuntime) failoverSettings() failover.Settings {
	cfg := d.getConfig()
	f := cfg.Failover
	grace := holdDownFor(cfg)
	if grace < 10*time.Second {
		grace = 10 * time.Second
	}
	return failover.Settings{
		Enabled:      f.Enabled,
		Grace:        grace,
		RecoverAfter: time.Duration(f.RecoverSeconds) * time.Second,
	}
}

func (d *daemonRuntime) failoverBackends() []failover.Backend {
	f := d.getConfig().Failover
	d.tunMu.Lock()
	tun := d.tunName
	d.tunMu.Unlock()
	if tun == "" {
		tun = defaultTUNName
	}
	return failover.Build(f.EffectiveOrder(), failover.Deps{
		ADB:                failoverADB{d},
		Cmd:                failover.ExecCmd{},
		Routes:             failover.ProcRoutes,
		Skip:               []string{tun},
		USBSerial:          f.USBSerial,
		USBFunction:        f.USBFunction,
		AllowChannelChange: f.NMAllowChannelChange,
	})
}

// failoverOffline: the TetherX gateway is not holding routes (hold-down expired
// or never up), so host routes — and therefore a backup — are in charge.
func (d *daemonRuntime) failoverOffline() bool {
	d.gwMu.Lock()
	defer d.gwMu.Unlock()
	return d.hold.state != holdHolding
}

func (d *daemonRuntime) startFailover(ctx context.Context, wg *sync.WaitGroup) {
	m := failover.New(failover.Options{
		Settings:         d.failoverSettings,
		Backends:         d.failoverBackends,
		Prober:           failoverProber{d},
		TetherXUp:        func() bool { return d.mgr.PrimaryForward() != nil },
		TetherXUSBSerial: d.failoverTetherXUSBSerial,
		Offline:          d.failoverOffline,
		Logf:             d.logf,
	})
	d.failover.Store(m)
	wg.Add(1)
	go func() {
		defer wg.Done()
		m.Run(ctx)
	}()
}

// failoverTetherXUSBSerial: the phone whose USB link (adb or AOA) carries the
// healthy TetherX session. Restoring that phone's USB mode (usb-tether backup)
// re-enumerates the gadget and would cut the session.
func (d *daemonRuntime) failoverTetherXUSBSerial() string {
	p := d.mgr.PrimaryForward()
	if p == nil {
		return ""
	}
	if st := p.Stats(); st.Transport == transport.KindADB || st.Transport == transport.KindAOA {
		return st.Serial
	}
	return ""
}

type failoverProber struct{ d *daemonRuntime }

func (p failoverProber) Probe(ctx context.Context, iface string) error {
	return failover.HTTPProber{URL: p.d.getConfig().Failover.ProbeURL}.Probe(ctx, iface)
}

// failoverEngaged: a backup carries traffic, so the gateway hold-down is
// skipped (holding routes on a dead tetherx0 would black-hole the backup).
func (d *daemonRuntime) failoverEngaged() bool {
	if m := d.failover.Load(); m != nil {
		return m.Engaged()
	}
	return false
}

func (d *daemonRuntime) notifyFailover() {
	if m := d.failover.Load(); m != nil {
		m.Notify()
	}
}

func (d *daemonRuntime) failoverStatus() failover.Status {
	if m := d.failover.Load(); m != nil {
		return m.Status()
	}
	return failover.Status{State: failover.StateIdle, Enabled: d.getConfig().Failover.Enabled}
}

func (d *daemonRuntime) failoverPlan(ctx context.Context) []failover.PlanStep {
	if m := d.failover.Load(); m != nil {
		return m.Plan(ctx)
	}
	return failover.New(failover.Options{Settings: d.failoverSettings, Backends: d.failoverBackends,
		TetherXUp: func() bool { return false }}).Plan(ctx)
}
