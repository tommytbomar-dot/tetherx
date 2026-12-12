// Package latencytest measures "lag under load" (latency under load, a.k.a.
// bufferbloat): the round-trip time while the link is idle, then while it is
// saturated by a download and by an upload, the same way the Waveform
// bufferbloat test and Ookla's "loaded latency" do.
//
// Method:
//  1. Idle: ~10 small HTTPS requests to the probe targets (keep-alive, so each
//     sample is one request/response; time from request written to first
//     response byte, which excludes DNS/TCP/TLS setup).
//  2. Download load: parallel GET streams from speed.cloudflare.com/__down while
//     probing every 200 ms.
//  3. Upload load: parallel POST streams to speed.cloudflare.com/__up while
//     probing every 200 ms.
//
// Every phase is bounded by time and the whole test by a byte budget (bytes are
// reserved before each request is made, so the test never asks for more than
// the budget). The grade uses the Waveform bufferbloat grading on the increase
// of the median RTT under load over the idle median, taking the worse
// direction: A+ < 5 ms, A < 30 ms, B < 60 ms, C < 200 ms, D < 400 ms, F >= 400 ms
// (https://www.waveform.com/tools/bufferbloat, "How is the grade calculated").
package latencytest

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Defaults for Options.
const (
	DefaultDuration      = 20 * time.Second
	DefaultMaxBytes      = 100 << 20
	DefaultDownloadURL   = "https://speed.cloudflare.com/__down"
	DefaultUploadURL     = "https://speed.cloudflare.com/__up"
	DefaultProbeInterval = 200 * time.Millisecond
	DefaultIdleProbes    = 10
	DefaultProbeTimeout  = 3 * time.Second
	// defaultChunk: speed.cloudflare.com/__down answers 403 for most sizes over 10 MB.
	defaultChunk = 10_000_000
	// uploadChunk keeps POSTs short: upload speed is counted from completed POSTs
	// (the local TUN stack accepts a few MB at once before the phone sends them).
	uploadChunk = 2 << 20
	maxDuration = 2 * time.Minute
)

// DefaultProbeURLs are small, cacheless endpoints on big anycast networks.
var DefaultProbeURLs = []string{
	"https://one.one.one.one/cdn-cgi/trace",
	"https://www.google.com/generate_204",
}

// Direction selects which load phases run.
type Direction string

const (
	Both         Direction = "both"
	DownloadOnly Direction = "download"
	UploadOnly   Direction = "upload"
)

// ParseDirection accepts both/download/upload ("" = both).
func ParseDirection(s string) (Direction, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "both":
		return Both, nil
	case "download", "down", "download-only":
		return DownloadOnly, nil
	case "upload", "up", "upload-only":
		return UploadOnly, nil
	}
	return "", fmt.Errorf("unknown direction %q (both, download or upload)", s)
}

// Options configures a test. Zero values take the defaults.
type Options struct {
	// Duration is the total time of the load phases (split evenly when both run).
	Duration  time.Duration
	Direction Direction
	// MaxBytes caps download + upload payload bytes for the whole test.
	MaxBytes int64
	// Streams is the number of parallel download streams (upload uses half, min 1).
	Streams       int
	DownloadURL   string
	UploadURL     string
	ProbeURLs     []string
	ProbeInterval time.Duration
	IdleProbes    int
	ProbeTimeout  time.Duration
	// Chunk is the largest single request (bytes); smaller requests mean less
	// overshoot when a phase ends on time.
	Chunk int64
	// Transport carries the load and (in a separate clone) the probes. nil = a
	// clone of http.DefaultTransport (normal routing, i.e. through the TUN).
	Transport *http.Transport
	// Progress, if set, is called after every probe and phase change.
	Progress func(Progress)
}

func (o *Options) defaults() {
	if o.Duration <= 0 {
		o.Duration = DefaultDuration
	}
	if o.Duration > maxDuration {
		o.Duration = maxDuration
	}
	if o.Direction == "" {
		o.Direction = Both
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = DefaultMaxBytes
	}
	if o.Streams <= 0 {
		o.Streams = 4
	}
	if o.DownloadURL == "" {
		o.DownloadURL = DefaultDownloadURL
	}
	if o.UploadURL == "" {
		o.UploadURL = DefaultUploadURL
	}
	if len(o.ProbeURLs) == 0 {
		o.ProbeURLs = DefaultProbeURLs
	}
	if o.ProbeInterval <= 0 {
		o.ProbeInterval = DefaultProbeInterval
	}
	if o.IdleProbes <= 0 {
		o.IdleProbes = DefaultIdleProbes
	}
	if o.ProbeTimeout <= 0 {
		o.ProbeTimeout = DefaultProbeTimeout
	}
	if o.Chunk <= 0 {
		o.Chunk = defaultChunk
	}
}

