//go:build darwin

package app

import (
	"os"
	"path/filepath"
	"strings"
)

// The installed root CLI reads default and named plans outside the agent
// supervisor. Check their paths before parsing source and destination settings.
func checkPrivilegedConfigFile(path string) error {
	return checkPrivilegedConfigFileAt(path, macSystemConfig)
}

func checkPrivilegedConfigFileAt(path, installedConfig string) error {
	if os.Geteuid() != 0 || !macSystemConfigPath(path, installedConfig) {
		return nil
	}
	return checkMacSystemPlanPath(path, false)
}

func macSystemConfigPath(path, installedConfig string) bool {
	path = filepath.Clean(path)
	installedConfig = filepath.Clean(installedConfig)
	if path == installedConfig {
		return true
	}
	relative, err := filepath.Rel(plansRoot(installedConfig), path)
	if err != nil {
		return false
	}
	parts := strings.Split(relative, string(filepath.Separator))
	return len(parts) == 2 && validPlanName(parts[0]) && parts[1] == "config.yaml"
}
