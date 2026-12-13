//go:build windows

package app

import (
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
	case "agent", "daemon":
		if len(args) == 0 || args[0] == "run" || args[0] == "secure" || args[0] == "disable" || args[0] == "enable" || args[0] == "status" {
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
	return checkWindowsProfilePaths(baseConfig, configPath)
}
