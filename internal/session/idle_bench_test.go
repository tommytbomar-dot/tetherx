package session

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"
)

// TestIdleSessionWakeups measures CPU time and context switches of N idle sessions
// with default keepalive timing. Opt-in: TETHERX_IDLE_BENCH=1 go test -run IdleSession -v
func TestIdleSessionWakeups(t *testing.T) {
	if os.Getenv("TETHERX_IDLE_BENCH") == "" {
		t.Skip("set TETHERX_IDLE_BENCH=1")
	}
	const n = 4
	const window = 10 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for i := 0; i < n; i++ {
		a, b := newPipeLinkPair("idle", "idle")
		pc := New(a, Options{DeviceID: "pc"})
		ph := New(b, Options{DeviceID: "phone"})
		go func() { _ = ph.Start(ctx) }()
		go func() { _ = pc.Start(ctx) }()
	}
	time.Sleep(time.Second)
	var r0, r1 syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &r0)
	time.Sleep(window)
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &r1)
	cpu := time.Duration(syscall.TimevalToNsec(r1.Utime)-syscall.TimevalToNsec(r0.Utime)) +
		time.Duration(syscall.TimevalToNsec(r1.Stime)-syscall.TimevalToNsec(r0.Stime))
	csw := (r1.Nvcsw + r1.Nivcsw) - (r0.Nvcsw + r0.Nivcsw)
	t.Logf("%d idle session pairs over %s: cpu=%s (%.2f ms/min) ctxsw=%d (%.1f/s)",
		n, window, cpu, float64(cpu.Microseconds())/1000*60/window.Seconds(), csw, float64(csw)/window.Seconds())
}
