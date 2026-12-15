//go:build !windows

package app

import "context"

func windowsConstrained(context.Context) bool { return false }
