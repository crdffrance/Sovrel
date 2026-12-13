//go:build !darwin && !linux

package app

func checkPrivilegedConfigFile(string) error { return nil }
