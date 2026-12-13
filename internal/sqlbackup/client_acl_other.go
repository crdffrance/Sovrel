//go:build !darwin && !windows

package sqlbackup

func checkSQLClientACL(string) error { return nil }
