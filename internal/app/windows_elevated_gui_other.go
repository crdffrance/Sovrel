//go:build !windows

package app

func windowsInstalledElevatedGUI() bool { return false }
