//go:build !darwin || !cgo || ci

package main

func setDockIconVisible(bool) error { return nil }
