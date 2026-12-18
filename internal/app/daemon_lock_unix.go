//go:build !windows

package app

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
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
