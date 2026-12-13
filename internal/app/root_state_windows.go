//go:build windows

package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/update"
)

func validateRootOperationState(c Config) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	targets, err := update.InstalledDesktopTargets()
	if err != nil || !strings.EqualFold(filepath.Clean(self), filepath.Clean(targets.CLI)) &&
		!strings.EqualFold(filepath.Clean(self), filepath.Clean(targets.GUI)) {
		return nil // Disposable binaries can run isolated local integration tests.
	}
	layout, err := installedSetupLayout()
	if err != nil {
		return err
	}
	if c.CacheDir == "" || !windowsPathWithin(layout.admin, c.CacheDir) || strings.EqualFold(c.CacheDir, layout.admin) {
		return fmt.Errorf("elevated Sovrel requires cache_dir below %s", layout.admin)
	}
	if err := checkWindowsAgentPath(layout.admin, true, false); err != nil {
		return err
	}
	if windowsInstalledElevatedGUI() {
		if err := checkWindowsProfilePaths(layout.config, ""); err != nil {
			return err
		}
		plans, err := ListPlans(layout.config)
		if err != nil {
			return err
		}
		for _, plan := range plans {
			if err := checkWindowsProfilePaths(layout.config, plan.Config); err != nil {
				return err
			}
		}
	}
	relative, err := filepath.Rel(layout.admin, c.CacheDir)
	if err != nil {
		return err
	}
	path := layout.admin
	for _, segment := range strings.Split(relative, string(filepath.Separator)) {
		path = filepath.Join(path, segment)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			if err := os.Mkdir(path, 0700); err != nil {
				return err
			}
			if err := privatefile.Restrict(path, 0700); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if err := checkWindowsAgentPath(path, true, false); err != nil {
			return err
		}
	}
	return nil
}
