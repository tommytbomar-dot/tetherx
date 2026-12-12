package config

import (
	"fmt"
	"strings"
)

// FailoverConfig is the [failover] section: a backup uplink used only when
// TetherX has had no phone session for the whole gateway hold-down.
type FailoverConfig struct {
	// Enabled turns automatic failover on. Off by default.
	Enabled bool `toml:"enabled"`
	// Order lists backups to try: "usb-tether" (phone's native USB tethering via
	// adb), "existing" (a non-TetherX default route NetworkManager already has),
	// "nm:<connection name>" (activate that NM profile; a Wi-Fi profile must be
	// on the LaptopTV access point's channel).
	Order []string `toml:"order,omitempty"`
	// ProbeURL must answer HTTP 204 (generate_204) or 2xx over the backup.
	ProbeURL string `toml:"probe_url,omitempty"`
	// RecoverSeconds: TetherX healthy this long before switching back (0 = 15).
	RecoverSeconds int `toml:"recover_seconds,omitempty"`
	// USBSerial picks the phone for usb-tether ("" = first adb device).
	USBSerial string `toml:"usb_serial,omitempty"`
	// USBFunction is "rndis" (default) or "ncm".
	USBFunction string `toml:"usb_function,omitempty"`
	// NMAllowChannelChange lets an nm:<wifi> backup join a network on another
	// channel than the access point — this moves or drops the TV's Wi-Fi.
	NMAllowChannelChange bool `toml:"nm_allow_channel_change,omitempty"`
}

// DefaultFailoverOrder is used when order is empty.
var DefaultFailoverOrder = []string{"usb-tether", "existing"}

// EffectiveOrder is Order, or the default.
func (f FailoverConfig) EffectiveOrder() []string {
	if len(f.Order) == 0 {
		return append([]string(nil), DefaultFailoverOrder...)
	}
	return f.Order
}

// Validate checks the [failover] section.
func (f FailoverConfig) Validate() error {
	for _, n := range f.Order {
		ok := n == "usb-tether" || n == "existing" || (strings.HasPrefix(n, "nm:") && strings.TrimSpace(n[3:]) != "")
		if !ok {
			return fmt.Errorf("invalid failover.order entry %q (want usb-tether, existing or nm:<connection>)", n)
		}
	}
	switch f.USBFunction {
	case "", "rndis", "ncm":
	default:
		return fmt.Errorf("invalid failover.usb_function %q (want rndis or ncm)", f.USBFunction)
	}
	if f.ProbeURL != "" && !strings.HasPrefix(f.ProbeURL, "http://") && !strings.HasPrefix(f.ProbeURL, "https://") {
		return fmt.Errorf("invalid failover.probe_url %q", f.ProbeURL)
	}
	if f.RecoverSeconds < 0 || f.RecoverSeconds > 3600 {
		return fmt.Errorf("invalid failover.recover_seconds %d (0..3600)", f.RecoverSeconds)
	}
	return nil
}
