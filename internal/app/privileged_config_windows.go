//go:build windows

package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/update"
)

// An installed elevated CLI can read files unavailable to the desktop user.
// Check the selected YAML before parsing it for operations that act on source
// paths or destinations. Agent supervision checks every plan separately, so a
// broken legacy plan does not stop healthy plans from backing up.
func validatePrivilegedOperationConfig(baseConfig, configPath, command string, args []string) error {
	switch command {
	case "version", "help", "update", "uninstall", "keygen", "setup":
		return nil
	case "plan":
		if len(args) > 0 && (args[0] == "create" || args[0] == "recover") {
			return nil
		}
	case "init":
		if len(args) == 1 && args[0] == "--wizard" {
			return nil // An explicit interactive setup uses its own path checks.
		}
	case "agent", "daemon":
		if len(args) == 0 || args[0] == "secure" || args[0] == "disable" || args[0] == "enable" || args[0] == "status" {
			return nil
		}
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	targets, err := update.InstalledDesktopTargets()
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(self), filepath.Clean(targets.CLI)) &&
		!strings.EqualFold(filepath.Clean(self), filepath.Clean(targets.GUI)) {
		return nil // Test and portable binaries use their own local profiles.
	}
	if err := checkWindowsAgentReboot(false); err != nil {
		return err
	}
	layout, err := installedSetupLayout()
	if err != nil {
		return err
	}
	if command == "plan" && len(args) == 1 && args[0] == "list" {
		if err := checkWindowsProfilePaths(baseConfig, ""); err != nil {
			return err
		}
		plans, err := ListPlans(baseConfig)
		if err != nil {
			return err
		}
		for _, plan := range plans {
			if err := checkWindowsProfilePaths(baseConfig, plan.Config); err != nil {
				return err
			}
		}
		return nil
	}
	if command == "init" && strings.EqualFold(filepath.Clean(baseConfig), filepath.Clean(configPath)) {
		if strings.EqualFold(filepath.Clean(configPath), filepath.Clean(layout.config)) {
			_, configErr := os.Lstat(configPath)
			_, vaultErr := os.Lstat(layout.vault)
			if errors.Is(configErr, os.ErrNotExist) && errors.Is(vaultErr, os.ErrNotExist) {
				return checkWindowsProfilePaths(baseConfig, "") // Fresh setup has no YAML yet.
			}
		}
	}
	if (command == "agent" || command == "daemon") && len(args) > 0 && args[0] == "run" &&
		strings.EqualFold(filepath.Clean(self), filepath.Clean(targets.CLI)) &&
		strings.EqualFold(filepath.Clean(baseConfig), filepath.Clean(layout.config)) &&
		strings.EqualFold(filepath.Clean(configPath), filepath.Clean(baseConfig)) {
		return checkWindowsAgentProfile(layout.config, "") // Supervisor validates each plan before starting it.
	}
	return checkWindowsProfilePaths(layout.config, configPath)
}
