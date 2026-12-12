package qos

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Names and handles Smooth mode owns. They are unique so other TetherX features
// (e.g. per-client data caps) can share the interfaces:
//
//   - root qdisc "7478:" ("tx" in ASCII) on the TUN (uploads) and on ifb-tx0 (downloads)
//   - IFB device "ifb-tx0"
//   - ingress filter on the TUN at pref 29816 (0x7478), handle 1
//
// The TUN ingress qdisc (ffff:) is shared: it is created if missing and removed on
// teardown only if Smooth mode created it.
const (
	IFBName     = "ifb-tx0"
	QdiscHandle = "7478:"
	FilterPref  = "29816"
)

// Runner runs an external command (tc, ip). It is the seam tests replace.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
}

// ExecRunner runs commands with os/exec, each bounded by a 5 s timeout.
type ExecRunner struct{}

// Run executes name args and returns combined output; a failure carries the output.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// Shaper installs CAKE on the TUN: egress (uploads) directly, and the TUN's ingress
// (downloads to the laptop and to hotspot clients, which are routed on from it)
// redirected through ifb-tx0. It is not safe for concurrent use.
type Shaper struct {
	R   Runner
	Dev string // TUN name, e.g. tetherx0
	// UploadOnly shapes only the TUN egress (uploads): no IFB, no ingress
	// redirect. Measured live: download lag stayed grade A unshaped, while
	// download shaping cut throughput from ~60 to ~2 Mbit/s on a busy link.
	UploadOnly bool

	installed      bool
	createdIngress bool
	down, up       int
}

// Installed reports whether shaping is in place.
func (s *Shaper) Installed() bool { return s.installed }

func kbit(n int) string { return strconv.Itoa(n) + "kbit" }

func (s *Shaper) run(ctx context.Context, name string, args ...string) error {
	_, err := s.R.Run(ctx, name, args...)
	return err
}

// Setup installs shaping at the given rates. It first clears any leftovers of a
// previous run (crash), so it is idempotent. On error everything is torn down.
func (s *Shaper) Setup(ctx context.Context, downKbit, upKbit int) error {
	if s.Dev == "" {
		return errors.New("no TUN interface")
	}
	s.teardown(ctx, false) // stale state from a crash; our names only
	if s.UploadOnly {
		if err := s.run(ctx, "tc", "qdisc", "replace", "dev", s.Dev, "root", "handle", QdiscHandle, "cake",
			"bandwidth", kbit(upKbit), "diffserv4", "dual-srchost", "nat", "rtt", "100ms"); err != nil {
			s.teardown(ctx, true)
			return err
		}
		s.installed, s.down, s.up = true, downKbit, upKbit
		return nil
	}
	steps := [][]string{
		{"ip", "link", "add", "name", IFBName, "type", "ifb"},
		{"ip", "link", "set", "dev", IFBName, "up"},
		// Downloads: per-host fairness by internal (pre-NAT) address, DSCP from the
		// carrier ignored, dropped packets counted (they already used the link).
		{"tc", "qdisc", "replace", "dev", IFBName, "root", "handle", QdiscHandle, "cake",
			"bandwidth", kbit(downKbit), "diffserv4", "dual-dsthost", "nat", "wash", "ingress", "rtt", "100ms"},
		// Uploads: per-host fairness by internal address; apps' DSCP (calls) honored.
		{"tc", "qdisc", "replace", "dev", s.Dev, "root", "handle", QdiscHandle, "cake",
			"bandwidth", kbit(upKbit), "diffserv4", "dual-srchost", "nat", "rtt", "100ms"},
	}
	for i, st := range steps {
		if err := s.run(ctx, st[0], st[1:]...); err != nil && !(i == 0 && isExists(err)) {
			s.teardown(ctx, true)
			return err
		}
	}
	if err := s.run(ctx, "tc", "qdisc", "add", "dev", s.Dev, "handle", "ffff:", "ingress"); err == nil {
		s.createdIngress = true
	} else if !isExists(err) {
		s.teardown(ctx, true)
		return err
	}
	if err := s.run(ctx, "tc", "filter", "replace", "dev", s.Dev, "parent", "ffff:", "protocol", "all",
		"pref", FilterPref, "handle", "1", "matchall", "action", "mirred", "egress", "redirect", "dev", IFBName); err != nil {
		s.teardown(ctx, true)
		return err
	}
	s.installed, s.down, s.up = true, downKbit, upKbit
	return nil
}

// SetRates changes the CAKE bandwidths in place (other CAKE options are kept).
func (s *Shaper) SetRates(ctx context.Context, downKbit, upKbit int) error {
	if !s.installed {
		return errors.New("shaper not installed")
	}
	if s.UploadOnly {
		s.down = downKbit
	}
	if downKbit != s.down {
		if err := s.run(ctx, "tc", "qdisc", "change", "dev", IFBName, "root", "handle", QdiscHandle, "cake", "bandwidth", kbit(downKbit)); err != nil {
			return err
		}
		s.down = downKbit
	}
	if upKbit != s.up {
		if err := s.run(ctx, "tc", "qdisc", "change", "dev", s.Dev, "root", "handle", QdiscHandle, "cake", "bandwidth", kbit(upKbit)); err != nil {
			return err
		}
		s.up = upKbit
	}
	return nil
}

// Teardown removes everything Smooth mode installed. "Already gone" is not an
// error; the first other error is returned after every step was tried.
func (s *Shaper) Teardown(ctx context.Context) error {
	return s.teardown(ctx, true)
}

func (s *Shaper) teardown(ctx context.Context, report bool) error {
	var first error
	try := func(name string, args ...string) {
		if err := s.run(ctx, name, args...); err != nil && !isGone(err) && first == nil {
			first = err
		}
	}
	if s.Dev != "" {
		try("tc", "filter", "del", "dev", s.Dev, "parent", "ffff:", "pref", FilterPref)
		if s.createdIngress {
			try("tc", "qdisc", "del", "dev", s.Dev, "handle", "ffff:", "ingress")
		}
		// The handle makes the kernel refuse to delete a root qdisc that is not ours.
		try("tc", "qdisc", "del", "dev", s.Dev, "root", "handle", QdiscHandle)
	}
	try("ip", "link", "del", "dev", IFBName)
	s.installed, s.createdIngress, s.down, s.up = false, false, 0, 0
	if !report {
		return nil
	}
	return first
}

func isExists(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "exists")
}

func isGone(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	for _, s := range []string{"no such file", "cannot find", "not find", "does not exist", "no such device",
		"invalid handle", "does not match", "cannot delete qdisc with handle of zero", "filter not found"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}
