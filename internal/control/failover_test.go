package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/failover"
)

func TestFailoverEndpoint(t *testing.T) {
	cfg := config.Default()
	planned := 0
	s := NewServer(Options{
		Config:    cfg,
		GetConfig: func() config.Config { return cfg },
		SaveConfig: func(c config.Config) error {
			cfg = c
			return nil
		},
		FailoverStatus: func() failover.Status {
			return failover.Status{Enabled: cfg.Failover.Enabled, State: failover.StateIdle}
		},
		FailoverPlan: func(context.Context) []failover.PlanStep {
			planned++
			return []failover.PlanStep{{Backend: "usb-tether", Usable: true, Steps: []string{"x"}}}
		},
	})
	do := func(method, body string) (int, FailoverResponse) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/api/failover", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		s.handleFailover(rec, req)
		var r FailoverResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &r)
		return rec.Code, r
	}
	if code, r := do(http.MethodGet, ""); code != 200 || r.Status == nil || r.Status.Enabled {
		t.Fatalf("GET %d %+v", code, r)
	}
	if code, r := do(http.MethodPost, `{"enabled":true}`); code != 200 || !r.Status.Enabled || !cfg.Failover.Enabled {
		t.Fatalf("enable %d %+v cfg=%v", code, r, cfg.Failover.Enabled)
	}
	if code, r := do(http.MethodPost, `{"action":"test"}`); code != 200 || len(r.Plan) != 1 || planned != 1 {
		t.Fatalf("test %d %+v", code, r)
	}
	if code, _ := do(http.MethodPost, `{}`); code != 400 {
		t.Fatalf("empty body want 400, got %d", code)
	}
	// Telemetry carries the failover object.
	rec := httptest.NewRecorder()
	s.handleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var m map[string]json.RawMessage
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	if !strings.Contains(string(m["failover"]), `"state":"idle"`) {
		t.Fatalf("status failover = %s", m["failover"])
	}
}

func TestFailoverConfigValidation(t *testing.T) {
	bad := []config.FailoverConfig{
		{Order: []string{"wifi"}},
		{Order: []string{"nm:"}},
		{USBFunction: "rndis;reboot"},
		{ProbeURL: "ftp://x"},
	}
	for _, f := range bad {
		if f.Validate() == nil {
			t.Errorf("want error for %+v", f)
		}
	}
	if err := config.Default().Failover.Validate(); err != nil {
		t.Fatal(err)
	}
}
