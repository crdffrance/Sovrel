//go:build !windows && !darwin && !linux

package main

func runDesktopUpdateMode([]string) (bool, error) { return false, nil }
