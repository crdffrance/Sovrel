//go:build windows

package app

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/update"
)

// CheckDesktopSetupAccess runs before the first wizard page and again before
// any identity, pending marker or plan directory can be created.
func CheckDesktopSetupAccess() error {
	layout, custom, err := desktopSetupLayout()
	if err != nil {
		return err
	}
	if custom && !privatefile.IsInstalledWindowsPath(layout.config) {
		return nil
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		return privatefile.ErrProfileApproval
	}
	return ValidateWindowsDesktopProfile()
}

func windowsInstalledElevatedGUI() bool {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return false
	}
	targets, err := update.InstalledDesktopTargets()
	if err != nil {
		return false
	}
	self, err := os.Executable()
	return err == nil && strings.EqualFold(filepath.Clean(self), filepath.Clean(targets.GUI))
}
