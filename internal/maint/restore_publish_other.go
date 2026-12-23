//go:build !linux && !windows && !darwin

package maint

import (
	"os"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/model"
)

func publishStaged(dirfd int, tmp, name string) (bool, error) {
	return false, unix.Linkat(dirfd, tmp, dirfd, name, 0)
}

func setFileTimes(parent *os.File, name string, _ *os.File, e model.Entry) error {
	return setTimes(parent, name, e)
}
