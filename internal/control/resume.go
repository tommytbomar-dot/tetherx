package control

import "github.com/tetherx/tetherx/internal/session"

// resumeStatus returns the "resume" telemetry object, or nil when not wired.
func (s *Server) resumeStatus() *session.ResumeStatus {
	if s.opts.ResumeStatus == nil {
		return nil
	}
	st := s.opts.ResumeStatus()
	return &st
}
