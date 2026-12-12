package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tetherx/tetherx/internal/control"
	"github.com/tetherx/tetherx/internal/latencytest"
)

// newLatencyRunner backs /api/latency-test; the last result is kept in the state dir.
func (d *daemonRuntime) newLatencyRunner() *latencytest.Runner {
	path := ""
	if strings.TrimSpace(d.paths.StateDir) != "" {
		path = filepath.Join(d.paths.StateDir, "latency_test.json")
	}
	return latencytest.NewRunner(d.runLatencyTest, path, nil)
}

// runLatencyTest runs the test through the normal route (the TUN) and records
// which phones carried its bytes and whether Smooth mode was on.
func (d *daemonRuntime) runLatencyTest(ctx context.Context, o latencytest.Options) (latencytest.Result, error) {
	before := d.phoneBytes()
	res, err := latencytest.Run(ctx, o)
	res.Phones = carriers(before, d.phoneBytes())
	res.SmoothMode = d.qosStatus().Mode
	return res, err
}

func (d *daemonRuntime) phoneBytes() map[string]uint64 {
	out := map[string]uint64{}
	if d.mgr == nil {
		return out
	}
	for _, s := range d.mgr.All() {
		st := s.Stats()
		out[st.Serial] += st.RxBytes + st.TxBytes
	}
	return out
}

// carriers lists phones that moved at least 10% (and 256 KiB) of the bytes
// seen across all phones during the test, busiest first.
func carriers(before, after map[string]uint64) []string {
	delta := map[string]uint64{}
	var total uint64
	for serial, b := range after {
		if a := before[serial]; b > a {
			delta[serial] = b - a
			total += b - a
		}
	}
	var out []string
	for serial, n := range delta {
		if n >= 256<<10 && n*10 >= total {
			out = append(out, serial)
		}
	}
	sort.Slice(out, func(i, j int) bool { return delta[out[i]] > delta[out[j]] })
	return out
}

