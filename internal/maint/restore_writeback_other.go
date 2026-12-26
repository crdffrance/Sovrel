//go:build !linux || (!amd64 && !arm64)

package maint

import "context"

// WithRestoreWriteback has no deferred filesystem hint on this platform.
func WithRestoreWriteback(ctx context.Context) (context.Context, func(bool)) {
	return ctx, func(bool) {}
}
