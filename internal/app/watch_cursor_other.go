//go:build !windows && (!darwin || !cgo)

package app

import "context"

// inotify (and the portable fallback) cannot replay a gap after restart.
func sourceCursor([]string) string { return "" }
func nativeWatch(context.Context, []string, string, bool, func(string) bool, chan struct{}, *runLog) bool {
	return false
}
