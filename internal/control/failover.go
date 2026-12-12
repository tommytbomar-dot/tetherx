package control

import (
	"net/http"

	"github.com/tetherx/tetherx/internal/failover"
)

// failoverStatus returns the "failover" telemetry object, or nil when not wired.
func (s *Server) failoverStatus() *failover.Status {
	if s.opts.FailoverStatus == nil {
		return nil
	}
	st := s.opts.FailoverStatus()
	return &st
}

// FailoverResponse is the body of /api/failover.
type FailoverResponse struct {
	Status *failover.Status    `json:"status,omitempty"`
	Plan   []failover.PlanStep `json:"plan,omitempty"`
}

// handleFailover: GET = status; POST {"enabled":bool} turns failover on/off
// (saved to config); POST {"action":"test"} returns the dry-run plan.
func (s *Server) handleFailover(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, FailoverResponse{Status: s.failoverStatus()})
		return
	case http.MethodPost:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !allowLocalMutationOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	var req struct {
		Enabled *bool  `json:"enabled"`
		Action  string `json:"action"`
	}
	if err := decodeJSONBody(r.Body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	switch {
	case req.Action == "test":
		if s.opts.FailoverPlan == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "failover not available")
			return
		}
		writeJSON(w, http.StatusOK, FailoverResponse{Status: s.failoverStatus(), Plan: s.opts.FailoverPlan(r.Context())})
	case req.Enabled != nil:
		cfg := s.currentConfig()
		cfg.Failover.Enabled = *req.Enabled
		if err := s.updateConfig(cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, FailoverResponse{Status: s.failoverStatus()})
	default:
		writeJSONError(w, http.StatusBadRequest, `missing "enabled" or "action"`)
	}
}
