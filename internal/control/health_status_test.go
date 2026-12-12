package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/health"
	"github.com/tetherx/tetherx/internal/session"
)

func TestStatusIncludesWarningsAndVersion(t *testing.T) {
	s := NewServer(Options{Config: config.Default()})
	get := func() map[string]json.RawMessage {
		rec := httptest.NewRecorder()
		s.handleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
		var m map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	health.Clear("test.status")
	if m := get(); string(m["warnings"]) != "[]" || len(m["version"]) == 0 {
		t.Fatalf("want empty warnings array and a version, got warnings=%s version=%s", m["warnings"], m["version"])
	}
	health.Set("test.status", health.Crit, "Broken", "detail", "tetherx doctor")
	defer health.Clear("test.status")
	var ws []health.Warning
	if err := json.Unmarshal(get()["warnings"], &ws); err != nil || len(ws) == 0 || ws[0].ID != "test.status" || ws[0].Fix != "tetherx doctor" {
		t.Fatalf("warnings not surfaced: %+v err=%v", ws, err)
	}
}

func TestSamplePhoneRates(t *testing.T) {
	s := NewServer(Options{})
	t0 := time.Now()
	snap := func(rx, tx uint64) []session.Snapshot {
		return []session.Snapshot{{Serial: "A", RxBytes: rx, TxBytes: tx}}
	}
	if r := s.samplePhoneRates(t0, snap(0, 0)); r != nil {
		t.Fatalf("first sample has no rate, got %v", r)
	}
	r := s.samplePhoneRates(t0.Add(time.Second), snap(1_000_000, 125_000))
	if got := r["A"]; got.RxMbps != 8 || got.TxMbps != 1 {
		t.Fatalf("want 8/1 Mbps, got %+v", got)
	}
	if r := s.samplePhoneRates(t0.Add(time.Minute), snap(2_000_000, 0)); r != nil {
		t.Fatalf("stale baseline must restart, not average, got %v", r)
	}
}

func TestSocketGroupAppliedOrWarned(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "x.sock")
	s := NewServer(Options{SocketPath: sock, SocketGroup: strconv.Itoa(os.Getgid()), SocketMode: 0o660})
	if err := s.bindUnixSocket(); err != nil {
		t.Fatal(err)
	}
	defer s.unixLn.Close()
	for _, w := range health.List() {
		if w.ID == socketGroupWarningID {
			t.Fatalf("own gid should apply cleanly: %+v", w)
		}
	}
	if fi, _ := os.Stat(sock); fi.Mode().Perm() != 0o660 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	s.opts.SocketGroup = "no-such-group-tetherx-test"
	s.applySocketGroup(sock)
	defer health.Clear(socketGroupWarningID)
	found := false
	for _, w := range health.List() {
		found = found || w.ID == socketGroupWarningID
	}
	if !found {
		t.Fatal("unknown group should raise a health warning, not fail")
	}
}
