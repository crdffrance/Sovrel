package app

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

func publishDaemonState(source, destination string) error {
	// A reader polling the status can temporarily prevent Windows from
	// replacing it. Keep the saved status intact until the rename succeeds.
	for attempt := 0; ; attempt++ {
		err := os.Rename(source, destination)
		if attempt == 5 || !daemonStateSharingError(err) {
			return err
		}
		time.Sleep(25 * time.Millisecond << attempt)
	}
}

func daemonStateSharingError(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
