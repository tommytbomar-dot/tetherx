package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
)

func stubGateway(t *testing.T, nmOut map[string]string, ipForward string) *[][]string {
	t.Helper()
	ran := &[][]string{}
	oldExec, oldOut, oldRead, oldRoot := gatewayExec, gatewayOutput, gatewayReadFile, gatewayIsRoot
	t.Cleanup(func() { gatewayExec, gatewayOutput, gatewayReadFile, gatewayIsRoot = oldExec, oldOut, oldRead, oldRoot })
	gatewayExec = func(_ context.Context, argv []string, _, _ io.Writer) error {
		*ran = append(*ran, argv)
		return nil
	}
	gatewayOutput = func(_ context.Context, argv []string) (string, error) {
		return nmOut[strings.Join(argv, " ")], nil
	}
	gatewayReadFile = func(p string) ([]byte, error) {
		if p == "/proc/sys/net/ipv4/ip_forward" {
			return []byte(ipForward), nil
		}
		if strings.HasSuffix(p, "/forwarding") && ipForward == "per-iface" {
			return []byte("1\n"), nil
		}
		return nil, os.ErrNotExist
	}
	gatewayIsRoot = func() bool { return false }
	return ran
}

var gwNM = map[string]string{
	"nmcli -t -f NAME connection show":                 "Hotspot\nlo\n",
	"nmcli -t -f DEVICE,TYPE device":                   "wlp0s20f3:wifi\ntetherx0:tun\n",
	"nmcli -t -f NAME,DEVICE connection show --active": "Hotspot:wlp0s20f3\n",
	"nmcli -t -f NAME connection show --active":        "Hotspot\n",
}

func TestGatewayOnExistingConnectionForwardingAlreadyOn(t *testing.T) {
	ran := stubGateway(t, gwNM, "1\n")
	var out bytes.Buffer
	if err := run(context.Background(), []string{"gateway", "on"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	for _, argv := range *ran {
		if strings.Join(argv, " ") == "nmcli connection up Hotspot" {
			t.Fatal("must not restart a hotspot that is already up")
		}
	}
	for _, argv := range *ran {
		j := strings.Join(argv, " ")
		if strings.Contains(j, "connection add") || strings.Contains(j, "sysctl") {
			t.Fatalf("unexpected step %q", j)
		}
		if strings.Contains(j, "tetherx") && strings.Contains(j, "daemon") {
			t.Fatalf("gateway must never touch the daemon: %q", j)
		}
	}
}

func TestGatewayOnCreatesConnectionAndEnablesForwarding(t *testing.T) {
	nm := map[string]string{"nmcli -t -f DEVICE,TYPE device": "wlan0:wifi\n"}
	ran := stubGateway(t, nm, "0\n")
	var out bytes.Buffer
	err := run(context.Background(), []string{"gateway", "on", "--password", "short"}, &out, &out)
	if err == nil {
		t.Fatal("expected error for short password")
	}
	if err := run(context.Background(), []string{"gateway", "on", "--password", "longenough1", "--ssid", "Den TV"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	all := ""
	for _, argv := range *ran {
		all += strings.Join(argv, " ") + "\n"
	}
	for _, want := range []string{"connection add type wifi ifname wlan0", "ssid Den TV", "802-11-wireless.band bg", "ipv4.method shared", "sudo sysctl -w net.ipv4.ip_forward=1", "nmcli connection up Hotspot"} {
		if !strings.Contains(all, want) {
			t.Fatalf("missing %q in:\n%s", want, all)
		}
	}
}

func TestGatewayDryRunRunsNothing(t *testing.T) {
	ran := stubGateway(t, gwNM, "0")
	var out bytes.Buffer
	if err := run(context.Background(), []string{"gateway", "on", "--dry-run"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if len(*ran) != 0 {
		t.Fatalf("dry run executed %v", *ran)
	}
	if !strings.Contains(out.String(), "sudo sysctl -w net.ipv4.ip_forward=1") {
		t.Fatalf("dry run output missing commands:\n%s", out.String())
	}
}

func TestGatewayOffOnlyStopsHotspot(t *testing.T) {
	ran := stubGateway(t, gwNM, "1")
	var out bytes.Buffer
	if err := run(context.Background(), []string{"gateway", "off"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if len(*ran) != 1 || strings.Join((*ran)[0], " ") != "nmcli connection down Hotspot" {
		t.Fatalf("off ran %v", *ran)
	}
}

func TestGatewayStatus(t *testing.T) {
	stubGateway(t, gwNM, "1")
	var out bytes.Buffer
	if err := run(context.Background(), []string{"gateway", "status"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if !strings.Contains(s, "Shared Wi-Fi:   on (wlp0s20f3)") || !strings.Contains(s, "IP forwarding:  on") {
		t.Fatalf("status:\n%s", s)
	}
}

func TestGatewayPerInterfaceForwardingCountsAsOn(t *testing.T) {
	ran := stubGateway(t, gwNM, "per-iface")
	var out bytes.Buffer
	if err := run(context.Background(), []string{"gateway", "on"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	for _, argv := range *ran {
		if strings.Contains(strings.Join(argv, " "), "sysctl") {
			t.Fatalf("should not touch sysctl when per-interface forwarding is on: %v", argv)
		}
	}
}
