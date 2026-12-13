//go:build windows

package app

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/update"
)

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
