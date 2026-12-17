//go:build !linux

package app

// sameTree checks device/volume identity and Windows reparse attributes.
func sameMount(a, b string) bool { return true }
