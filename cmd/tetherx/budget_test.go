package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/tetherx/tetherx/internal/budget"
	"github.com/tetherx/tetherx/internal/config"
	"github.com/tetherx/tetherx/internal/netstack"
	"github.com/tetherx/tetherx/internal/session"
)

type noopNft struct{}

func (noopNft) Run(context.Context, string, ...string) ([]byte, error) { return nil, nil }

// Budget changes saved through the generic config endpoint must reach the
// running tracker, not only those posted to /api/budget.
func TestSaveConfigUpdatesBudgetTracker(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	leases, err := config.NewLeaseStore(filepath.Join(dir, "leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	paths := config.Paths{StateDir: dir, ConfigFile: filepath.Join(dir, "config.toml")}
	d := newDaemonRuntime(cfg, paths, session.NewManager(leases), nil, nil, nil, nil, netstack.Config{}, "")
	d.budgetTracker = budget.New(budget.Options{Config: cfg.Budget, Runner: noopNft{}})

	next := cfg
	next.Budget.LaptopCapGB = 7
	next.Budget.Clients = []config.ClientBudget{{Name: "TV", IP: "10.42.0.178", CapGB: 5, Action: "pause"}}
	if err := d.saveConfig(next); err != nil {
		t.Fatal(err)
	}
	got := d.budgetTracker.Config()
	if got.LaptopCapGB != 7 || len(got.Clients) != 1 || got.Clients[0].Action != "pause" {
		t.Fatalf("tracker config = %+v", got)
	}
}
