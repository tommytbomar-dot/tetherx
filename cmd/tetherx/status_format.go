package main

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/tetherx/tetherx/internal/control"
	"github.com/tetherx/tetherx/internal/health"
	"github.com/tetherx/tetherx/internal/session"
)

// statusView is the part of /api/status the CLI renders. It is decoded from the
// raw JSON (not control.TelemetryFrame) so optional objects other components add
// ("power", "hold_down", "bond_mode") are shown when present and ignored when not.
type statusView struct {
	Primary    string                         `json:"primary"`
	Mode       string                         `json:"mode"`
	RxMbps     float64                        `json:"rx_mbps"`
	TxMbps     float64                        `json:"tx_mbps"`
	RTTMs      float64                        `json:"rtt_ms"`
	TUN        control.TUNInfo                `json:"tun"`
	Proxy      control.ProxyInfo              `json:"proxy"`
	Sessions   []session.Snapshot             `json:"sessions"`
	Bonding    bool                           `json:"bonding"`
	BondShare  map[string]float64             `json:"bond_share"`
	BondHealth map[string]session.PhoneHealth `json:"bond_health"`
	PhoneRates map[string]control.PhoneRate   `json:"phone_rates"`
	Warnings   []health.Warning               `json:"warnings"`
	Version    string                         `json:"version"`
	Power      json.RawMessage                `json:"power"`
	HoldDown   json.RawMessage                `json:"hold_down"`
	BondMode   json.RawMessage                `json:"bond_mode"`
}

// needsRateResample reports whether a connected phone has no fresh rate yet on a
// daemon that reports per-phone rates (it advertises "version").
func needsRateResample(raw []byte) bool {
	var v statusView
	if json.Unmarshal(raw, &v) != nil || v.Version == "" {
		return false
	}
	for _, s := range v.Sessions {
		if _, ok := v.PhoneRates[s.Serial]; s.Connected && !ok {
			return true
		}
	}
	return false
}

