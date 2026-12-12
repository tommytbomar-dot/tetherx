package latencytest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// HistoryLen is how many results a Runner keeps in memory.
const HistoryLen = 10

// ErrBusy is returned by Runner.Start while a test is running.
var ErrBusy = errors.New("a latency test is already running")

// RunFunc runs one test (Run, wrapped by the daemon to add phones / Smooth mode).
type RunFunc func(ctx context.Context, o Options) (Result, error)

// Status is the "latency_test" object of /api/status and GET /api/latency-test.
type Status struct {
	Running  bool      `json:"running"`
	Progress *Progress `json:"progress,omitempty"`
	Last     *Result   `json:"last,omitempty"`
	History  []Result  `json:"history,omitempty"`
}

// Runner runs one test at a time in the background, keeps the last HistoryLen
// results and persists the last one to statePath (if set).
type Runner struct {
	run       RunFunc
	statePath string
	onChange  func()

	mu       sync.Mutex
	cancel   context.CancelFunc
	done     chan struct{}
	progress *Progress
	history  []Result // oldest first
	lastPush time.Time
}

// NewRunner loads the persisted last result from statePath (ignored if missing).
func NewRunner(run RunFunc, statePath string, onChange func()) *Runner {
	if run == nil {
		run = Run
	}
	r := &Runner{run: run, statePath: statePath, onChange: onChange}
	if statePath != "" {
		if b, err := os.ReadFile(statePath); err == nil {
			var last Result
			if json.Unmarshal(b, &last) == nil && !last.StartedAt.IsZero() {
				r.history = []Result{last}
			}
		}
	}
	return r
}

// Start begins a test in the background under parent (the daemon context).
// The returned channel closes when it ends.
func (r *Runner) Start(parent context.Context, o Options) (<-chan struct{}, error) {
	r.mu.Lock()
	if r.done != nil {
		r.mu.Unlock()
		return nil, ErrBusy
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	r.cancel, r.done = cancel, done
	r.progress = &Progress{Phase: "starting"}
	user := o.Progress
	o.Progress = func(p Progress) {
		if user != nil {
			user(p)
		}
		r.mu.Lock()
		r.progress = &p
		push := time.Since(r.lastPush) >= time.Second || p.Phase == "done"
		if push {
			r.lastPush = time.Now()
		}
		r.mu.Unlock()
		if push {
			r.notify()
		}
	}
	go func() {
		defer close(done)
		defer cancel()
		res, _ := r.run(ctx, o)
		r.mu.Lock()
		r.history = append(r.history, res)
		if len(r.history) > HistoryLen {
			r.history = append([]Result(nil), r.history[len(r.history)-HistoryLen:]...)
		}
		r.cancel, r.done, r.progress = nil, nil, nil
		r.mu.Unlock()
		r.persist(res)
		r.notify()
	}()
	r.mu.Unlock()
	r.notify()
	return done, nil
}

// Cancel stops a running test (no-op otherwise); the partial result is kept.
func (r *Runner) Cancel() {
	r.mu.Lock()
	c := r.cancel
	r.mu.Unlock()
	if c != nil {
		c()
	}
}

// Wait blocks until no test is running or ctx ends.
func (r *Runner) Wait(ctx context.Context) {
	r.mu.Lock()
	d := r.done
	r.mu.Unlock()
	if d == nil {
		return
	}
	select {
	case <-d:
	case <-ctx.Done():
	}
}

// Status returns the current state; withHistory adds all kept results (newest first).
func (r *Runner) Status(withHistory bool) Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := Status{Running: r.done != nil}
	if r.progress != nil {
		p := *r.progress
		st.Progress = &p
	}
	if n := len(r.history); n > 0 {
		last := r.history[n-1]
		st.Last = &last
		if withHistory {
			for i := n - 1; i >= 0; i-- {
				st.History = append(st.History, r.history[i])
			}
		}
	}
	return st
}

func (r *Runner) persist(res Result) {
	if r.statePath == "" {
		return
	}
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(r.statePath), 0o755)
	tmp := r.statePath + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, r.statePath)
	}
}

// SetOnChange sets the callback run when progress or results change.
func (r *Runner) SetOnChange(f func()) {
	r.mu.Lock()
	r.onChange = f
	r.mu.Unlock()
}

func (r *Runner) notify() {
	r.mu.Lock()
	f := r.onChange
	r.mu.Unlock()
	if f != nil {
		f()
	}
}