// cmdLatencyTest: tetherx latency-test [--duration 20s] [--download-only|--upload-only]
// [--max-mb N] [--json] [--local]. Runs in the daemon when one is reachable
// (so the result names the phones and Smooth mode), else in this process.
func cmdLatencyTest(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("latency-test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cf := addClientFlags(fs)
	dur := fs.Duration("duration", latencytest.DefaultDuration, "total load time (download + upload)")
	downOnly := fs.Bool("download-only", false, "only test lag while downloading")
	upOnly := fs.Bool("upload-only", false, "only test lag while uploading")
	maxMB := fs.Int64("max-mb", latencytest.DefaultMaxBytes>>20, "hard cap on test data (MB, download + upload)")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	local := fs.Bool("local", false, "run in this process instead of the daemon")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *downOnly && *upOnly {
		return errors.New("--download-only and --upload-only are exclusive")
	}
	if *dur <= 0 || *dur > 2*time.Minute || *maxMB <= 0 || *maxMB > 1000 {
		return errors.New("--duration must be 1s-2m and --max-mb 1-1000")
	}
	dir := latencytest.Both
	if *downOnly {
		dir = latencytest.DownloadOnly
	} else if *upOnly {
		dir = latencytest.UploadOnly
	}
	progress := io.Discard
	if !*asJSON {
		progress = stderr
		fmt.Fprintf(stderr, "Lag-under-load test: %s, up to %s load, at most %d MB of data. Ctrl-C to stop.\n", dir, *dur, *maxMB)
	}

	var res *latencytest.Result
	if !*local {
		if client, err := cf.connect(ctx); err == nil {
			defer client.close()
			r, err := latencyViaDaemon(ctx, client, control.LatencyTestRequest{
				DurationSec: dur.Seconds(), Direction: string(dir), MaxMB: *maxMB,
			}, progress)
			switch {
			case err == nil:
				res = r
			case errors.Is(err, errNoDaemonLatency):
				fmt.Fprintln(progress, "(daemon has no latency test; running here)")
			default:
				return err
			}
		}
	}
	if res == nil {
		o := latencytest.Options{
			Duration: *dur, Direction: dir, MaxBytes: *maxMB << 20,
			Progress: func(p latencytest.Progress) { printLatencyProgress(progress, p) },
		}
		if latencyTestHook != nil {
			latencyTestHook(&o)
		}
		r, err := latencytest.Run(ctx, o)
		if err != nil && r.Idle.Samples == 0 && !r.Canceled {
			return err
		}
		res = &r
	}
	if !*asJSON {
		fmt.Fprint(progress, "\r\033[K")
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	printLatencyResult(stdout, *res)
	if res.Canceled {
		return context.Canceled
	}
	return nil
}

var errNoDaemonLatency = errors.New("daemon has no latency test")

// latencyTestHook lets tests point local runs at fake servers.
var latencyTestHook func(*latencytest.Options)

// latencyViaDaemon starts the test in the daemon and polls it; Ctrl-C cancels it there.
func latencyViaDaemon(ctx context.Context, c *daemonClient, req control.LatencyTestRequest, progress io.Writer) (*latencytest.Result, error) {
	var st latencytest.Status
	if err := c.doJSON(ctx, http.MethodPost, "/api/latency-test", req, &st); err != nil {
		if strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "not available") {
			return nil, errNoDaemonLatency
		}
		return nil, err
	}
	var prevLast time.Time
	if st.Last != nil {
		prevLast = st.Last.StartedAt
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = c.doJSON(cctx, http.MethodPost, "/api/latency-test", control.LatencyTestRequest{Action: "cancel"}, nil)
			cancel()
			// Give the daemon a moment to record the partial result.
			wctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			for wctx.Err() == nil {
				if c.doJSON(wctx, http.MethodGet, "/api/latency-test", nil, &st) == nil && !st.Running {
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			if st.Last != nil && st.Last.StartedAt.After(prevLast) {
				return st.Last, nil
			}
			return nil, ctx.Err()
		case <-tick.C:
		}
		if err := c.doJSON(ctx, http.MethodGet, "/api/latency-test", nil, &st); err != nil {
			if ctx.Err() != nil {
				continue
			}
			return nil, err
		}
		if st.Progress != nil {
			printLatencyProgress(progress, *st.Progress)
		}
		if !st.Running {
			if st.Last == nil {
				return nil, errors.New("daemon finished without a result")
			}
			return st.Last, nil
		}
	}
}

func printLatencyProgress(w io.Writer, p latencytest.Progress) {
	if w == io.Discard || p.Phase == "done" {
		return
	}
	line := fmt.Sprintf("  %-8s %5.1fs  rtt %6.1f ms", p.Phase, p.Elapsed, p.LastRTTMs)
	if p.Phase == "download" || p.Phase == "upload" {
		line += fmt.Sprintf("  %7.1f Mbps", p.Mbps)
	}
	line += fmt.Sprintf("  %5.1f MB", float64(p.Bytes)/(1<<20))
	fmt.Fprintf(w, "\r\033[K%s", line)
}

func printLatencyResult(w io.Writer, r latencytest.Result) {
	grade := r.Grade
	if grade == "" {
		grade = "?"
	}
	fmt.Fprintf(w, "Bufferbloat grade: %s  (latency +%.0f ms under load; Waveform scale A+ <5, A <30, B <60, C <200, D <400 ms)\n", grade, r.IncreaseMs)
	fmt.Fprintf(w, "  idle      median %6.1f ms  p90 %6.1f ms  (%d probes", r.Idle.MedianMs, r.Idle.P90Ms, r.Idle.Samples)
	if r.Idle.Lost > 0 {
		fmt.Fprintf(w, ", %d lost", r.Idle.Lost)
	}
	fmt.Fprintln(w, ")")
	for _, ph := range []struct {
		name string
		p    *latencytest.Phase
	}{{"download", r.Download}, {"upload", r.Upload}} {
		if ph.p == nil {
			continue
		}
		p := ph.p
		fmt.Fprintf(w, "  %-9s median %6.1f ms  p90 %6.1f ms  +%.0f ms [%s]  %.1f Mbps  %.1f MB in %.1fs (ended: %s",
			ph.name, p.RTT.MedianMs, p.RTT.P90Ms, p.IncreaseMs, orQ(p.Grade), p.Mbps, float64(p.Bytes)/(1<<20), p.Seconds, p.EndedBy)
		if p.RTT.Lost > 0 {
			fmt.Fprintf(w, ", %d probes lost", p.RTT.Lost)
		}
		fmt.Fprintln(w, ")")
		if p.Error != "" {
			fmt.Fprintf(w, "            error: %s\n", p.Error)
		}
	}
	fmt.Fprintf(w, "  data used %.1f MB (cap %d MB) in %.1fs\n", float64(r.BytesUsed)/(1<<20), r.MaxBytes>>20, r.Seconds)
	if len(r.Phones) > 0 || r.SmoothMode != "" {
		fmt.Fprintf(w, "  via %s; Smooth mode: %s\n", orQ(strings.Join(r.Phones, ", ")), orQ(r.SmoothMode))
	}
	if r.Canceled {
		fmt.Fprintln(w, "  (stopped early)")
	} else if r.Error != "" {
		fmt.Fprintf(w, "  error: %s\n", r.Error)
	}
	if r.Grade != "" && r.Grade != "A+" && r.Grade != "A" && r.SmoothMode != "auto" {
		fmt.Fprintln(w, "  Tip: `tetherx smooth on` shapes traffic to keep lag low while the link is busy.")
	}
}

func orQ(s string) string {
	if s == "" {
		return "?"
	}
	return s
}
