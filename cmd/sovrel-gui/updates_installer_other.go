//go:build !darwin

package main

import "errors"

func installerMigrationNeeded() bool { return false }

func prepareInstallerMigration(string) (string, error) {
	return "", errors.New("macOS installer migration is unavailable on this system")
}
