//go:build !windows

package app

import "context"

func windowsBattery() bool                    { return false }
func windowsConstrained(context.Context) bool { return false }
