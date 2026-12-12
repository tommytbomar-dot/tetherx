package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tetherx/tetherx/internal/envcheck"
)

// Keep package tests hermetic: the env doctor sees an empty host.
func init() {
	envCheckEnv = func() envcheck.Env {
		none := errors.New("not in tests")
		return envcheck.Env{
			ReadFile: func(string) ([]byte, error) { return nil, none },
			ReadDir:  func(string) ([]string, error) { return nil, none },
			Run:      func(context.Context, string, ...string) (string, error) { return "", none },
			UID:      1000,
		}
	}
}

func TestEnvDoctorChecksNeverFail(t *testing.T) {
	checks := envDoctorChecks(context.Background())
	if len(checks) != 6 {
		t.Fatalf("got %d env checks", len(checks))
	}
	for _, c := range checks {
		if c.Status != "ok" && c.Status != "warn" {
			t.Errorf("%s status %q must be ok/warn", c.Name, c.Status)
		}
	}
}

func TestDoctorJSON(t *testing.T) {
	var out, errb strings.Builder
	dir := t.TempDir()
	err := cmdDoctor(context.Background(), []string{"--json", "--runtime-dir", dir, "--state-dir", dir, "--config", dir + "/c.toml"}, &out, &errb)
	if err != nil {
		t.Fatalf("doctor --json: %v (%s)", err, errb.String())
	}
	if !strings.Contains(out.String(), `"name": "competitors"`) || !strings.Contains(out.String(), `"healthy": true`) {
		t.Errorf("json output: %s", out.String())
	}
}
