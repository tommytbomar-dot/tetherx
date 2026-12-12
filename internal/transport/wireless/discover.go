package wireless

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DiscoverCandidateHosts collects likely phone IPv4 endpoints (hotspot gateways,
// active wireless ARP neighbors, and Wi-Fi Direct's 192.168.49.1), excluding tetherx0.
func DiscoverCandidateHosts(preferred string) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(host string) {
		h := strings.TrimSpace(host)
		if h == "" {
			return
		}
		if _, ok := seen[h]; ok {
			return
		}
		ip := net.ParseIP(h).To4()
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
			return
		}
		seen[h] = struct{}{}
		out = append(out, h)
	}

	add(preferred)

	if f, err := os.Open("/proc/net/route"); err == nil {
		for _, gw := range parseProcRouteGateways(f) {
			add(gw)
		}
		_ = f.Close()
	}

	if f, err := os.Open("/proc/net/arp"); err == nil {
		for _, nb := range parseProcARPNeighbors(f) {
			add(nb)
		}
		_ = f.Close()
	}

	for _, gw := range localWifiSubnetGateways() {
		add(gw)
	}

	if isLocalNonTunIPv4("192.168.49.1") {
		add("192.168.49.1")
	}
	return out
}

func localWifiSubnetGateways() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if !strings.HasPrefix(iface.Name, "wl") {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || !isRFC1918(ip4) {
				continue
			}
			ones, bits := ipNet.Mask.Size()
			if bits == 32 && ones >= 24 && ones <= 30 && ip4[3] != 1 {
				gw := net.IPv4(ip4[0], ip4[1], ip4[2], 1)
				out = append(out, gw.String())
			}
		}
	}
	return out
}

func parseProcRouteGateways(r io.Reader) []string {
	var out []string
	sc := bufio.NewScanner(r)
	first := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if first {
			first = false
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		iface, dstHex, gwHex := fields[0], fields[1], fields[2]
		if iface == "tetherx0" || dstHex != "00000000" || gwHex == "00000000" || len(gwHex) != 8 {
			continue
		}
		v, err := strconv.ParseUint(gwHex, 16, 32)
		if err != nil {
			continue
		}
		ip := net.IPv4(byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
		if !ip.IsLoopback() && !ip.IsUnspecified() {
			out = append(out, ip.String())
		}
	}
	return out
}

func parseProcARPNeighbors(r io.Reader) []string {
	var wifiFirst []string
	var others []string
	sc := bufio.NewScanner(r)
	first := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if first {
			first = false
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		ipStr, flags, dev := fields[0], fields[2], fields[5]
		if flags == "0x0" || dev == "tetherx0" {
			continue
		}
		ip := net.ParseIP(ipStr).To4()
		if ip == nil || !isRFC1918(ip) {
			continue
		}
		if strings.HasPrefix(dev, "wl") {
			wifiFirst = append(wifiFirst, ip.String())
		} else {
			others = append(others, ip.String())
		}
	}
	return append(wifiFirst, others...)
}

func isRFC1918(ip net.IP) bool {
	if len(ip) != 4 {
		return false
	}
	return ip[0] == 10 ||
		(ip[0] == 172 && ip[1] >= 16 && ip[1] <= 31) ||
		(ip[0] == 192 && ip[1] == 168)
}

// isLocalNonTunIPv4 checks whether host is a loopback address or resides within
// an active non-tetherx TUN local interface subnet so probes never leak into tetherx0.
func isLocalNonTunIPv4(host string) bool {
	ip := net.ParseIP(strings.TrimSpace(host)).To4()
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if strings.HasPrefix(iface.Name, "tetherx") {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP.To4() == nil {
				continue
			}
			if ipNet.Contains(ip) {
				return true
			}
		}
	}
	return false
}

// discoverHosts lists candidate phone hosts; tests replace it.
var discoverHosts = DiscoverCandidateHosts

// probeHost reports whether host:port accepts a TCP connection. When fp is set it must
// also finish a TLS handshake presenting that SPKI pin, so a different TetherX phone
// listening on the same port (two phones on one hotspot) does not count as this peer.
func probeHost(ctx context.Context, host string, port int, fp string) bool {
	if fp == "" {
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	}
	conn, _, err := dialPinnedTLS(ctx, host, port, fp)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// probeReachableHosts returns, in input order, every host that accepts a TCP
// connection on port within the probe window.
func probeReachableHosts(ctx context.Context, hosts []string, port int) []string {
	pCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	ok := make([]bool, len(hosts))
	var wg sync.WaitGroup
	for i, host := range hosts {
		h := strings.TrimSpace(host)
		if h == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok[i] = probeHost(pCtx, h, port, "")
		}()
	}
	wg.Wait()
	var out []string
	for i, host := range hosts {
		if ok[i] {
			out = append(out, strings.TrimSpace(host))
		}
	}
	return out
}

// probeFirstHost returns the first host that answers probeHost(fp) on port.
func probeFirstHost(ctx context.Context, hosts []string, port int, fp string) (string, bool) {
	if len(hosts) == 0 {
		return "", false
	}
	pCtx, cancel := context.WithTimeout(ctx, peerProbeTimeout)
	defer cancel()

	resultCh := make(chan string, 1)
	var wg sync.WaitGroup
	for _, host := range hosts {
		h := strings.TrimSpace(host)
		if h == "" {
			continue
		}
		wg.Add(1)
		go func(candidate string) {
			defer wg.Done()
			if !probeHost(pCtx, candidate, port, fp) {
				return
			}
			select {
			case resultCh <- candidate:
				cancel()
			default:
			}
		}(h)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case winner := <-resultCh:
		return winner, true
	case <-done:
		select {
		case winner := <-resultCh:
			return winner, true
		default:
			return "", false
		}
	case <-pCtx.Done():
		select {
		case winner := <-resultCh:
			return winner, true
		default:
			return "", false
		}
	}
}
