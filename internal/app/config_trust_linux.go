//go:build linux

package app

import (
	"fmt"
	"os"
	"path/filepath"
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