// RTTStats summarises probe samples (milliseconds).
type RTTStats struct {
	Samples  int     `json:"samples"`
	Lost     int     `json:"lost"`
	MinMs    float64 `json:"min_ms"`
	MedianMs float64 `json:"median_ms"`
	P90Ms    float64 `json:"p90_ms"`
}

// Phase is one load direction's result.
type Phase struct {
	RTT        RTTStats `json:"rtt"`
	IncreaseMs float64  `json:"increase_ms"`
	Grade      string   `json:"grade"`
	Mbps       float64  `json:"mbps"`
	Bytes      int64    `json:"bytes"`
	Seconds    float64  `json:"seconds"`
	// EndedBy is "time", "bytes" (budget used up), "canceled" or "error".
	EndedBy string `json:"ended_by"`
	Error   string `json:"error,omitempty"`
}

// Result is a finished (or aborted) test.
type Result struct {
	StartedAt  time.Time `json:"started_at"`
	Seconds    float64   `json:"seconds"`
	Direction  Direction `json:"direction"`
	Idle       RTTStats  `json:"idle"`
	Download   *Phase    `json:"download,omitempty"`
	Upload     *Phase    `json:"upload,omitempty"`
	IncreaseMs float64   `json:"increase_ms"`
	// Grade is the Waveform bufferbloat grade of the worse direction ("" if unknown).
	Grade     string `json:"grade"`
	BytesUsed int64  `json:"bytes_used"`
	MaxBytes  int64  `json:"max_bytes"`
	Canceled  bool   `json:"canceled,omitempty"`
	Error     string `json:"error,omitempty"`
	// Filled in by the daemon: phones that carried the test traffic and Smooth mode.
	Phones     []string `json:"phones,omitempty"`
	SmoothMode string   `json:"smooth_mode,omitempty"`
}

// Progress is a live snapshot during a test.
type Progress struct {
	Phase     string  `json:"phase"` // idle, download, upload, done
	Elapsed   float64 `json:"elapsed_s"`
	Bytes     int64   `json:"bytes"`
	LastRTTMs float64 `json:"last_rtt_ms"`
	IdleMs    float64 `json:"idle_ms,omitempty"`
	Mbps      float64 `json:"mbps"`
}

// Grade maps a latency increase to the Waveform bufferbloat grade.
func Grade(increaseMs float64) string {
	switch {
	case increaseMs < 5:
		return "A+"
	case increaseMs < 30:
		return "A"
	case increaseMs < 60:
		return "B"
	case increaseMs < 200:
		return "C"
	case increaseMs < 400:
		return "D"
	}
	return "F"
}

// Run performs the test. It returns the (possibly partial) result; err is
// ctx.Err() when canceled or an error if no idle RTT could be measured.
func Run(ctx context.Context, o Options) (Result, error) {
	o.defaults()
	res := Result{StartedAt: time.Now(), Direction: o.Direction, MaxBytes: o.MaxBytes}
	start := time.Now()
	// Hard wall clock: load time + idle probing + slack.
	ctx, cancel := context.WithTimeout(ctx, o.Duration+time.Duration(o.IdleProbes+2)*o.ProbeTimeout)
	defer cancel()

	base := o.Transport
	if base == nil {
		base = http.DefaultTransport.(*http.Transport)
	}
	loadTr := base.Clone()
	loadTr.DisableCompression = true
	loadTr.MaxConnsPerHost = 0
	loadTr.MaxIdleConnsPerHost = 32
	// One TCP connection per stream (like Ookla/Waveform), not one HTTP/2 connection.
	loadTr.ForceAttemptHTTP2 = false
	loadTr.Protocols = nil
	loadTr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	probeTr := base.Clone()
	probeTr.DisableCompression = true
	defer loadTr.CloseIdleConnections()
	defer probeTr.CloseIdleConnections()
	pr := &prober{o: &o, client: &http.Client{Transport: probeTr, Timeout: o.ProbeTimeout}}

	var used atomic.Int64
	report := func(p Progress) {
		if o.Progress != nil {
			p.Elapsed = time.Since(start).Seconds()
			p.Bytes = used.Load()
			p.IdleMs = res.Idle.MedianMs
			o.Progress(p)
		}
	}
	finish := func(err error) (Result, error) {
		res.Seconds = time.Since(start).Seconds()
		res.BytesUsed = used.Load()
		res.IncreaseMs, res.Grade = 0, ""
		for _, p := range []*Phase{res.Download, res.Upload} {
			if p != nil && p.RTT.Samples > 0 && res.Idle.Samples > 0 && p.IncreaseMs >= res.IncreaseMs {
				res.IncreaseMs, res.Grade = p.IncreaseMs, p.Grade
			}
		}
		if err != nil {
			res.Error = err.Error()
			if ctx.Err() != nil && errors.Is(err, context.Canceled) {
				res.Canceled = true
			}
		}
		report(Progress{Phase: "done"})
		return res, err
	}

	// 1. Idle RTT. The first request to each target opens the connection and is
	// not counted.
	report(Progress{Phase: "idle"})
	pr.warm(ctx)
	var idle []float64
	lost := 0
	for i := 0; i < o.IdleProbes && ctx.Err() == nil; i++ {
		if ms, ok := pr.probe(ctx, i); ok {
			idle = append(idle, ms)
			report(Progress{Phase: "idle", LastRTTMs: ms})
		} else if ctx.Err() == nil {
			lost++
		}
		sleepCtx(ctx, o.ProbeInterval)
	}
	res.Idle = summarize(idle, lost)
	if err := ctx.Err(); err != nil {
		return finish(context.Cause(ctx))
	}
	if len(idle) == 0 {
		return finish(errors.New("no idle RTT: probe targets unreachable"))
	}

	phaseDur := o.Duration
	if o.Direction == Both {
		phaseDur = o.Duration / 2
	}
	if o.Direction != UploadOnly {
		budget := o.MaxBytes
		if o.Direction == Both {
			budget = o.MaxBytes * 7 / 10 // uplinks are slower; leave room
		}
		res.Download = runPhase(ctx, &o, pr, loadTr, "download", phaseDur, budget, &used, &res.Idle, report)
	}
	if o.Direction != DownloadOnly && ctx.Err() == nil {
		budget := o.MaxBytes - used.Load()
		res.Upload = runPhase(ctx, &o, pr, loadTr, "upload", phaseDur, budget, &used, &res.Idle, report)
	}
	if err := ctx.Err(); err != nil {
		return finish(context.Cause(ctx))
	}
	return finish(nil)
}

