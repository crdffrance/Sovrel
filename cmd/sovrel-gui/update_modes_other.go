//go:build !windows

package main

func runDesktopUpdateMode([]string) (bool, error) { return false, nil }
