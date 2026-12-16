//go:build (!windows && !linux && !darwin) || (darwin && (!cgo || ci))

package main

func nativeCredentials() recoveryCredentials { return nil }
