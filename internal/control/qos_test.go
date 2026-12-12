package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/qos"
)

func TestQoSAPI(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	var applied string
	s := NewServer(Options{
		Config:     config.Default(),
		ConfigPath: cfgPath,
		QoSStatus: func() qos.Status {
			return qos.Status{Mode: applied, State: "steady", DownKbit: 72000, UpKbit: 9000, RTTBaselineMs: 48, RTTNowMs: 61}
		},
		SetQoSMode: func(_ context.Context, mode string) error { applied = mode; return nil },
	})
	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.handleQoS(rec, httptest.NewRequest(http.MethodPost, "/api/qos", strings.NewReader(body)))
		return rec
	}
	rec := post(`{"mode":"on"}`)
	if rec.Code != http.StatusOK || applied != "auto" {
		t.Fatalf("POST on: code %d applied %q body %s", rec.Code, applied, rec.Body)
	}
	var st qos.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || st.Mode != "auto" || st.DownKbit != 72000 {
		t.Fatalf("POST response %+v err %v", st, err)
	}
	if got, err := config.Load(cfgPath); err != nil || got.QoS.Mode != "auto" {
		t.Fatalf("saved [qos] mode = %q err %v", got.QoS.Mode, err)
	}
	if rec := post(`{"mode":"turbo"}`); rec.Code != http.StatusBadRequest || applied != "auto" {
		t.Fatalf("bad mode: code %d applied %q", rec.Code, applied)
	}
	// Status carries the qos object.
	rec = httptest.NewRecorder()
	s.handleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var m map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"mode":"auto"`, `"down_kbit":72000`, `"up_kbit":9000`, `"rtt_baseline_ms":48`, `"rtt_now_ms":61`, `"state":"steady"`} {
		if !strings.Contains(string(m["qos"]), k) {
			t.Fatalf("status qos %s missing %s", m["qos"], k)
		}
	}
	if rec := post(`{"mode":"off"}`); rec.Code != http.StatusOK || applied != "off" {
		t.Fatalf("POST off: code %d applied %q", rec.Code, applied)
	}
}
