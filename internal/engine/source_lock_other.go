//go:build !windows

package engine

func isSourceFileLock(error) bool { return false }
