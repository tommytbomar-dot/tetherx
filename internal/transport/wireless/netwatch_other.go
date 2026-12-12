//go:build !linux

package wireless

import (
	"context"
	"errors"
)

// WatchNetwork is only implemented on Linux.
func WatchNetwork(ctx context.Context, fn func(NetEvent)) error {
	return errors.ErrUnsupported
}
