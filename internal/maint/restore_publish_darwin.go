package maint

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/model"
)

// Publish the synced file relative to the verified parent in a single
// exclusive rename on supporting volumes. Never emulate with plain rename.
func publishStaged(dirfd int, tmp, name string) (bool, error) {
	err := unix.RenameatxNp(dirfd, tmp, dirfd, name, unix.RENAME_EXCL)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) {
		return false, unix.Linkat(dirfd, tmp, dirfd, name, 0)
	}
	return false, err
}

func setFileTimes(parent *os.File, name string, _ *os.File, e model.Entry) error {
	return setTimes(parent, name, e)
}
