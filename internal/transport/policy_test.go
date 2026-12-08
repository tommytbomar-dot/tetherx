package transport

import (
	"testing"

	"github.com/tetherx/tetherx/internal/config"
)

func TestTransportPolicyNeverTriggersAOAWithoutOptIn(t *testing.T) {
	cfg := config.Default() // Preferred="auto", AOAAutoSwitch=false
	dev := ProbedDevice{Serial: "TETHERX-TEST01", ADBState: "unauthorized", USBVid: 0x18d1}
	if got := SelectAction(cfg, dev); got != ActionPromptAOAOptIn {
		t.Fatalf("must protect MTP and never start AOA without opt-in, got %v", got)
	}
	cfg.Transport.AOAAutoSwitch = true
	if got := SelectAction(cfg, dev); got != ActionStartAOA {
		t.Fatalf("expected ActionStartAOA when opted in, got %v", got)
	}
}

func TestTransportPolicySelectActionMatrix(t *testing.T) {
	tests := []struct {
		name string
		cfg  func() config.Config
		dev  ProbedDevice
		want Action
	}{
		{
			name: "auto default with authorized adb uses adb",
			cfg:  config.Default,
			dev:  ProbedDevice{Serial: "SER1", ADBState: "device", USBVid: 0x18d1, USBPid: 0x4ee7},
			want: ActionUseADB,
		},
		{
			name: "auto with aoa opt-in still prefers authorized adb",
			cfg: func() config.Config {
				c := config.Default()
				c.Transport.AOAAutoSwitch = true
				return c
			},
			dev:  ProbedDevice{Serial: "SER1", ADBState: "device", USBVid: 0x18d1, USBPid: 0x4ee7},
			want: ActionUseADB,
		},
		{
			name: "auto without opt-in and no adb protects mtp",
			cfg:  config.Default,
			dev:  ProbedDevice{Serial: "SER1", ADBState: "", USBVid: 0x18d1, USBPid: 0x4ee1},
			want: ActionPromptAOAOptIn,
		},
		{
			name: "auto without opt-in does not claim existing aoa pid 0x2d00 (coexists with other AOA hosts)",
			cfg:  config.Default,
			dev:  ProbedDevice{Serial: "SER1", ADBState: "", USBVid: 0x18d1, USBPid: 0x2d00, AOAProtocol: 2},
			want: ActionPromptAOAOptIn,
		},
		{
			name: "auto without opt-in does not claim existing aoa pid 0x2d05 without adb",
			cfg:  config.Default,
			dev:  ProbedDevice{Serial: "SER1", ADBState: "offline", USBVid: 0x18d1, USBPid: 0x2d05, AOAProtocol: 2},
			want: ActionPromptAOAOptIn,
		},
		{
			name: "auto with opt-in connects if already in aoa pid 0x2d00",
			cfg: func() config.Config {
				c := config.Default()
				c.Transport.AOAAutoSwitch = true
				return c
			},
			dev:  ProbedDevice{Serial: "SER1", ADBState: "", USBVid: 0x18d1, USBPid: 0x2d00, AOAProtocol: 2},
			want: ActionStartAOA,
		},
		{
			name: "non-google vid with 0x2d00 pid is not aoa",
			cfg:  config.Default,
			dev:  ProbedDevice{Serial: "SER1", ADBState: "", USBVid: 0x04e8, USBPid: 0x2d00},
			want: ActionPromptAOAOptIn,
		},
		{
			name: "explicit adb preference waits when unauthorized",
			cfg: func() config.Config {
				c := config.Default()
				c.Transport.Preferred = "adb"
				c.Transport.AOAAutoSwitch = true
				return c
			},
			dev:  ProbedDevice{Serial: "SER1", ADBState: "unauthorized", USBVid: 0x18d1, USBPid: 0x4ee7},
			want: ActionWaitADBAuth,
		},
		{
			name: "explicit adb preference uses adb when authorized",
			cfg: func() config.Config {
				c := config.Default()
				c.Transport.Preferred = "adb"
				return c
			},
			dev:  ProbedDevice{Serial: "SER1", ADBState: "device"},
			want: ActionUseADB,
		},
		{
			name: "explicit aoa preference starts aoa even when adb is authorized",
			cfg: func() config.Config {
				c := config.Default()
				c.Transport.Preferred = "aoa"
				return c
			},
			dev:  ProbedDevice{Serial: "SER1", ADBState: "device", USBVid: 0x18d1, USBPid: 0x4ee7},
			want: ActionStartAOA,
		},
		{
			name: "per-device aoa transport override",
			cfg: func() config.Config {
				c := config.Default()
				c.Devices["SER1"] = config.DeviceConfig{Transport: "aoa"}
				return c
			},
			dev:  ProbedDevice{Serial: "SER1", ADBState: "device", USBVid: 0x18d1, USBPid: 0x4ee7},
			want: ActionStartAOA,
		},
		{
			name: "per-device aoa_auto_switch override",
			cfg: func() config.Config {
				c := config.Default()
				c.Devices["SER1"] = config.DeviceConfig{AOAAutoSwitch: true}
				return c
			},
			dev:  ProbedDevice{Serial: "SER1", ADBState: "unauthorized", USBVid: 0x18d1, USBPid: 0x4ee7},
			want: ActionStartAOA,
		},
		{
			name: "per-device adb override blocks global aoa",
			cfg: func() config.Config {
				c := config.Default()
				c.Transport.Preferred = "aoa"
				c.Transport.AOAAutoSwitch = true
				c.Devices["SER1"] = config.DeviceConfig{Transport: "adb"}
				return c
			},
			dev:  ProbedDevice{Serial: "SER1", ADBState: "unauthorized", USBVid: 0x18d1, USBPid: 0x4ee7},
			want: ActionWaitADBAuth,
		},
		{
			name: "per-device proxy-only entry inherits global aoa_auto_switch",
			cfg: func() config.Config {
				c := config.Default()
				c.Transport.AOAAutoSwitch = true
				c.Devices["SER1"] = config.DeviceConfig{DeviceProxyPort: 1081}
				return c
			},
			dev:  ProbedDevice{Serial: "SER1", ADBState: "unauthorized", USBVid: 0x18d1, USBPid: 0x4ee7},
			want: ActionStartAOA,
		},
		{
			name: "empty preferred treated as auto",
			cfg: func() config.Config {
				c := config.Default()
				c.Transport.Preferred = ""
				return c
			},
			dev:  ProbedDevice{Serial: "SER1", ADBState: "unauthorized", USBVid: 0x18d1, USBPid: 0x4ee7},
			want: ActionPromptAOAOptIn,
		},
		{
			name: "auto uses wireless when no USB ADB/AOA is available",
			cfg: func() config.Config {
				return config.Default()
			},
			dev:  ProbedDevice{Serial: "SER1", WirelessReachable: true},
			want: ActionUseWireless,
		},
		{
			name: "auto keeps USB ADB priority over wireless",
			cfg: func() config.Config {
				return config.Default()
			},
			dev:  ProbedDevice{Serial: "SER1", ADBState: "device", WirelessReachable: true},
			want: ActionUseADB,
		},
		{
			name: "explicit wifi preference chooses wireless even if ADB is ready",
			cfg: func() config.Config {
				c := config.Default()
				c.Transport.Preferred = "wifi"
				return c
			},
			dev:  ProbedDevice{Serial: "SER1", ADBState: "device", WirelessReachable: true},
			want: ActionUseWireless,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := SelectAction(tc.cfg(), tc.dev); got != tc.want {
				t.Fatalf("SelectAction() = %v, want %v", got, tc.want)
			}
		})
	}
}
