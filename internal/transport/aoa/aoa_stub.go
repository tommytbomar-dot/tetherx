//go:build !aoa || !linux

package aoa

import (
	"context"

	"github.com/tetherx/tetherx/internal/transport"
)

// Supported reports whether USB AOA libusb-1.0 support was compiled into this binary.
func Supported() bool {
	return false
}

// NewWatcher returns ErrUnsupported when built without -tags aoa.
func NewWatcher() (transport.Watcher, error) {
	return nil, ErrUnsupported
}

// Scan returns ErrUnsupported when built without -tags aoa.
func Scan(_ context.Context) ([]USBDeviceInfo, error) {
	return nil, ErrUnsupported
}

// SwitchToAOA returns ErrUnsupported when built without -tags aoa.
func SwitchToAOA(_ context.Context, _ string) error {
	return ErrUnsupported
}

// Open returns ErrUnsupported when built without -tags aoa.
func Open(_ context.Context, _ string) (transport.Link, error) {
	return nil, ErrUnsupported
}

// Connect returns ErrUnsupported when built without -tags aoa.
func Connect(_ context.Context, _ string) (transport.Link, error) {
	return nil, ErrUnsupported
}
