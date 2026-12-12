package control

import "github.com/tetherx/tetherx/internal/power"

// powerStatus returns the "power" telemetry object, or nil when not wired.
func (s *Server) powerStatus() *power.Status {
	if s.opts.PowerStatus == nil {
		return nil
	}
	st := s.opts.PowerStatus()
	return &st
}
