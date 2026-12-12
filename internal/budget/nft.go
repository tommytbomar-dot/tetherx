package budget

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"sort"
	"strings"
)

// TableName is the nftables table this package owns ("inet tetherx_budget").
// Nothing else is ever touched: rules are rebuilt by recreating this table, and
// it is deleted on disable/exit.
const (
	TableFamily = "inet"
	TableName   = "tetherx_budget"
	// ChainPriority runs before NetworkManager's and UFW's filter-priority
	// forward chains (0), so counters see every forwarded packet; the chain's
	// policy is accept and it holds verdicts only for enforced clients.
	ChainPriority = -150
)

// Runner executes nft. Tests swap in a fake.
type Runner interface {
	Run(ctx context.Context, stdin string, args ...string) ([]byte, error)
}

// ExecRunner runs the real nft binary (needs CAP_NET_ADMIN).
type ExecRunner struct{ Path string }

func (r ExecRunner) Run(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	bin := r.Path
	if bin == "" {
		bin = "nft"
		for _, p := range []string{"/usr/sbin/nft", "/sbin/nft", "/usr/bin/nft"} {
			if _, err := os.Stat(p); err == nil {
				bin = p
				break
			}
		}
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.Bytes(), fmt.Errorf("nft %s: %s", strings.Join(args, " "), msg)
	}
	return out.Bytes(), nil
}

// Enforcement is a verdict applied to one client IP while it is over budget.
type Enforcement struct {
	Pause        bool
	ThrottleKbit int
}

func (e Enforcement) String() string {
	switch {
	case e.Pause:
		return "paused"
	case e.ThrottleKbit > 0:
		return fmt.Sprintf("throttled %d kbit/s", e.ThrottleKbit)
	}
	return ""
}

// RuleSpec describes the table to install.
type RuleSpec struct {
	TunIface     string
	HotspotIface string
	IPs          []netip.Addr // IPv4 clients to count
	Enforce      map[netip.Addr]Enforcement
}

func ipToken(ip netip.Addr) string {
	return strings.NewReplacer(".", "_", ":", "_").Replace(ip.String())
}

// CounterNames returns the named counters for a client IP (upload, download).
func CounterNames(ip netip.Addr) (string, string) {
	t := ipToken(ip)
	return "up_" + t, "dn_" + t
}

// BuildScript renders an atomic `nft -f -` script that (re)creates the table.
// Enforcement rules come first so paused/policed upload is not counted; the
// counters then see what was actually forwarded.
func BuildScript(spec RuleSpec) string {
	tun := spec.TunIface
	if tun == "" {
		tun = "tetherx0"
	}
	ips := append([]netip.Addr(nil), spec.IPs...)
	sort.Slice(ips, func(i, j int) bool { return ips[i].Less(ips[j]) })
	upMatch := func(ip netip.Addr) string {
		m := fmt.Sprintf("ip saddr %s", ip)
		if spec.HotspotIface != "" {
			m += fmt.Sprintf(" iifname %q", spec.HotspotIface)
		}
		return m + fmt.Sprintf(" oifname %q", tun)
	}
	dnMatch := func(ip netip.Addr) string {
		m := fmt.Sprintf("ip daddr %s iifname %q", ip, tun)
		if spec.HotspotIface != "" {
			m += fmt.Sprintf(" oifname %q", spec.HotspotIface)
		}
		return m
	}
	var b strings.Builder
	fmt.Fprintf(&b, "table %s %s {}\n", TableFamily, TableName)
	fmt.Fprintf(&b, "delete table %s %s\n", TableFamily, TableName)
	fmt.Fprintf(&b, "table %s %s {\n", TableFamily, TableName)
	for _, ip := range ips {
		if !ip.Is4() {
			continue
		}
		up, dn := CounterNames(ip)
		fmt.Fprintf(&b, "\tcounter %s {}\n\tcounter %s {}\n", up, dn)
	}
	fmt.Fprintf(&b, "\tchain forward_budget {\n\t\ttype filter hook forward priority %d; policy accept;\n", ChainPriority)
	enfIPs := make([]netip.Addr, 0, len(spec.Enforce))
	for ip := range spec.Enforce {
		enfIPs = append(enfIPs, ip)
	}
	sort.Slice(enfIPs, func(i, j int) bool { return enfIPs[i].Less(enfIPs[j]) })
	for _, ip := range enfIPs {
		if !ip.Is4() {
			continue
		}
		e := spec.Enforce[ip]
		switch {
		case e.Pause:
			fmt.Fprintf(&b, "\t\t%s drop comment \"budget pause\"\n", upMatch(ip))
			fmt.Fprintf(&b, "\t\t%s drop comment \"budget pause\"\n", dnMatch(ip))
		case e.ThrottleKbit > 0:
			kbytes := e.ThrottleKbit / 8
			if kbytes < 1 {
				kbytes = 1
			}
			fmt.Fprintf(&b, "\t\t%s limit rate over %d kbytes/second drop comment \"budget throttle\"\n", upMatch(ip), kbytes)
			fmt.Fprintf(&b, "\t\t%s limit rate over %d kbytes/second drop comment \"budget throttle\"\n", dnMatch(ip), kbytes)
		}
	}
	for _, ip := range ips {
		if !ip.Is4() {
			continue
		}
		up, dn := CounterNames(ip)
		fmt.Fprintf(&b, "\t\t%s counter name %s\n", upMatch(ip), up)
		fmt.Fprintf(&b, "\t\t%s counter name %s\n", dnMatch(ip), dn)
	}
	b.WriteString("\t}\n}\n")
	return b.String()
}

// DeleteScript removes the table (and with it every counter and verdict).
func DeleteScript() string {
	return fmt.Sprintf("table %s %s {}\ndelete table %s %s\n", TableFamily, TableName, TableFamily, TableName)
}

// ListCountersArgs is the nft command that reads the counters as JSON.
func ListCountersArgs() []string {
	return []string{"-j", "list", "counters", "table", TableFamily, TableName}
}

// ParseCounters reads `nft -j list counters ...` output into name -> bytes,
// keeping only counters of our table.
func ParseCounters(data []byte) (map[string]uint64, error) {
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse nft json: %w", err)
	}
	out := map[string]uint64{}
	for _, item := range doc.Nftables {
		raw, ok := item["counter"]
		if !ok {
			continue
		}
		var c struct {
			Family string `json:"family"`
			Table  string `json:"table"`
			Name   string `json:"name"`
			Bytes  uint64 `json:"bytes"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, fmt.Errorf("parse nft counter: %w", err)
		}
		if c.Table != TableName || (c.Family != "" && c.Family != TableFamily) {
			continue
		}
		out[c.Name] = c.Bytes
	}
	return out, nil
}

// Neighbor is one IPv4 neighbor-table entry.
type Neighbor struct {
	IP     netip.Addr
	MAC    string
	Device string
}

// ParseARP parses /proc/net/arp, skipping incomplete entries.
func ParseARP(r io.Reader) []Neighbor {
	var out []Neighbor
	sc := bufio.NewScanner(r)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 6 {
			continue
		}
		ip, err := netip.ParseAddr(f[0])
		if err != nil {
			continue
		}
		mac := strings.ToLower(f[3])
		if f[2] == "0x0" || mac == "00:00:00:00:00:00" {
			continue
		}
		out = append(out, Neighbor{IP: ip, MAC: mac, Device: f[5]})
	}
	return out
}

// ReadProcARP reads the kernel IPv4 neighbor table (world-readable).
func ReadProcARP() ([]Neighbor, error) {
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseARP(f), nil
}
