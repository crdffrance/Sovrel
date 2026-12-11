package app

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

func readDaemonStateFile(path string) ([]byte, error) {
	var data []byte
	err := retryDaemonStateSharing(func() error {
		var readErr error
		data, readErr = os.ReadFile(path)
		return readErr
	})
	return data, err
}

func publishDaemonState(source, destination string) error {
	return retryDaemonStateSharing(func() error { return os.Rename(source, destination) })
}

func retryDaemonStateSharing(operation func() error) error {
	// An NTFS status read and atomic replacement can temporarily block each other.
	for attempt := 0; ; attempt++ {
		err := operation()
		if attempt == 5 || !daemonStateSharingError(err) {
			return err
		}
		time.Sleep(25 * time.Millisecond << attempt)
	}
}

func daemonStateSharingError(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
