//go:build (!windows && !darwin) || (darwin && (!cgo || ci))

package main

import "fyne.io/fyne/v2"

const nativeUnlockSupported = false

func nativeUnlock(fyne.Window, string) func() bool { return nil }
