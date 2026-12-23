//go:build !linux && !windows && !darwin

package app

func localWatchVolume(string) bool { return false }
