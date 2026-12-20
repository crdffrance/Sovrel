//go:build !windows

package app

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/privatefile"
)

func openDaemonLockFile(cacheDir string, mode os.FileMode) (*os.File, error) {
	return openOperationLock(cacheDir, "daemon.lock", mode)
}
func openOperationLock(cacheDir, name string, mode os.FileMode) (*os.File, error) {
	path := filepath.Join(cacheDir, name)
	// The lock lives beside privileged state. Never follow a pre-planted
	// symlink or block on a FIFO before checking the opened inode.
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, uint32(mode.Perm()))
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Nlink != 1 || stat.Uid != uint32(os.Geteuid()) {
		file.Close()
		return nil, fmt.Errorf("daemon lock is not a private regular file owned by the agent: %s", path)
	}
	return file, nil
}

// Read-only across accounts. Never create a shared writable file or follow
// the optional presentation symlink. A concurrent rename requires a retry.
func executableGate(path string, exclusive bool) (*os.File, error) {
	if err := privatefile.CheckRootPathForWrite(filepath.Dir(path)); err != nil {
		return nil, err
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("invalid update coordination target: %s", path)
	}
	if exclusive {
		err = filelock.Lock(f)
	} else {
		err = filelock.ProbeShared(f)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) {
		f.Close()
		return nil, filelock.ErrBusy
	}
	return f, nil
}
