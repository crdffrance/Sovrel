//go:build !windows

package app

func validatePrivilegedOperationConfig(baseConfig, configPath, command string, args []string) error {
	return nil
}
