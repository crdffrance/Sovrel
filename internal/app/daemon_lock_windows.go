package app

import (
	"errors"
	"os"
)

func openDaemonLockFile(cacheDir string, mode os.FileMode) (*os.File, error) {
	return openOperationLock(cacheDir, "daemon.lock", mode)
}
func openOperationLock(cacheDir, name string, mode os.FileMode) (*os.File, error) {
	root, err := os.OpenRoot(cacheDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	before, err := root.Lstat(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil && !before.Mode().IsRegular() {
		return nil, errors.New("daemon lock is not a regular file")
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_RDWR, mode)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || before != nil && !os.SameFile(before, info) {
		file.Close()
		return nil, errors.New("daemon lock changed while opening it")
	}
	return file, nil
}

// Windows operations already use a single protected ProgramData profile.
func executableGate(string, bool) (*os.File, error) {
	return nil, errors.New("executable locks are only used by Unix installations")
}
