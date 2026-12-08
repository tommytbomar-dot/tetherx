package transport

import (
	"strings"

	"github.com/tetherx/tetherx/internal/config"
)

const (
	// GoogleUSBVendorID is Google's USB Vendor ID used for Android Open Accessory enumeration.
	GoogleUSBVendorID uint16 = 0x18D1
	// AOAPIDMin is the lowest Google USB Product ID indicating an AOA-enumerated device.
	AOAPIDMin uint16 = 0x2D00
	// AOAPIDMax is the highest Google USB Product ID indicating an AOA-enumerated device.
	AOAPIDMax uint16 = 0x2D05
)

// ProbedDevice summarizes the observed ADB, USB, and wireless state for a single Android device.
type ProbedDevice struct {
	Serial            string
	ADBState          string
	USBVid            uint16
	USBPid            uint16
	AOAProtocol       uint16
	WirelessReachable bool
}

// Action represents the transport decision returned by SelectAction.
type Action string

const (
	// ActionUseADB instructs the daemon to connect over the ADB smart-socket transport.
	ActionUseADB Action = "use_adb"
	// ActionWaitADBAuth instructs the daemon to wait for USB debugging authorization without touching MTP.
	ActionWaitADBAuth Action = "wait_adb_auth"
	// ActionStartAOA instructs the daemon to open or switch the device into USB AOA mode.
	ActionStartAOA Action = "start_aoa"
	// ActionPromptAOAOptIn indicates AOA could be used, but auto-switching is disabled to protect MTP.
	ActionPromptAOAOptIn Action = "prompt_aoa_opt_in"
	// ActionUseWireless instructs the daemon to connect over the TLS 1.3 wireless transport.
	ActionUseWireless Action = "use_wireless"
)

// IsAOAEnumerated reports whether vid/pid match an active Android Open Accessory interface.
func IsAOAEnumerated(vid, pid uint16) bool {
	return vid == GoogleUSBVendorID && pid >= AOAPIDMin && pid <= AOAPIDMax
}

// SelectAction picks the safe USB transport action for dev according to cfg.
// Per-device overrides in cfg.Devices[dev.Serial] take precedence over cfg.Transport.
// Under "auto", AOA mode switching is never triggered unless AOAAutoSwitch is enabled
// or the device is already enumerated in AOA PID 0x2D00..0x2D05.
func SelectAction(cfg config.Config, dev ProbedDevice) Action {
	pref := cfg.Transport.Preferred
	autoSwitch := cfg.Transport.AOAAutoSwitch

	if devCfg, ok := cfg.Devices[dev.Serial]; ok {
		if devCfg.Transport != "" {
			pref = devCfg.Transport
		}
		if devCfg.AOAAutoSwitch {
			autoSwitch = true
		}
	}

	pref = strings.ToLower(strings.TrimSpace(pref))
	if pref == "" {
		pref = "auto"
	}

	adbAuthorized := strings.EqualFold(strings.TrimSpace(dev.ADBState), "device")

	if pref == "wifi" {
		if dev.WirelessReachable {
			return ActionUseWireless
		}
		return ActionWaitADBAuth
	}

	if adbAuthorized && pref != "aoa" {
		return ActionUseADB
	}

	switch pref {
	case "adb":
		return ActionWaitADBAuth
	case "aoa":
		return ActionStartAOA
	default:
		if !adbAuthorized && !IsAOAEnumerated(dev.USBVid, dev.USBPid) && dev.WirelessReachable {
			return ActionUseWireless
		}
		if autoSwitch {
			return ActionStartAOA
		}
		return ActionPromptAOAOptIn
	}
}
