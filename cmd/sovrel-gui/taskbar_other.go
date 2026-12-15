//go:build !windows || !cgo || ci

package main

import "fyne.io/fyne/v2"

func displayTaskbar(fyne.Window, taskbarProgress) {}
