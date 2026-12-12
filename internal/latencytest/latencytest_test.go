package latencytest

import (
	"context"
	"errors"

	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// simLink is an httptest server that behaves like a cellular link: transfers
// are rate limited per stream and, while any transfer is active, probe
// responses are delayed by `bloat` (the queue a saturated modem builds).
type simLink struct {
	base, bloat time.Duration
	rate        int64 // bytes/s per stream; 0 = unlimited
	active      atomic.Int32
	sent, recvd atomic.Int64
	srv         *httptest.Server
}

func newSimLink(t *testing.T, base, bloat time.Duration, rate int64) *simLink {
	l := &simLink{base: base, bloat: bloat, rate: rate}
	mux := http.NewServeMux()
	mux.HandleFunc("/probe", func(w http.ResponseWriter, r *http.Request) {
		d := l.base
		if l.active.Load() > 0 {
			d += l.bloat
		}
		select {
		case <-time.After(d):
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/__down", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.ParseInt(r.URL.Query().Get("bytes"), 10, 64)
		l.active.Add(1)
		defer l.active.Add(-1)
		w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
		buf := make([]byte, 16<<10)
		for n > 0 {
			k := min(int64(len(buf)), n)
			if _, err := w.Write(buf[:k]); err != nil {
				return
			}
			l.sent.Add(k)
			n -= k
			if !l.pace(r.Context(), k) {
				return
			}
		}
	})
	mux.HandleFunc("/__up", func(w http.ResponseWriter, r *http.Request) {
		l.active.Add(1)
		defer l.active.Add(-1)
		buf := make([]byte, 16<<10)
		for {
			k, err := r.Body.Read(buf)
			l.recvd.Add(int64(k))
			if err != nil {
				break
			}
			if !l.pace(r.Context(), int64(k)) {
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	})
	l.srv = httptest.NewServer(mux)
	t.Cleanup(l.srv.Close)
	return l
}

func (l *simLink) pace(ctx context.Context, k int64) bool {
	if l.rate <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-time.After(time.Duration(k) * time.Second / time.Duration(l.rate)):
		return true
	case <-ctx.Done():
		return false
	}
}

func (l *simLink) opts() Options {
	return Options{
		DownloadURL:   l.srv.URL + "/__down",
		UploadURL:     l.srv.URL + "/__up",
		ProbeURLs:     []string{l.srv.URL + "/probe", l.srv.URL + "/probe?b"},
		ProbeInterval: 50 * time.Millisecond,
		IdleProbes:    5,
		ProbeTimeout:  time.Second,
		Streams:       2,
		Chunk:         256 << 10,
	}
}

func TestGrade(t *testing.T) {
	for _, c := range []struct {
		ms   float64
		want string
	}{{0, "A+"}, {4.9, "A+"}, {5, "A"}, {29.9, "A"}, {30, "B"}, {59, "B"}, {60, "C"}, {199, "C"}, {200, "D"}, {399, "D"}, {400, "F"}, {2000, "F"}} {
		if g := Grade(c.ms); g != c.want {
			t.Errorf("Grade(%v) = %s, want %s", c.ms, g, c.want)
		}
	}
}

func TestRunMeasuresBloat(t *testing.T) {
	for _, c := range []struct {
		name   string
		bloat  time.Duration
		grades []string
		lo, hi float64
	}{
		{"bloated", 100 * time.Millisecond, []string{"C"}, 80, 160},
		{"clean", 0, []string{"A+", "A"}, 0, 29},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newSimLink(t, 2*time.Millisecond, c.bloat, 2<<20)
			o := l.opts()
			o.Duration = 2 * time.Second
			res, err := Run(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			if res.Idle.Samples < 4 || res.Idle.MedianMs > 30 {
				t.Fatalf("idle = %+v", res.Idle)
			}
			for _, ph := range []*Phase{res.Download, res.Upload} {
				if ph == nil || ph.RTT.Samples < 3 || ph.Bytes == 0 || ph.Mbps <= 0 || ph.EndedBy != "time" {
					t.Fatalf("phase = %+v", ph)
				}
				if ph.IncreaseMs < c.lo || ph.IncreaseMs > c.hi {
					t.Errorf("increase %.1f ms not in [%v, %v]", ph.IncreaseMs, c.lo, c.hi)
				}
			}
			ok := false
			for _, g := range c.grades {
				ok = ok || res.Grade == g
			}
			if !ok {
				t.Errorf("grade %q, want %v (result %+v)", res.Grade, c.grades, res)
			}
			if res.BytesUsed != res.Download.Bytes+res.Upload.Bytes {
				t.Errorf("bytes used %d != %d + %d", res.BytesUsed, res.Download.Bytes, res.Upload.Bytes)
			}
		})
	}
}

func TestByteCapStopsEarly(t *testing.T) {
	l := newSimLink(t, time.Millisecond, 0, 0) // unlimited rate
	o := l.opts()
	o.Duration = 10 * time.Second
	o.MaxBytes = 3 << 20
	start := time.Now()
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("byte cap did not end the test early: %v", time.Since(start))
	}
	if res.BytesUsed > o.MaxBytes || l.sent.Load()+l.recvd.Load() > o.MaxBytes {
		t.Fatalf("over cap: used %d, server saw %d+%d, cap %d", res.BytesUsed, l.sent.Load(), l.recvd.Load(), o.MaxBytes)
	}
	if res.Download.EndedBy != "bytes" || res.Upload.EndedBy != "bytes" {
		t.Errorf("ended by %s / %s, want bytes", res.Download.EndedBy, res.Upload.EndedBy)
	}
	if res.Download.Bytes > o.MaxBytes*7/10 {
		t.Errorf("download used %d of a %d budget", res.Download.Bytes, o.MaxBytes*7/10)
	}
}

func TestCancelIsPromptAndLeakFree(t *testing.T) {
	before := runtime.NumGoroutine()
	l := newSimLink(t, time.Millisecond, 50*time.Millisecond, 256<<10)
	o := l.opts()
	o.Duration = 30 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	var sawLoad atomic.Bool
	o.Progress = func(p Progress) {
		if p.Phase == "download" && !sawLoad.Swap(true) {
			time.AfterFunc(300*time.Millisecond, cancel)
		}
	}
	done := make(chan struct{})
	var res Result
	var err error
	go func() { res, err = Run(ctx, o); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if !errors.Is(err, context.Canceled) || !res.Canceled || res.Download == nil || res.Download.EndedBy != "canceled" || res.Upload != nil {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	l.srv.CloseClientConnections()
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before+3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before+3 {
		buf := make([]byte, 1<<16)
		t.Fatalf("goroutines %d -> %d\n%s", before, n, buf[:runtime.Stack(buf, true)])
	}
}

func TestUnreachableProbes(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	res, err := Run(context.Background(), Options{ProbeURLs: []string{url}, IdleProbes: 2, ProbeInterval: time.Millisecond, ProbeTimeout: 200 * time.Millisecond})
	if err == nil || res.Idle.Samples != 0 || res.Download != nil || res.BytesUsed != 0 {
		t.Fatalf("err=%v res=%+v", err, res)
	}
}

func TestRunnerHistoryAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "latency_test.json")
	release := make(chan struct{})
	n := 0
	run := func(ctx context.Context, o Options) (Result, error) {
		n++
		if n == 1 {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return Result{StartedAt: time.Now(), Grade: "B", IncreaseMs: float64(n), MaxBytes: o.MaxBytes}, nil
	}
	var changes atomic.Int32
	r := NewRunner(run, path, nil)
	r.SetOnChange(func() { changes.Add(1) })
	done, err := r.Start(context.Background(), Options{MaxBytes: 7})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Start(context.Background(), Options{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("second start: %v", err)
	}
	if st := r.Status(false); !st.Running || st.Progress == nil {
		t.Fatalf("status while running = %+v", st)
	}
	close(release)
	<-done
	for i := 0; i < 12; i++ {
		d, err := r.Start(context.Background(), Options{})
		if err != nil {
			t.Fatal(err)
		}
		<-d
	}
	st := r.Status(true)
	if st.Running || len(st.History) != HistoryLen || st.Last.IncreaseMs != 13 || st.History[0].IncreaseMs != 13 || st.History[9].IncreaseMs != 4 {
		t.Fatalf("status = %+v", st)
	}
	if changes.Load() == 0 {
		t.Error("no change notifications")
	}
	r2 := NewRunner(run, path, nil)
	if st := r2.Status(true); st.Last == nil || st.Last.IncreaseMs != 13 || len(st.History) != 1 {
		t.Fatalf("reloaded = %+v", st)
	}
}