// runPhase saturates one direction for up to dur / budget bytes while probing.
func runPhase(parent context.Context, o *Options, pr *prober, tr *http.Transport, dir string,
	dur time.Duration, budget int64, used *atomic.Int64, idle *RTTStats, report func(Progress)) *Phase {
	ph := &Phase{}
	if budget <= 0 {
		ph.EndedBy = "bytes"
		return ph
	}
	ctx, cancel := context.WithTimeout(parent, dur)
	defer cancel()
	start := time.Now()
	client := &http.Client{Transport: tr}
	var (
		reserved  atomic.Int64 // bytes promised to requests
		moved     atomic.Int64 // bytes actually transferred in this phase
		firstErr  atomic.Value
		exhausted atomic.Bool
	)
	streams := o.Streams
	if dir == "upload" {
		streams = max(1, streams/2)
	}
	// Small enough that every stream gets work when the budget is small.
	chunk := min(o.Chunk, max(budget/int64(2*streams), 256<<10))
	if dir == "upload" {
		chunk = min(chunk, uploadChunk)
	}
	var (
		acked     atomic.Int64 // upload bytes in finished POSTs
		ackedAtNs atomic.Int64 // when the last POST finished (since start)
	)
	reserve := func() int64 {
		for {
			r := reserved.Load()
			n := min(chunk, budget-r)
			if n <= 0 {
				exhausted.Store(true)
				return 0
			}
			if reserved.CompareAndSwap(r, r+n) {
				return n
			}
		}
	}
	var wg sync.WaitGroup
	loadDone := make(chan struct{})
	for s := 0; s < streams; s++ {
		wg.Go(func() {
			for ctx.Err() == nil {
				n := reserve()
				if n == 0 {
					return
				}
				var err error
				if dir == "download" {
					err = downloadOnce(ctx, client, o.DownloadURL, n, func(k int64) { moved.Add(k); used.Add(k) })
				} else {
					err = uploadOnce(ctx, client, o.UploadURL, n, func(k int64) { moved.Add(k); used.Add(k) })
					if err == nil {
						acked.Add(n)
						ackedAtNs.Store(int64(time.Since(start)))
					}
				}
				if err != nil && ctx.Err() == nil {
					firstErr.CompareAndSwap(nil, err)
					return
				}
			}
		})
	}
	go func() { wg.Wait(); close(loadDone) }()

	rate := func() float64 {
		if dir == "upload" {
			if at := ackedAtNs.Load(); at > 0 {
				return mbps(acked.Load(), time.Duration(at).Seconds())
			}
			return 0
		}
		return mbps(moved.Load(), time.Since(start).Seconds())
	}
	// Probe until the load stops (time, bytes or error).
	var samples []float64
	lost := 0
	tick := time.NewTicker(o.ProbeInterval)
	defer tick.Stop()
probing:
	for i := 0; ; i++ {
		select {
		case <-loadDone:
			break probing
		default:
		}
		ms, ok := pr.probe(ctx, i)
		if ok {
			samples = append(samples, ms)
		} else if ctx.Err() == nil {
			lost++
		}
		p := Progress{Phase: dir, Mbps: rate()}
		if ok {
			p.LastRTTMs = ms
		}
		report(p)
		select {
		case <-loadDone:
			break probing
		case <-tick.C:
		}
	}
	cancel()
	<-loadDone
	ph.Seconds = time.Since(start).Seconds()
	ph.Bytes = moved.Load()
	ph.Mbps = mbps(ph.Bytes, ph.Seconds)
	if dir == "upload" && ackedAtNs.Load() > 0 {
		ph.Mbps = rate()
	}
	ph.RTT = summarize(samples, lost)
	if ph.RTT.Samples > 0 {
		ph.IncreaseMs = math.Max(0, round1(ph.RTT.MedianMs-idle.MedianMs))
		ph.Grade = Grade(ph.IncreaseMs)
	}
	switch e, _ := firstErr.Load().(error); {
	case parent.Err() != nil:
		ph.EndedBy = "canceled"
	case e != nil && ph.Bytes == 0:
		ph.EndedBy = "error"
		ph.Error = e.Error()
	case exhausted.Load():
		ph.EndedBy = "bytes"
	default:
		ph.EndedBy = "time"
		if e != nil {
			ph.Error = e.Error()
		}
	}
	return ph
}

