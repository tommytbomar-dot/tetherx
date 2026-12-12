package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tetherx/tetherx/internal/control"
)

// cmdFailover: tetherx failover on|off|status|test [--json]
func cmdFailover(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("failover", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cf := addClientFlags(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlexibleFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	action := "status"
	if len(pos) > 0 {
		action = strings.ToLower(pos[0])
	}
	var body any
	method := http.MethodPost
	switch action {
	case "on", "off":
		body = map[string]bool{"enabled": action == "on"}
	case "test":
		body = map[string]string{"action": "test"}
	case "status":
		method = http.MethodGet
	default:
		return fmt.Errorf("usage: tetherx failover [on|off|status|test] [--json]")
	}
	client, err := cf.connect(ctx)
	if err != nil {
		return err
	}
	defer client.close()
	var resp control.FailoverResponse
	if err := client.doJSON(ctx, method, "/api/failover", body, &resp); err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(resp)
	}
	printFailover(stdout, resp, action == "test")
	return nil
}

func printFailover(w io.Writer, resp control.FailoverResponse, test bool) {
	st := resp.Status
	if st == nil {
		fmt.Fprintln(w, "Failover: not available in this daemon")
		return
	}
	onoff := "OFF"
	if st.Enabled {
		onoff = "ON"
	}
	fmt.Fprintf(w, "Backup internet (failover): %s  state=%s", onoff, st.State)
	if !st.Since.IsZero() {
		fmt.Fprintf(w, " for %s", time.Since(st.Since).Round(time.Second))
	}
	fmt.Fprintln(w)
	if st.Backend != "" {
		via := st.Backend
		if st.Iface != "" {
			via += " on " + st.Iface
		}
		fmt.Fprintf(w, "  Using:      %s\n", via)
	}
	if st.Kept != "" {
		fmt.Fprintf(w, "  Kept up:    %s (TetherX runs over that phone's USB; its USB mode is restored once it no longer does)\n", st.Kept)
	}
	if len(st.Order) > 0 {
		fmt.Fprintf(w, "  Order:      %s\n", strings.Join(st.Order, " → "))
	}
	if st.LastError != "" {
		fmt.Fprintf(w, "  Last error: %s\n", st.LastError)
	}
	if !st.NextTry.IsZero() {
		fmt.Fprintf(w, "  Next try:   in %s\n", time.Until(st.NextTry).Round(time.Second))
	}
	if st.Failovers > 0 {
		fmt.Fprintf(w, "  Failovers:  %d (flaps in last 10 min: %d)\n", st.Failovers, st.Flaps)
	}
	if !test {
		return
	}
	fmt.Fprintln(w, "\nDry-run plan (nothing was changed):")
	if len(resp.Plan) == 0 {
		fmt.Fprintln(w, "  no backups configured ([failover] order)")
	}
	for i, p := range resp.Plan {
		mark := "usable"
		if !p.Usable {
			mark = "SKIP: " + p.Error
		}
		fmt.Fprintf(w, "  %d. %s — %s\n", i+1, p.Backend, mark)
		for _, s := range p.Steps {
			fmt.Fprintf(w, "       - %s\n", s)
		}
	}
}
