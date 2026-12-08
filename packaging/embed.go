// Package packaging embeds Linux system integration assets (udev, systemd, PolicyKit).
package packaging

import _ "embed"

var (
	//go:embed linux/99-tetherx.rules
	UdevRules []byte

	//go:embed linux/tetherx.service
	SystemdService []byte

	//go:embed linux/49-tetherx.rules
	PolkitRules []byte

	//go:embed linux/tetherx-user.service
	UserSystemdService []byte

	//go:embed linux/tetherx.svg
	SVGIcon []byte
)
