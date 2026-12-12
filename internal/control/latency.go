package control

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/tetherx/tetherx/internal/latencytest"
)

// LatencyTestRequest is the body of POST /api/latency-test.
type LatencyTestRequest struct {
	// Action is "start" (default) or "cancel".
	Action      string  `json:"action,omitempty"`
	DurationSec float64 `json:"duration_s,omitempty"`
	// Direction is both (default), download or upload.
	Direction string `json:"direction,omitempty"`
	MaxMB     int64  `json:"max_mb,omitempty"`
	// Wait blocks until the test ends and returns the final status.
	Wait bool `json:"wait,omitempty"`
}

// latencyStatus is the "latency_test" telemetry object (nil when not wired).
func (s *Server) latencyStatus() *latencytest.Status {
	if s.opts.LatencyTest == nil {
		return nil
	}
	st := s.opts.LatencyTest.Status(false)
	return &st
}

// handleLatencyTest: GET = status with history; POST starts a test (202, or 200
// with the result when "wait") or {"action":"cancel"} stops it.
func (s *Server) handleLatencyTest(w http.ResponseWriter, r *http.Request) {
	lt := s.opts.LatencyTest
	if lt == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "latency test not available")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, lt.Status(true))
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
	var req LatencyTestRequest
	if r.ContentLength != 0 {
		if err := decodeJSONBody(r.Body, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	switch req.Action {
	case "cancel":
		lt.Cancel()
		writeJSON(w, http.StatusOK, lt.Status(false))
		return
	case "", "start":
	default:
		writeJSONError(w, http.StatusBadRequest, `action must be "start" or "cancel"`)
		return
	}
	dir, err := latencytest.ParseDirection(req.Direction)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.DurationSec < 0 || req.DurationSec > 120 || req.MaxMB < 0 || req.MaxMB > 1000 {
		writeJSONError(w, http.StatusBadRequest, "duration_s must be 0-120 and max_mb 0-1000")
		return
	}
	opts := latencytest.Options{
		Duration:  time.Duration(req.DurationSec * float64(time.Second)),
		Direction: dir,
		MaxBytes:  req.MaxMB << 20,
	}
	// The test outlives this request unless the caller waits for it.
	parent := s.baseCtx()
	done, err := lt.Start(parent, opts)
	if errors.Is(err, latencytest.ErrBusy) {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !req.Wait {
		writeJSON(w, http.StatusAccepted, lt.Status(false))
		return
	}
	select {
	case <-done:
	case <-r.Context().Done():
		lt.Cancel() // the waiting client went away (e.g. Ctrl-C)
		<-done
	}
	writeJSON(w, http.StatusOK, lt.Status(false))
}

// baseCtx is the server's lifetime context (Background before Start).
func (s *Server) baseCtx() context.Context {
	if s.ctx == nil {
		return context.Background()
	}
	return s.ctx
}
