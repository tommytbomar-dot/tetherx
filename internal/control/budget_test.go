package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tetherx/tetherx/internal/budget"
	"github.com/tetherx/tetherx/internal/config"
)

func TestBudgetAPI(t *testing.T) {
	dir := t.TempDir()
	tr := budget.New(budget.Options{StatePath: filepath.Join(dir, "budget.json")})
	cfgPath := filepath.Join(dir, "config.toml")
	s := NewServer(Options{Config: config.Default(), ConfigPath: cfgPath, Budget: tr})

	rec := httptest.NewRecorder()
	body := `{"reset_day":5,"phones":{"MOM":{"name":"Mom","cap_gb":10}},"clients":[{"name":"TV","mac":"94:B3:F7:E8:48:70","cap_gb":20,"action":"throttle","throttle_kbit":3000}]}`
	s.handleBudget(rec, httptest.NewRequest(http.MethodPost, "/api/budget", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST = %d %s", rec.Code, rec.Body)
	}
	var rep budget.Report
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Days) != 31 || len(rep.Entities) != 2 || rep.Config.Clients[0].MAC != "94:b3:f7:e8:48:70" || rep.Config.Clients[0].Action != "throttle_kbit" {
		t.Fatalf("report = %+v", rep)
	}
	saved, err := config.Load(cfgPath)
	if err != nil || saved.Budget.Phones["MOM"].CapGB != 10 || saved.Budget.ResetDay != 5 {
		t.Fatalf("config not saved: %+v %v", saved.Budget, err)
	}

	for _, bad := range []string{
		`{"reset_day":40}`,
		`{"clients":[{"name":"x"}]}`,
		`{"clients":[{"name":"x","ip":"10.42.0.5","action":"explode"}]}`,
		`{"clients":[{"name":"x","ip":"10.42.0.5","action":"throttle_kbit"}]}`,
		`{"clients":[{"name":"x","mac":"zz"}]}`,
	} {
		rec = httptest.NewRecorder()
		s.handleBudget(rec, httptest.NewRequest(http.MethodPost, "/api/budget", strings.NewReader(bad)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: code %d", bad, rec.Code)
		}
	}

	rec = httptest.NewRecorder()
	s.handleBudgetReset(rec, httptest.NewRequest(http.MethodPost, "/api/budget/reset", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("reset all = %d %s", rec.Code, rec.Body)
	}

	rec = httptest.NewRecorder()
	s.handleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var m map[string]json.RawMessage
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	if !strings.Contains(string(m["budget"]), `"enabled":true`) {
		t.Fatalf("status budget = %s", m["budget"])
	}
}
