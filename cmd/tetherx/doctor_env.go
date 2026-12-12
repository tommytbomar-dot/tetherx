package main

import (
	"context"
	"time"

	"github.com/tetherx/tetherx/internal/control"
	"github.com/tetherx/tetherx/internal/envcheck"
)

// envCheckEnv is the host the environment doctor inspects. Tests replace it.
var envCheckEnv = envcheck.System

// envDoctorChecks runs the read-only environment checks (competing tether
// software, firewall, suspend, battery, hotspot, MTU) as doctor rows. They are
// only ever ok/warn so they never fail ExecStartPre.
func envDoctorChecks(ctx context.Context) []control.DoctorCheck {
	c, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	checks := envcheck.Run(c, envCheckEnv(), envcheck.Options{KernelLogSince: "-b"})
	out := make([]control.DoctorCheck, 0, len(checks))
	for _, ch := range checks {
		d := ch.Detail
		if ch.Fix != "" {
			d += " | fix: " + ch.Fix
		}
		out = append(out, control.DoctorCheck{Name: ch.Name, Status: ch.Status, Detail: d})
	}
	return out
}

// envHealthLoop re-runs the environment checks every interval and mirrors
// them into the health registry (env.* warnings in /api/status).
func envHealthLoop(ctx context.Context, interval time.Duration) {
	run := func() {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		// Only the last few minutes of kernel log: a drop that stopped stays cleared.
		envcheck.Publish(envcheck.Run(c, envCheckEnv(), envcheck.Options{KernelLogSince: "-3min"}))
	}
	run()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}
