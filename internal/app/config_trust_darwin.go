//go:build darwin

package app

import (
	"os"
	"path/filepath"
)

// The installed root CLI also reads this file outside the agent supervisor.
// Keep its trust check before parsing a source or destination selected there.
func checkPrivilegedConfigFile(path string) error {
	if os.Geteuid() != 0 || filepath.Clean(path) != macSystemConfig {
		return nil
	}
	return checkMacSystemPlanPath(path, false)
}
