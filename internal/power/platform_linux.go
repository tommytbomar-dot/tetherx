//go:build linux

package power

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	logindDest  = "org.freedesktop.login1"
	logindPath  = "/org/freedesktop/login1"
	logindIface = "org.freedesktop.login1.Manager"
)

func defaultInhibitor() Inhibitor       { return logindInhibitor{} }
func defaultBattery() BatterySource     { return &SysfsBattery{Root: "/sys/class/power_supply"} }
func defaultSleepWatcher() SleepWatcher { return logindSleep{} }

// logindInhibitor takes org.freedesktop.login1.Manager.Inhibit locks. Each call
// uses a short-lived bus connection; the returned fd alone keeps the lock.
type logindInhibitor struct{}

func (logindInhibitor) Inhibit(ctx context.Context, what, who, why, mode string) (io.Closer, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second) // polkit may be slow
	defer cancel()
	c, err := dialSystemBus(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect to system bus: %w", err)
	}
	defer c.close()
	m, err := c.call(ctx, logindDest, logindPath, logindIface, "Inhibit", what, who, why, mode)
	if err != nil {
		return nil, fmt.Errorf("logind Inhibit(%s, %s): %w", what, mode, err)
	}
	if m.sig != "h" || len(m.body) < 4 {
		for _, f := range m.fds {
			_ = f.Close()
		}
		return nil, fmt.Errorf("logind Inhibit: unexpected reply signature %q", m.sig)
	}
	idx := int(m.order.Uint32(m.body))
	var keep *os.File
	for i, f := range m.fds {
		if i == idx {
			keep = f
		} else {
			_ = f.Close()
		}
	}
	if keep == nil {
		return nil, errors.New("logind Inhibit: no file descriptor in reply")
	}
	return &fdLock{f: keep}, nil
}

type fdLock struct {
	once sync.Once
	f    *os.File
}

func (l *fdLock) Close() error {
	var err error
	l.once.Do(func() { err = l.f.Close() })
	return err
}

// logindSleep delivers logind's PrepareForSleep(b) signal.
type logindSleep struct{}

func (logindSleep) WatchSleep(ctx context.Context, fn func(sleeping bool)) error {
	c, err := dialSystemBus(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	rule := "type='signal',sender='" + logindDest + "',path='" + logindPath + "',interface='" + logindIface + "',member='PrepareForSleep'"
	if _, err := c.call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "AddMatch", rule); err != nil {
		return fmt.Errorf("AddMatch: %w", err)
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.done:
			return fmt.Errorf("system bus connection closed: %v", c.err)
		case m := <-c.signals:
			for _, f := range m.fds {
				_ = f.Close()
			}
			if m.member != "PrepareForSleep" || m.iface != logindIface || m.sig != "b" || len(m.body) < 4 {
				continue
			}
			fn(m.order.Uint32(m.body) != 0)
		}
	}
}

// SysfsBattery reads /sys/class/power_supply. When the kernel doesn't report
// power_now/current_now it estimates time-left from the energy drop over time.
type SysfsBattery struct {
	Root string

	mu      sync.Mutex
	samples []energySample
}

type energySample struct {
	at     time.Time
	energy float64 // µWh, µAh or percent: whatever unit the battery reports
}

func readAttr(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readNum(dir, name string) (float64, bool) {
	v, err := strconv.ParseFloat(readAttr(dir, name), 64)
	return v, err == nil
}

func (s *SysfsBattery) Read(now time.Time) (Battery, error) {
	ents, err := os.ReadDir(s.Root)
	if err != nil {
		return Battery{Percent: -1}, err
	}
	out := Battery{Percent: -1}
	acOnline, discharging := false, false
	var sumNow, sumFull, sumPct, nPct, sumRate float64
	rateKnown := true
	for _, e := range ents {
		dir := filepath.Join(s.Root, e.Name())
		typ := readAttr(dir, "type")
		if readAttr(dir, "scope") == "Device" {
			continue // a mouse or phone battery, not the laptop's
		}
		if typ != "Battery" {
			if v, ok := readNum(dir, "online"); ok && v > 0 {
				acOnline = true
			}
			continue
		}
		if p, ok := readNum(dir, "present"); ok && p == 0 {
			continue
		}
		out.Present = true
		switch readAttr(dir, "status") {
		case "Discharging":
			discharging = true
		case "Charging":
			out.Charging = true
		}
		if v, ok := readNum(dir, "capacity"); ok {
			sumPct += v
			nPct++
		}
		now1, ok1 := readNum(dir, "energy_now")
		full1, ok2 := readNum(dir, "energy_full")
		rate, ok3 := readNum(dir, "power_now")
		if !ok1 || !ok2 {
			now1, ok1 = readNum(dir, "charge_now")
			full1, ok2 = readNum(dir, "charge_full")
			rate, ok3 = readNum(dir, "current_now")
		}
		if ok1 && ok2 {
			sumNow += now1
			sumFull += full1
		}
		if ok3 && rate > 0 {
			sumRate += rate
		} else {
			rateKnown = false
		}
	}
	if !out.Present {
		return out, nil
	}
	// A USB-C port can report online=1 while the battery still drains, so a
	// discharging battery wins over "some supply is online".
	out.OnBattery = discharging || (!acOnline && !out.Charging)
	if sumFull > 0 {
		out.Percent = min(100, 100*sumNow/sumFull)
	} else if nPct > 0 {
		out.Percent = sumPct / nPct
	}
	if out.OnBattery {
		if rateKnown && sumRate > 0 && sumNow > 0 {
			out.TimeLeft = time.Duration(sumNow / sumRate * float64(time.Hour))
		} else {
			level := sumNow
			if sumFull <= 0 {
				level = out.Percent
			}
			out.TimeLeft = s.estimate(now, level)
		}
	} else {
		s.mu.Lock()
		s.samples = nil
		s.mu.Unlock()
	}
	return out, nil
}

// estimate projects time-to-empty from the drain over the last ~10 min.
func (s *SysfsBattery) estimate(now time.Time, level float64) time.Duration {
	if level <= 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.samples = append(s.samples, energySample{at: now, energy: level})
	for len(s.samples) > 1 && now.Sub(s.samples[0].at) > 10*time.Minute {
		s.samples = s.samples[1:]
	}
	first := s.samples[0]
	span := now.Sub(first.at)
	drop := first.energy - level
	if span < 2*time.Minute || drop <= 0 {
		return 0
	}
	return time.Duration(level / drop * float64(span))
}
