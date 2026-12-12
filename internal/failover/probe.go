package failover

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// HTTPProber GETs a connectivity-check URL. generate_204 URLs must answer 204
// (a captive portal answers 200/302); other URLs any 2xx. When iface is set the
// socket is bound to it (SO_BINDTODEVICE on Linux) so the probe tests the
// backup itself, not whatever the default route is. Proxies are ignored.
type HTTPProber struct {
	URL     string
	Timeout time.Duration
}

func (p HTTPProber) Probe(ctx context.Context, iface string) error {
	url := p.URL
	if url == "" {
		url = DefaultProbeURL
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	dialer := &net.Dialer{Timeout: timeout, Control: bindControl(iface)}
	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:             nil,
			DialContext:       dialer.DialContext,
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "tetherx-failover")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return judge(url, resp.StatusCode)
}

func judge(url string, code int) error {
	if strings.Contains(url, "generate_204") {
		if code == http.StatusNoContent {
			return nil
		}
		return fmt.Errorf("probe got HTTP %d, want 204 (captive portal or blocked)", code)
	}
	if code >= 200 && code < 300 {
		return nil
	}
	return fmt.Errorf("probe got HTTP %d", code)
}

// ProcRoutes reads IPv4 default routes from /proc/net/route (no exec).
func ProcRoutes() ([]Route, error) {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseProcRoute(f)
}

func parseProcRoute(r io.Reader) ([]Route, error) {
	var out []Route
	sc := bufio.NewScanner(r)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 8 {
			continue
		}
		flags, _ := strconv.ParseUint(f[3], 16, 32)
		if f[1] != "00000000" || f[7] != "00000000" || flags&0x1 == 0 {
			continue
		}
		metric, _ := strconv.Atoi(f[6])
		out = append(out, Route{Iface: f[0], Metric: metric})
	}
	return out, sc.Err()
}

// ExecCmd runs host programs directly (no shell), with LC_ALL=C.
type ExecCmd struct{}

func (ExecCmd) Run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	return string(out), err
}
