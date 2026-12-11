//go:build !windows

package app

import "os"

func readDaemonStateFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func publishDaemonState(source, destination string) error {
	return os.Rename(source, destination)
}
