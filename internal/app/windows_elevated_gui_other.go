//go:build !windows

package app

func windowsInstalledElevatedGUI() bool { return false }

func CheckDesktopSetupAccess() error { return nil }
