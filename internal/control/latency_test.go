package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/latencytest"
)

func TestLatencyTestAPI(t *testing.T) {
	var got latencytest.Options
	block := make(chan struct{})
	run := func(ctx context.Context, o latencytest.Options) (latencytest.Result, error) {
		got = o
		if o.Direction == latencytest.UploadOnly {
			<-ctx.Done() // runs until canceled
			return latencytest.Result{StartedAt: time.Now(), Canceled: true}, ctx.Err()
		}
		<-block
		return latencytest.Result{StartedAt: time.Now(), Grade: "A", Phones: []string{"PIXEL"}, SmoothMode: "auto"}, nil
	}
	lt := latencytest.NewRunner(run, "", nil)
	s := NewServer(Options{Config: config.Default(), LatencyTest: lt})
	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.handleLatencyTest(rec, httptest.NewRequest(http.MethodPost, "/api/latency-test", strings.NewReader(body)))
		return rec
	}

	go func() { time.Sleep(50 * time.Millisecond); close(block) }()
	rec := post(`{"duration_s":5,"direction":"download","max_mb":20,"wait":true}`)
	var st latencytest.Status
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &st) != nil || st.Running || st.Last == nil || st.Last.Grade != "A" || st.Last.Phones[0] != "PIXEL" {
		t.Fatalf("POST wait = %d %s", rec.Code, rec.Body)
	}
	if got.Duration != 5*time.Second || got.MaxBytes != 20<<20 || got.Direction != latencytest.DownloadOnly {
		t.Fatalf("options = %+v", got)
	}
	if f := s.buildTelemetry(context.Background()); f.LatencyTest == nil || f.LatencyTest.Last == nil {
		t.Fatalf("status has no latency_test: %+v", f.LatencyTest)
	}

	if rec := post(`{"direction":"upload"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("async start = %d %s", rec.Code, rec.Body)
	}
	if rec := post(`{}`); rec.Code != http.StatusConflict {
		t.Fatalf("second start = %d", rec.Code)
	}
	if rec := post(`{"action":"cancel"}`); rec.Code != 200 {
		t.Fatalf("cancel = %d", rec.Code)
	}
	lt.Wait(context.Background())
	rec = httptest.NewRecorder()
	s.handleLatencyTest(rec, httptest.NewRequest(http.MethodGet, "/api/latency-test", nil))
	if json.Unmarshal(rec.Body.Bytes(), &st) != nil || st.Running || len(st.History) != 2 || !st.History[0].Canceled {
		t.Fatalf("GET = %s", rec.Body)
	}
	for _, bad := range []string{`{"direction":"sideways"}`, `{"duration_s":1000}`, `{"action":"explode"}`} {
		if rec := post(bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d", bad, rec.Code)
		}
	}
}
