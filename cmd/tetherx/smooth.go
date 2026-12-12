package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/qos"
)

// Smooth mode (internal/qos) wiring: a 1 s loop feeds the phone-link byte counters
// and an RTT probe (TCP connect to a reflector through the primary phone, falling
// back to the phone link's own RTT) into the controller.

var defaultReflectors = []netip.AddrPort{
	netip.MustParseAddrPort("1.1.1.1:443"),
	netip.MustParseAddrPort("8.8.8.8:443"),
	netip.MustParseAddrPort("9.9.9.9:443"),
}

const (
	smoothProbeTimeout = 2 * time.Second
	// smoothIdleProbeEvery keeps the RTT baseline fresh while idle without spending
	// cellular data on a probe every second (cake-autorate's "sleep" idea).
	smoothIdleProbeEvery = 15
)

func qosParams(c config.QoSConfig) qos.Params {
	return qos.Params{
		MinKbit:        int(c.MinMbit * 1000),
		MaxDownKbit:    int(c.MaxDownMbit * 1000),
		MaxUpKbit:      int(c.MaxUpMbit * 1000),
		UploadOnly:     !c.ShapeDownload,
		DelayThreshold: time.Duration(c.DelayThresholdMs) * time.Millisecond,
	}
}

func qosReflectors(c config.QoSConfig) []netip.AddrPort {
	var out []netip.AddrPort
	for _, r := range c.Reflectors {
		if ap, err := netip.ParseAddrPort(strings.TrimSpace(r)); err == nil {
			out = append(out, ap)
		}
	}
	if len(out) == 0 {
		return defaultReflectors
	}
	return out
}

func (d *daemonRuntime) qosStatus() qos.Status {
	if d.smooth == nil {
		return qos.Status{Mode: qos.ModeOff, State: qos.StateOff}
	}
	return d.smooth.Status()
}

func (d *daemonRuntime) setQoSMode(ctx context.Context, mode string) error {
	if d.smooth == nil {
		return errors.New("smooth mode not available")
	}
	d.smooth.SetParams(qosParams(d.getConfig().QoS))
	return d.smooth.SetMode(ctx, mode)
}

func (d *daemonRuntime) currentTUNName() string {
	d.tunMu.RLock()
	defer d.tunMu.RUnlock()
	return d.tunName
}

// startSmooth runs the Smooth mode loop until ctx ends, then removes all shaping.
func (d *daemonRuntime) startSmooth(ctx context.Context, wg *sync.WaitGroup) {
	if d.smooth == nil {
		return
	}
	cfg := d.getConfig().QoS
	d.smooth.SetDevice(ctx, d.currentTUNName())
	if err := d.smooth.SetMode(ctx, cfg.Mode); err != nil {
		d.logf("warn", "smooth mode: %v", err)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer d.smooth.Close(context.Background()) // never leave shaping behind
		t := time.NewTicker(time.Second)
		defer t.Stop()
		tick := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			tick++
			d.smooth.SetDevice(ctx, d.currentTUNName())
			var rx, tx uint64
			for _, s := range d.mgr.All() {
				st := s.Stats()
				rx += st.RxBytes
				tx += st.TxBytes
			}
			var rtt time.Duration
			var refl string
			if d.smooth.Mode() == qos.ModeAuto && (d.smooth.Busy() || tick%smoothIdleProbeEvery == 1) {
				rtt, refl = d.smoothProbe(ctx, tick)
			}
			d.smooth.Tick(ctx, time.Now(), rx, tx, rtt, refl)
		}
	}()
}

// smoothProbe measures RTT through the primary phone: a TCP connect to a reflector
// (one handshake over the cellular path), or the phone link's own RTT if that fails.
func (d *daemonRuntime) smoothProbe(ctx context.Context, tick int) (time.Duration, string) {
	sess := d.mgr.PrimaryForward()
	if sess == nil {
		return 0, ""
	}
	refls := qosReflectors(d.getConfig().QoS)
	dst := refls[tick%len(refls)]
	pctx, cancel := context.WithTimeout(ctx, smoothProbeTimeout)
	defer cancel()
	start := time.Now()
	c, err := sess.OpenTCP(pctx, dst)
	if err == nil {
		rtt := time.Since(start)
		_ = c.Close()
		return rtt, dst.String()
	}
	if st := sess.Stats(); st.RTT > 0 {
		return st.RTT, "phone:" + st.Serial
	}
	return 0, ""
}

// cmdSmooth turns Smooth mode on/off or shows it: tetherx smooth [on|off|status].
func cmdSmooth(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("smooth", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cf := addClientFlags(fs)
	pos, err := parseFlexibleFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	action := "status"
	if len(pos) > 0 {
		action = strings.ToLower(pos[0])
	}
	client, err := cf.connect(ctx)
	if err != nil {
		return err
	}
	defer client.close()
	var st qos.Status
	switch action {
	case "on", "auto", "off":
		mode, _ := qos.ParseMode(action)
		if err := client.doJSON(ctx, http.MethodPost, "/api/qos", map[string]string{"mode": mode}, &st); err != nil {
			return err
		}
	case "status":
		if err := client.doJSON(ctx, http.MethodGet, "/api/qos", nil, &st); err != nil {
			return err
		}
	default:
		return fmt.Errorf("usage: tetherx smooth [on|off|status]")
	}
	writeSmoothStatus(stdout, st)
	return nil
}

func writeSmoothStatus(w io.Writer, st qos.Status) {
	if st.Mode != qos.ModeAuto {
		fmt.Fprintln(w, "Smooth mode: OFF (no traffic shaping)")
		return
	}
	fmt.Fprintf(w, "Smooth mode: ON (%s)\n", st.State)
	if st.DownKbit > 0 {
		fmt.Fprintf(w, "  shaping   down %.1f Mbit/s  up %.1f Mbit/s\n", float64(st.DownKbit)/1000, float64(st.UpKbit)/1000)
	}
	fmt.Fprintf(w, "  load      down %.1f Mbit/s  up %.1f Mbit/s\n", float64(st.LoadDownKbit)/1000, float64(st.LoadUpKbit)/1000)
	if st.RTTNowMs > 0 {
		fmt.Fprintf(w, "  latency   %.0f ms now, %.0f ms baseline\n", st.RTTNowMs, st.RTTBaselineMs)
	}
	if st.Error != "" {
		fmt.Fprintf(w, "  error     %s (shaping removed; traffic unaffected)\n", st.Error)
	}
}
