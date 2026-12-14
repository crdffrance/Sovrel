//go:build !linux

package update

func checkRootUpdateExecutable(string) error { return nil }