func downloadOnce(ctx context.Context, c *http.Client, base string, n int64, add func(int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, withQuery(base, "bytes", strconv.FormatInt(n, 10)), nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	// Never read past what was reserved, whatever the server sends.
	buf := make([]byte, 32<<10)
	body := io.LimitReader(resp.Body, n)
	for {
		k, err := body.Read(buf)
		if k > 0 {
			add(int64(k))
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func uploadOnce(ctx context.Context, c *http.Client, url string, n int64, add func(int64)) error {
	body := &zeroReader{left: n, add: add}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return err
	}
	req.ContentLength = n
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("upload: HTTP %d", resp.StatusCode)
	}
	return nil
}

type zeroReader struct {
	left int64
	add  func(int64)
}

func (z *zeroReader) Read(p []byte) (int, error) {
	if z.left <= 0 {
		return 0, io.EOF
	}
	n := int(min(int64(len(p)), z.left))
	clear(p[:n])
	z.left -= int64(n)
	z.add(int64(n))
	return n, nil
}

// prober sends small keep-alive requests, alternating targets.
type prober struct {
	o      *Options
	client *http.Client
}

func (p *prober) warm(ctx context.Context) {
	var wg sync.WaitGroup
	for i := range p.o.ProbeURLs {
		wg.Go(func() { p.probe(ctx, i) })
	}
	wg.Wait()
}

// probe returns the request->first-byte time in ms of one small request.
func (p *prober) probe(ctx context.Context, i int) (float64, bool) {
	if ctx.Err() != nil {
		return 0, false
	}
	u := p.o.ProbeURLs[i%len(p.o.ProbeURLs)]
	// Trace hooks run on transport goroutines: keep monotonic offsets in atomics.
	t0 := time.Now()
	var wrote, first atomic.Int64
	trace := &httptrace.ClientTrace{
		WroteRequest:         func(httptrace.WroteRequestInfo) { wrote.Store(int64(time.Since(t0)) + 1) },
		GotFirstResponseByte: func() { first.Store(int64(time.Since(t0)) + 1) },
	}
	pctx, cancel := context.WithTimeout(httptrace.WithClientTrace(ctx, trace), p.o.ProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, false
	}
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10))
	resp.Body.Close()
	w, f := wrote.Load(), first.Load()
	if w == 0 || f == 0 || f < w {
		return 0, false
	}
	return float64(time.Duration(f-w).Microseconds()) / 1000, true
}

func summarize(ms []float64, lost int) RTTStats {
	st := RTTStats{Samples: len(ms), Lost: lost}
	if len(ms) == 0 {
		return st
	}
	s := append([]float64(nil), ms...)
	sort.Float64s(s)
	st.MinMs = round1(s[0])
	st.MedianMs = round1(percentile(s, 0.5))
	st.P90Ms = round1(percentile(s, 0.9))
	return st
}

// percentile of sorted s, linear interpolation.
func percentile(s []float64, q float64) float64 {
	if len(s) == 1 {
		return s[0]
	}
	pos := q * float64(len(s)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	return s[lo] + (s[hi]-s[lo])*(pos-float64(lo))
}

func mbps(b int64, sec float64) float64 {
	if sec <= 0 {
		return 0
	}
	return round1(float64(b) * 8 / 1e6 / sec)
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }

func withQuery(u, k, v string) string {
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + k + "=" + v
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
