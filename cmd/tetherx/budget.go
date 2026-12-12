package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tetherx/tetherx/internal/budget"
	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/session"
)

const budgetSampleInterval = 10 * time.Second

// newBudgetTracker restores the data budget from the state dir (budget.json).
func newBudgetTracker(paths config.Paths, cfg config.Config, logf func(level, format string, args ...any)) *budget.Tracker {
	t := budget.New(budget.Options{
		StatePath: filepath.Join(paths.StateDir, "budget.json"),
		Config:    cfg.Budget,
		Logf:      logf,
	})
	if err := t.Load(); err != nil {
		logf("warn", "data budget: %v (starting fresh)", err)
	}
	return t
}

// startBudget samples phone byte counters (and, with count_clients, the
// nftables client counters) until ctx ends; Run then deletes its table.
func startBudget(ctx context.Context, wg *sync.WaitGroup, t *budget.Tracker, mgr *session.Manager) {
	if t == nil || mgr == nil {
		return
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		t.Run(ctx, budgetSampleInterval, func() []budget.PhoneSample {
			var out []budget.PhoneSample
			for _, sess := range mgr.All() {
				st := sess.Stats()
				out = append(out, budget.PhoneSample{Serial: st.Serial, Name: st.DeviceName, RxBytes: st.RxBytes, TxBytes: st.TxBytes})
			}
			return out
		})
	}()
}

func cmdData(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("data", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cf := addClientFlags(fs)
	asJSON := fs.Bool("json", false, "Print JSON")
	capGB := fs.Float64("cap", -1, "Monthly cap in GB (0 = track only)")
	resetDay := fs.Int("reset-day", -1, "Monthly reset day 1..31")
	name := fs.String("name", "", "Display name")
	mac := fs.String("mac", "", "Client MAC address")
	ip := fs.String("ip", "", "Client IPv4 address")
	action := fs.String("action", "", "Over-budget action: warn | pause | throttle")
	kbit := fs.Int("kbit", 0, "Throttle rate in kbit/s (action throttle)")
	laptopCap := fs.Float64("laptop-cap", -1, "Cap for this laptop's own traffic, GB")
	countClients := fs.String("count-clients", "", "on|off: count hotspot clients with nftables")
	pos, err := parseFlexibleFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	usage := errors.New(`usage:
  tetherx data [status] [--json]
  tetherx data set phone <serial> --cap GB [--reset-day N] [--name NAME]
  tetherx data set client <name> (--mac MAC | --ip IP) --cap GB [--action warn|pause|throttle --kbit N] [--reset-day N]
  tetherx data set default [--reset-day N] [--laptop-cap GB] [--count-clients on|off]
  tetherx data rm <phone SERIAL | client NAME>
  tetherx data reset [phone:SERIAL | client:MAC | laptop]`)
	action0 := "status"
	if len(pos) > 0 {
		action0 = strings.ToLower(pos[0])
	}
	client, err := cf.connect(ctx)
	if err != nil {
		return err
	}
	defer client.close()

	var rep budget.Report
	switch action0 {
	case "status":
		if err := client.doJSON(ctx, http.MethodGet, "/api/budget", nil, &rep); err != nil {
			return err
		}
	case "reset":
		key := ""
		if len(pos) > 1 {
			key = pos[1]
		}
		if err := client.doJSON(ctx, http.MethodPost, "/api/budget/reset", map[string]string{"key": key}, &rep); err != nil {
			return err
		}
	case "set", "rm":
		if err := client.doJSON(ctx, http.MethodGet, "/api/budget", nil, &rep); err != nil {
			return err
		}
		bc := rep.Config
		if len(pos) < 2 {
			return usage
		}
		kind := strings.ToLower(pos[1])
		target := ""
		if len(pos) > 2 {
			target = pos[2]
		}
		switch {
		case action0 == "rm" && kind == "phone" && target != "":
			delete(bc.Phones, target)
		case action0 == "rm" && kind == "client" && target != "":
			kept := bc.Clients[:0]
			for _, c := range bc.Clients {
				if !strings.EqualFold(c.Name, target) {
					kept = append(kept, c)
				}
			}
			bc.Clients = kept
		case kind == "phone" && target != "":
			if bc.Phones == nil {
				bc.Phones = map[string]config.PhoneBudget{}
			}
			p := bc.Phones[target]
			if *capGB >= 0 {
				p.CapGB = *capGB
			}
			if *resetDay >= 0 {
				p.ResetDay = *resetDay
			}
			if *name != "" {
				p.Name = *name
			}
			bc.Phones[target] = p
		case kind == "client" && target != "":
			idx := -1
			for i, c := range bc.Clients {
				if strings.EqualFold(c.Name, target) {
					idx = i
				}
			}
			if idx < 0 {
				bc.Clients = append(bc.Clients, config.ClientBudget{Name: target})
				idx = len(bc.Clients) - 1
			}
			c := &bc.Clients[idx]
			if *mac != "" {
				c.MAC = *mac
			}
			if *ip != "" {
				c.IP = *ip
			}
			if *capGB >= 0 {
				c.CapGB = *capGB
			}
			if *resetDay >= 0 {
				c.ResetDay = *resetDay
			}
			if *action != "" {
				c.Action = *action
			}
			if *kbit > 0 {
				c.ThrottleKbit = *kbit
			}
		case kind == "default":
			if *resetDay >= 0 {
				bc.ResetDay = *resetDay
			}
			if *laptopCap >= 0 {
				bc.LaptopCapGB = *laptopCap
			}
			switch strings.ToLower(*countClients) {
			case "on", "true", "1":
				bc.CountClients = true
			case "off", "false", "0":
				bc.CountClients = false
			}
		default:
			return usage
		}
		if err := client.doJSON(ctx, http.MethodPost, "/api/budget", bc, &rep); err != nil {
			return err
		}
	default:
		return usage
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	printBudget(stdout, rep)
	return nil
}

func printBudget(w io.Writer, rep budget.Report) {
	state := "on"
	if !rep.Enabled {
		state = "off"
	}
	clients := "off (set: tetherx data set default --count-clients on)"
	if rep.CountClients {
		clients = "on (" + rep.Table + ")"
		if !rep.TableActive {
			clients += ", table not installed"
		}
	}
	fmt.Fprintf(w, "Data budget: %s   hotspot client counting: %s\n", state, clients)
	if rep.NftError != "" {
		fmt.Fprintf(w, "  nft error: %s\n", rep.NftError)
	}
	for _, e := range rep.Entities {
		capS := "no cap"
		if e.CapBytes > 0 {
			capS = fmt.Sprintf("of %s (%3.0f%%)", budget.FormatBytes(e.CapBytes), e.Pct)
		}
		extra := ""
		if len(e.IPs) > 0 {
			extra += "  " + strings.Join(e.IPs, ",")
		}
		if e.Action != "" && e.Action != "warn" {
			extra += "  action=" + e.Action
		}
		if e.Enforced != "" {
			extra += "  [" + strings.ToUpper(e.Enforced) + "]"
		}
		fmt.Fprintf(w, "  %-7s %-22s %10s %-22s resets %s%s\n", e.Kind, e.Name, budget.FormatBytes(e.Bytes), capS, e.CycleEnd, extra)
	}
	var week uint64
	for i := len(rep.Days) - 1; i >= 0 && i >= len(rep.Days)-7; i-- {
		week += rep.Days[i].Total
	}
	if len(rep.Days) > 0 {
		fmt.Fprintf(w, "  today %s, last 7 days %s (all phones)\n", budget.FormatBytes(rep.Days[len(rep.Days)-1].Total), budget.FormatBytes(week))
	}
}
