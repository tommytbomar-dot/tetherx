package budget

import (
	"net/netip"
	"sort"
	"strings"

	"github.com/tetherx/tetherx/internal/config"
)

// EntityUsage is one phone, hotspot client, or the laptop itself.
type EntityUsage struct {
	Key        string   `json:"key"`  // "phone:SERIAL", "client:MAC|IP", "laptop"
	Kind       string   `json:"kind"` // phone | client | laptop
	Name       string   `json:"name"`
	Bytes      uint64   `json:"bytes"`
	CapBytes   uint64   `json:"cap_bytes,omitempty"`
	Pct        float64  `json:"pct,omitempty"`
	Level      int      `json:"level"` // 0, 80, 100
	CycleStart string   `json:"cycle_start"`
	CycleEnd   string   `json:"cycle_end"`
	ResetDay   int      `json:"reset_day"`
	IPs        []string `json:"ips,omitempty"`
	Action     string   `json:"action,omitempty"`
	Enforced   string   `json:"enforced,omitempty"` // "paused", "throttled N kbit/s"
}

// DayUsage is one day of history (bytes by entity key).
type DayUsage struct {
	Date  string            `json:"date"`
	Total uint64            `json:"total"`
	Bytes map[string]uint64 `json:"bytes"`
}

// Report is GET /api/budget.
type Report struct {
	Enabled      bool                `json:"enabled"`
	CountClients bool                `json:"count_clients"`
	Table        string              `json:"table"`
	TableActive  bool                `json:"table_active"`
	NftError     string              `json:"nft_error,omitempty"`
	Entities     []EntityUsage       `json:"entities"`
	Days         []DayUsage          `json:"days"`
	Config       config.BudgetConfig `json:"config"`
}

// Summary is the compact "budget" field of /api/status.
type Summary struct {
	Enabled   bool    `json:"enabled"`
	WorstName string  `json:"worst_name,omitempty"`
	WorstPct  float64 `json:"worst_pct,omitempty"`
	Alerts    int     `json:"alerts"`
	Enforced  int     `json:"enforced"`
}

func kindOf(key string) string {
	switch {
	case key == laptopKey:
		return "laptop"
	case strings.HasPrefix(key, "phone:"):
		return "phone"
	}
	return "client"
}

// Report returns usage, caps, cycles and the last 31 days of history.
func (t *Tracker) Report() Report {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	r := Report{
		Enabled:      !t.cfg.Disabled,
		CountClients: t.cfg.CountClients,
		Table:        TableFamily + " " + TableName,
		TableActive:  t.installed,
		NftError:     t.nftErr,
		Config:       t.cfg,
		Entities:     []EntityUsage{},
		Days:         []DayUsage{},
	}
	keys := map[string]bool{}
	for k := range t.st.Cycles {
		keys[k] = true
	}
	for serial := range t.cfg.Phones {
		keys[phoneKey(serial)] = true
	}
	for _, c := range t.cfg.Clients {
		if id := clientID(c); id != "" {
			keys[clientKey(id)] = true
		}
	}
	ipsBy := map[string][]string{}
	enfBy := map[string]string{}
	for ip, k := range t.knownIPs {
		ipsBy[k] = append(ipsBy[k], ip.String())
		if e, ok := t.enforced[ip]; ok {
			enfBy[k] = e.String()
		}
	}
	for k := range keys {
		rd := t.resetDayFor(k)
		start, end := CycleBounds(now, rd)
		e := EntityUsage{Key: k, Kind: kindOf(k), Name: t.displayName(k), CapBytes: t.capFor(k),
			CycleStart: dayKey(start), CycleEnd: dayKey(end), ResetDay: rd, Enforced: enfBy[k]}
		if cu := t.st.Cycles[k]; cu != nil && cu.Start == dayKey(start) {
			e.Bytes = cu.Bytes
		}
		e.Level = Level(e.Bytes, e.CapBytes)
		if e.CapBytes > 0 {
			e.Pct = float64(e.Bytes) * 100 / float64(e.CapBytes)
		}
		ips := ipsBy[k]
		sort.Slice(ips, func(i, j int) bool {
			a, _ := netip.ParseAddr(ips[i])
			b, _ := netip.ParseAddr(ips[j])
			return a.Less(b)
		})
		e.IPs = ips
		if c, ok := t.clientCfg(k); ok {
			e.Action = c.Action
			if e.Action == "" {
				e.Action = "warn"
			}
		}
		r.Entities = append(r.Entities, e)
	}
	order := map[string]int{"phone": 0, "laptop": 1, "client": 2}
	sort.Slice(r.Entities, func(i, j int) bool {
		a, b := r.Entities[i], r.Entities[j]
		if order[a.Kind] != order[b.Kind] {
			return order[a.Kind] < order[b.Kind]
		}
		return a.Key < b.Key
	})
	for i := historyAPIDays - 1; i >= 0; i-- {
		d := dayKey(now.AddDate(0, 0, -i))
		du := DayUsage{Date: d, Bytes: map[string]uint64{}}
		for k, v := range t.st.Daily[d] {
			du.Bytes[k] = v
			if strings.HasPrefix(k, "phone:") {
				du.Total += v // phones carry everything (clients + laptop)
			}
		}
		r.Days = append(r.Days, du)
	}
	return r
}

// Summary returns the compact status block.
func (t *Tracker) Summary() Summary {
	rep := t.Report()
	s := Summary{Enabled: rep.Enabled}
	for _, e := range rep.Entities {
		if e.CapBytes > 0 && e.Pct > s.WorstPct {
			s.WorstPct, s.WorstName = e.Pct, e.Name
		}
		if e.Level > 0 {
			s.Alerts++
		}
		if e.Enforced != "" {
			s.Enforced++
		}
	}
	return s
}
