package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/latencytest"
)

func TestLatencyTestCLIJSON(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/probe", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	mux.HandleFunc("/__down", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("bytes"))
		_, _ = w.Write(make([]byte, n))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	latencyTestHook = func(o *latencytest.Options) {
		o.DownloadURL = srv.URL + "/__down"
		o.UploadURL = srv.URL + "/__up"
		o.ProbeURLs = []string{srv.URL + "/probe"}
		o.ProbeInterval = 20 * time.Millisecond
		o.IdleProbes = 3
		o.Chunk = 256 << 10
	}
	defer func() { latencyTestHook = nil }()

	var out, errb bytes.Buffer
	err := run(context.Background(), []string{"latency-test", "--local", "--download-only", "--json", "--duration", "2s", "--max-mb", "1"}, &out, &errb)
	if err != nil {
		t.Fatalf("%v\n%s", err, errb.String())
	}
	var res latencytest.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out.String())
	}
	if res.Direction != latencytest.DownloadOnly || res.Upload != nil || res.Download == nil || res.Download.EndedBy != "bytes" ||
		res.BytesUsed != 1<<20 || res.MaxBytes != 1<<20 || res.Idle.Samples != 3 || res.Grade == "" {
		t.Fatalf("result = %s", out.String())
	}
	if errb.Len() != 0 {
		t.Errorf("--json wrote progress to stderr: %q", errb.String())
	}

	for _, bad := range [][]string{{"--download-only", "--upload-only"}, {"--max-mb", "0"}, {"--duration", "5m"}} {
		if err := run(context.Background(), append([]string{"latency-test", "--local"}, bad...), &out, &errb); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestLatencyTestPrintAndCarriers(t *testing.T) {
	var b bytes.Buffer
	printLatencyResult(&b, latencytest.Result{
		Grade: "C", IncreaseMs: 120, Idle: latencytest.RTTStats{Samples: 10, MedianMs: 40, P90Ms: 50},
		Download:  &latencytest.Phase{RTT: latencytest.RTTStats{Samples: 40, MedianMs: 160, P90Ms: 300}, IncreaseMs: 120, Grade: "C", Mbps: 95.5, Bytes: 50 << 20, Seconds: 4.2, EndedBy: "bytes"},
		BytesUsed: 50 << 20, MaxBytes: 100 << 20, Phones: []string{"PIXEL"}, SmoothMode: "off",
	})
	for _, want := range []string{"Bufferbloat grade: C", "+120 ms", "95.5 Mbps", "via PIXEL; Smooth mode: off", "tetherx smooth on"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}
	got := carriers(map[string]uint64{"A": 100, "B": 0}, map[string]uint64{"A": 100 + 50<<20, "B": 2 << 20, "C": 1 << 20})
	if strings.Join(got, ",") != "A" {
		t.Errorf("carriers = %v", got)
	}
	got = carriers(map[string]uint64{}, map[string]uint64{"A": 30 << 20, "B": 20 << 20})
	if strings.Join(got, ",") != "A,B" {
		t.Errorf("carriers = %v", got)
	}
}
