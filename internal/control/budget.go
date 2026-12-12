package control

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/tetherx/tetherx/internal/budget"
	"github.com/tetherx/tetherx/internal/config"
)

func (s *Server) budgetSummary() *budget.Summary {
	if s.opts.Budget == nil {
		return nil
	}
	sum := s.opts.Budget.Summary()
	return &sum
}

// handleBudget serves GET /api/budget (usage, caps, cycles, 31-day history) and
// POST /api/budget (replace the [budget] config section; saved to config.toml).
func (s *Server) handleBudget(w http.ResponseWriter, r *http.Request) {
	if s.opts.Budget == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "data budget not available")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.opts.Budget.Report())
	case http.MethodPost, http.MethodPut:
		if !allowLocalMutationOrigin(r) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		var bc config.BudgetConfig
		if err := decodeJSONBody(r.Body, &bc); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := ValidateBudget(&bc); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		cfg := s.currentConfig()
		cfg.Budget = bc
		if err := s.updateConfig(cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.opts.Budget.SetConfig(bc)
		writeJSON(w, http.StatusOK, s.opts.Budget.Report())
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleBudgetReset zeroes the current cycle: body {"key":"phone:SERIAL"} for
// one entity, or {} / no body for all. Lifts any pause/throttle at once.
func (s *Server) handleBudgetReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !allowLocalMutationOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	if s.opts.Budget == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "data budget not available")
		return
	}
	var req struct {
		Key string `json:"key"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSONBody(r.Body, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if err := s.opts.Budget.Reset(strings.TrimSpace(req.Key)); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.NotifyChange()
	writeJSON(w, http.StatusOK, s.opts.Budget.Report())
}

// ValidateBudget checks and normalises a [budget] section.
func ValidateBudget(bc *config.BudgetConfig) error {
	if bc.ResetDay < 0 || bc.ResetDay > 31 {
		return fmt.Errorf("reset_day %d out of range 1..31", bc.ResetDay)
	}
	if bc.LaptopCapGB < 0 {
		return fmt.Errorf("laptop_cap_gb must be >= 0")
	}
	for serial, p := range bc.Phones {
		if strings.TrimSpace(serial) == "" {
			return fmt.Errorf("phone budget needs a serial")
		}
		if p.CapGB < 0 || p.ResetDay < 0 || p.ResetDay > 31 {
			return fmt.Errorf("phone %s: cap_gb must be >= 0 and reset_day 1..31", serial)
		}
	}
	for i := range bc.Clients {
		c := &bc.Clients[i]
		c.MAC = strings.ToLower(strings.TrimSpace(c.MAC))
		c.IP = strings.TrimSpace(c.IP)
		c.Action = strings.ToLower(strings.TrimSpace(c.Action))
		if c.MAC == "" && c.IP == "" {
			return fmt.Errorf("client %q needs a mac or ip", c.Name)
		}
		if c.MAC != "" {
			if _, err := net.ParseMAC(c.MAC); err != nil {
				return fmt.Errorf("client %q: bad mac %q", c.Name, c.MAC)
			}
		}
		if c.IP != "" {
			if ip, err := netip.ParseAddr(c.IP); err != nil || !ip.Is4() {
				return fmt.Errorf("client %q: ip must be IPv4", c.Name)
			}
		}
		if c.CapGB < 0 || c.ResetDay < 0 || c.ResetDay > 31 {
			return fmt.Errorf("client %q: cap_gb must be >= 0 and reset_day 1..31", c.Name)
		}
		switch c.Action {
		case "", "warn", "pause":
		case "throttle", "throttle_kbit":
			c.Action = "throttle_kbit"
			if c.ThrottleKbit <= 0 {
				return fmt.Errorf("client %q: throttle_kbit action needs throttle_kbit > 0", c.Name)
			}
		default:
			return fmt.Errorf("client %q: action must be warn, pause or throttle_kbit", c.Name)
		}
	}
	return nil
}
