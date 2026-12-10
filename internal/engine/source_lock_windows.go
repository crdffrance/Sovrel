package engine

import (
	"errors"

	"golang.org/x/sys/windows"
)

func isSourceFileLock(err error) bool {
	return errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}
