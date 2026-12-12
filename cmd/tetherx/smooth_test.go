package main

import (
	"strings"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/qos"
)

func TestWriteSmoothStatus(t *testing.T) {
	var b strings.Builder
	writeSmoothStatus(&b, qos.Status{Mode: "auto", State: "ramp", DownKbit: 72000, UpKbit: 9500, LoadDownKbit: 70000, RTTNowMs: 61, RTTBaselineMs: 48})
	for _, want := range []string{"Smooth mode: ON (ramp)", "down 72.0 Mbit/s  up 9.5 Mbit/s", "61 ms now, 48 ms baseline"} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("output %q missing %q", b.String(), want)
		}
	}
	b.Reset()
	writeSmoothStatus(&b, qos.Status{Mode: "off"})
	if !strings.Contains(b.String(), "OFF") {
		t.Fatalf("off output %q", b.String())
	}
	if p := qosParams(config.QoSConfig{MinMbit: 8, MaxDownMbit: 150, MaxUpMbit: 20, DelayThresholdMs: 40}); p.MinKbit != 8000 || p.MaxDownKbit != 150000 || p.MaxUpKbit != 20000 || p.DelayThreshold != 40*time.Millisecond {
		t.Fatalf("params %+v", p)
	}
	if r := qosReflectors(config.QoSConfig{Reflectors: []string{"bad", "1.0.0.1:53"}}); len(r) != 1 || r[0].String() != "1.0.0.1:53" {
		t.Fatalf("reflectors %v", r)
	}
}
