// Package transport defines shared USB transport abstractions for TetherX links and device watchers.
package transport

import (
	"context"
	"io"
)

// Kind identifies the physical or virtual transport carrying a device link.
type Kind string

const (
	// KindADB identifies a stream forwarded through the ADB smart-socket server.
	KindADB Kind = "adb"
	// KindAOA identifies a direct USB Android Open Accessory bulk-transfer link.
	KindAOA Kind = "aoa"
	// KindWireless identifies an encrypted TLS 1.3 TCP link over Wi-Fi Direct or LAN.
	KindWireless Kind = "wifi"
	// KindMock identifies an in-memory or test-only transport link.
	KindMock Kind = "mock"
)

// DeviceEvent describes an observed device state reported by a transport watcher.
type DeviceEvent struct {
	Serial string
	State  string
	Kind   Kind
}

// Link represents a bidirectional byte stream to a single Android device.
type Link interface {
	io.ReadWriteCloser
	Kind() Kind
	Serial() string
}

// Watcher observes connected devices and emits snapshots of device events until canceled.
type Watcher interface {
	Events(ctx context.Context) (<-chan []DeviceEvent, error)
}
