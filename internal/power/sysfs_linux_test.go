//go:build linux

package power

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSysfsBattery(t *testing.T) {
	root := t.TempDir()
	write := func(dev string, kv map[string]string) {
		d := filepath.Join(root, dev)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		for k, v := range kv {
			if err := os.WriteFile(filepath.Join(d, k), []byte(v+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	write("ACAD", map[string]string{"type": "Mains", "online": "0"})
	// A USB-C port that claims online while the battery drains (seen on the OMEN).
	write("ucsi-source-psy-USBC000:001", map[string]string{"type": "USB", "online": "1", "scope": "System"})
	write("BAT1", map[string]string{"type": "Battery", "status": "Discharging", "present": "1", "capacity": "70",
		"energy_now": "36000000", "energy_full": "48000000"})
	write("hidpp_battery_0", map[string]string{"type": "Battery", "scope": "Device", "status": "Discharging", "capacity": "5"})

	s := &SysfsBattery{Root: root}
	t0 := time.Date(2026, 12, 11, 23, 0, 0, 0, time.UTC)
	b, err := s.Read(t0)
	if err != nil || !b.Present || !b.OnBattery || b.Percent != 75 || b.TimeLeft != 0 {
		t.Fatalf("got %+v err=%v", b, err)
	}
	write("BAT1", map[string]string{"energy_now": "35000000"}) // 1 Wh in 5 min
	if b, _ = s.Read(t0.Add(5 * time.Minute)); b.TimeLeft != 175*time.Minute {
		t.Fatalf("estimated time left %v, want 2h55m", b.TimeLeft)
	}
	write("BAT1", map[string]string{"power_now": "10000000"}) // 10 W → 3.5 h
	if b, _ = s.Read(t0.Add(6 * time.Minute)); b.TimeLeft != 210*time.Minute {
		t.Fatalf("time left %v, want 3h30m", b.TimeLeft)
	}
	write("BAT1", map[string]string{"status": "Charging"})
	write("ACAD", map[string]string{"online": "1"})
	if b, _ = s.Read(t0.Add(7 * time.Minute)); b.OnBattery || !b.Charging {
		t.Fatalf("on AC: %+v", b)
	}
}
