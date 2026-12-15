//go:build !windows && !linux && (!darwin || !cgo || ci)

package main

func reduceMotion() bool { return false }
