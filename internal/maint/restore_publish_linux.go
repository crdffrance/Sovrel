package maint

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/model"
)

// Publish the synced file in a single no-replace operation. Older kernels,
// network shares and some container filesystems only support linkat.
func publishStaged(dirfd int, tmp, name string) (moved bool, err error) {
	err = unix.Renameat2(dirfd, tmp, dirfd, name, unix.RENAME_NOREPLACE)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EPERM) {
		return false, unix.Linkat(dirfd, tmp, dirfd, name, 0)
	}
	return false, err
}

// Set the time on the open inode, even if a staging name is replaced.
// Kernels predating AT_EMPTY_PATH support use the anchored no-follow path.
func setFileTimes(parent *os.File, name string, f *os.File, e model.Entry) error {
	return setDescriptorTimes(parent, name, int(f.Fd()), e)
}
func setDescriptorTimes(parent *os.File, name string, fd int, e model.Entry) error {
	t := unix.Timespec{Sec: e.Mtime.Unix(), Nsec: int64(e.Mtime.Nanosecond())}
	err := unix.UtimesNanoAt(fd, "", []unix.Timespec{t, t}, unix.AT_EMPTY_PATH)
	if name == "" {
		return err
	}
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EOPNOTSUPP) {
		return setTimes(parent, name, e)
	}
	return err
}