func formatStatus(w io.Writer, raw []byte, via string) error {
	var v statusView
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("decode daemon status: %w", err)
	}
	line := func(label, format string, a ...any) {
		fmt.Fprintf(w, "%-10s %s\n", label+":", fmt.Sprintf(format, a...))
	}
	daemon := "via " + via
	if v.Version != "" {
		daemon = v.Version + " " + daemon
	}
	line("Daemon", "%s", daemon)

	primary := "-"
	for _, s := range v.Sessions {
		if s.Serial == v.Primary {
			primary = fmt.Sprintf("%s (%s)", valueOrDash(s.DeviceName), s.Serial)
		}
	}
	if primary == "-" && v.Primary != "" {
		primary = v.Primary
	}
	line("Primary", "%s", primary)
	line("Mode", "%s", valueOrDash(v.Mode))
	line("Traffic", "rx %.2f Mbps  tx %.2f Mbps  rtt %.1f ms", v.RxMbps, v.TxMbps, v.RTTMs)
	bond := "off (new connections use the primary phone)"
	if v.Bonding {
		bond = "on (new connections spread across connected phones)"
	}
	switch m := describeOptional(v.BondMode); m {
	case "":
	case "auto":
		bond = "auto (primary phone; new sites spill to other phones only when it is saturated or unhealthy)"
	case "spread":
		bond = "spread (new connections spread across connected phones)"
	default:
		bond += ", mode " + m
	}
	line("Bonding", "%s", bond)
	tun := "off"
	if v.TUN.Available {
		tun = valueOrDash(v.TUN.Name)
	}
	if v.TUN.Reason != "" {
		tun += " (" + v.TUN.Reason + ")"
	}
	line("Routing", "TUN %s, SOCKS5 %s, HTTP %s", tun, valueOrDash(v.Proxy.Socks5Addr), valueOrDash(v.Proxy.HTTPAddr))
	if v.Proxy.WebUIAddr != "" {
		line("Web UI", "http://%s", v.Proxy.WebUIAddr)
	}
	if p := describeOptional(v.Power); p != "" {
		line("Power", "%s", p)
	}
	if h := describeOptional(v.HoldDown); h != "" {
		line("Hold-down", "%s", h)
	}

	fmt.Fprintln(w)
	if len(v.Sessions) == 0 {
		fmt.Fprintln(w, "No phones connected.")
	} else {
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  PHONE\tSERIAL\tLINK\tSTATE\tRTT\tRX/TX MBPS\tHEALTH\tSHARE")
		for _, s := range v.Sessions {
			mark := " "
			if s.Serial == v.Primary {
				mark = "*"
			}
			state := "up"
			if !s.Connected {
				state = "down"
			}
			rate := "-"
			if r, ok := v.PhoneRates[s.Serial]; ok {
				rate = fmt.Sprintf("%.1f/%.1f", r.RxMbps, r.TxMbps)
			}
			hl := "-"
			if h, ok := v.BondHealth[s.Serial]; ok {
				hl = fmt.Sprintf("%.0f%%", h.Health*100)
				if h.Drops > 0 {
					hl += fmt.Sprintf(" (%d drops/10m)", h.Drops)
				}
			}
			share := "-"
			if sh, ok := v.BondShare[s.Serial]; ok && v.Bonding {
				share = fmt.Sprintf("%.0f%%", sh*100)
			}
			rtt := "-"
			if s.Connected {
				rtt = fmt.Sprintf("%.0f ms", s.RTTMs)
			}
			fmt.Fprintf(tw, "%s %s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", mark, valueOrDash(s.DeviceName), s.Serial,
				strings.ToUpper(string(s.Transport)), state, rtt, rate, hl, share)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		fmt.Fprintln(w, "  (* = primary)")
	}

	fmt.Fprintln(w)
	if len(v.Warnings) == 0 {
		fmt.Fprintln(w, "Warnings: none")
		return nil
	}
	fmt.Fprintf(w, "Warnings (%d):\n", len(v.Warnings))
	for _, wn := range v.Warnings {
		msg := wn.Title
		if wn.Detail != "" {
			msg += " - " + wn.Detail
		}
		fmt.Fprintf(w, "  %-4s  %s\n", strings.ToUpper(string(wn.Level)), msg)
		if wn.Fix != "" {
			fmt.Fprintf(w, "        fix: %s\n", wn.Fix)
		}
	}
	return nil
}

// describeOptional renders an optional status value generically: strings/numbers
// as-is, booleans as on/off, objects as their fields (a few known ones worded).
func describeOptional(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var val any
	if json.Unmarshal(raw, &val) != nil || val == nil {
		return ""
	}
	obj, ok := val.(map[string]any)
	if !ok {
		return scalarText(val)
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	order := map[string]int{"active": 0, "mode": 1, "on_battery": 2, "battery_pct": 3, "seconds_left": 4, "inhibiting": 5}
	sort.Slice(keys, func(i, j int) bool {
		oi, iok := order[keys[i]]
		oj, jok := order[keys[j]]
		switch {
		case iok && jok:
			return oi < oj
		case iok != jok:
			return iok
		}
		return keys[i] < keys[j]
	})
	var parts []string
	for _, k := range keys {
		x := obj[k]
		b, isBool := x.(bool)
		switch {
		case k == "on_battery" && isBool:
			parts = append(parts, map[bool]string{true: "on battery", false: "on AC power"}[b])
		case k == "battery_pct":
			parts = append(parts, "battery "+scalarText(x)+"%")
		case k == "inhibiting" && isBool:
			if b {
				parts = append(parts, "inhibiting sleep")
			}
		case k == "active" && isBool:
			parts = append(parts, map[bool]string{true: "active", false: "inactive"}[b])
		case k == "seconds_left":
			parts = append(parts, scalarText(x)+"s left")
		case k == "mode":
			parts = append(parts, scalarText(x))
		default:
			if t := scalarText(x); t != "" {
				parts = append(parts, k+"="+t)
			}
		}
	}
	return strings.Join(parts, ", ")
}

func scalarText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "on"
		}
		return "off"
	case float64:
		return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.2f", x), "0"), ".")
	}
	b, _ := json.Marshal(v)
	return string(b)
}
