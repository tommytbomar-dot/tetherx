package control

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHostGuard(t *testing.T) {
	s := &Server{}
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	h := s.hostGuard(ok)
	for host, want := range map[string]int{
		"127.0.0.1:17420": 204, "localhost:17420": 204, "[::1]:17420": 204, "LOCALHOST": 204,
		"localhost.:17420": 204, "evil.example:17420": 403, "evil.example": 403,
		"127.0.0.1.nip.io:17420": 403, "": 403, "10.42.0.1:17420": 204, "[fe80::1]:80": 204, "tetherx.local": 403,
	} {
		r := httptest.NewRequest("GET", "/api/status", nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("Host %q: got %d want %d", host, w.Code, want)
		}
	}
}
