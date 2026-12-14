//go:build linux

package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// A manual root CLI command reads the installed configuration outside the
// agent's per-plan trust checks. The system configuration must not let an
// unprivileged user choose root-readable sources or repository destinations.
func checkPrivilegedConfigFile(path string) error {
	return checkPrivilegedConfigFileAt(path, "/etc/sovrel/config.yaml")
}

func checkPrivilegedConfigFileAt(path, installedConfig string) error {
	if os.Geteuid() != 0 || filepath.Clean(path) != installedConfig {
		return nil
	}
	if err := checkRootControlledPath(path, false); err != nil {
		return fmt.Errorf("system configuration: %w", err)
	}
	return nil
}

// A named plan selected with --plan is also read directly by the root CLI.
func linuxSystemConfigPath(path string) bool {
	path = filepath.Clean(path)
	if path == "/etc/sovrel/config.yaml" {
		return true
	}
	relative, err := filepath.Rel("/etc/sovrel/plans", path)
	if err != nil {
		return false
	}
	parts := strings.Split(relative, string(filepath.Separator))
	return len(parts) == 2 && validPlanName(parts[0]) && parts[1] == "config.yaml"
}
