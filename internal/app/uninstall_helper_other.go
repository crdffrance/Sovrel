//go:build !darwin && !linux

package app

func validateInstalledUninstallHelper(string) error { return nil }
