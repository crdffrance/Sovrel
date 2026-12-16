//go:build !darwin || !cgo || ci

package main

func installFileService(*desktopUI) {}
