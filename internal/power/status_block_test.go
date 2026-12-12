package power

import (
	"context"
	"io"
	"testing"
	"time"
)

// blockingInhibitor stands in for logind Inhibit waiting on a polkit prompt.
type blockingInhibitor struct {
	entered chan struct{}
	release chan struct{}
}

func (b *blockingInhibitor) Inhibit(context.Context, string, string, string, string) (io.Closer, error) {
	close(b.entered)
	<-b.release
	return io.NopCloser(nil), nil
}

// Status (/api/status) must not stall while the inhibitor call is in flight
// (logind/polkit may take up to 30s).
func TestStatusNotBlockedByInhibitCall(t *testing.T) {
	inh := &blockingInhibitor{entered: make(chan struct{}), release: make(chan struct{})}
	c := New(Options{
		ActiveSessions: func() int { return 1 },
		Inhibitor:      inh,
		Battery:        &fakeBattery{b: Battery{Present: true, Percent: 80}},
	})
	done := make(chan struct{})
	go func() { c.Step(context.Background()); close(done) }()
	<-inh.entered
	got := make(chan Status, 1)
	go func() { got <- c.Status() }()
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		close(inh.release)
		<-done
		t.Fatal("Status() blocked while Inhibit was in progress")
	}
	close(inh.release)
	<-done
	if st := c.Status(); !st.Inhibiting {
		t.Fatalf("lock not recorded after Inhibit returned: %+v", st)
	}
}
