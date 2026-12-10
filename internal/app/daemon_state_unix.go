//go:build !windows

package app

import "os"

func publishDaemonState(source, destination string) error {
	return os.Rename(source, destination)
}
