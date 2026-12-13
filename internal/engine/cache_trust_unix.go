//go:build !windows

package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"sovrel.local/sovrel/internal/privatefile"
)

// SQLite opens the cache again by pathname and may create sidecar files. A
// privileged agent must reject paths controlled by a former unprivileged
// installation before creating or opening any of them.
func checkCacheDirBeforeCreate(dir string) error {
	return privatefile.CheckRootPathForWrite(dir)
}

func prepareCacheIndex(dir, path string) error {
	if os.Geteuid() != 0 {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		return f.Close()
	}
	if err := checkRootCachePaths(dir, path); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile(filepath.Base(path), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	opened, statErr := f.Stat()
	closeErr := f.Close()
	if statErr != nil {
		return statErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := checkRootCacheInfo(path, opened); err != nil {
		return err
	}
	current, err := checkRootCacheFile(path)
	if err != nil {
		return err
	}
	if current == nil || !os.SameFile(opened, current) {
		return fmt.Errorf("cache index changed while opening: %s", path)
	}
	return nil
}

func checkCacheIndexForRead(dir, path string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	return checkRootCachePaths(dir, path)
}

func checkRootCachePaths(dir, path string) error {
	if err := privatefile.CheckRootPathForWrite(dir); err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if _, err := checkRootCacheFile(path + suffix); err != nil {
			return err
		}
	}
	return nil
}

func checkRootCacheFile(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := checkRootCacheInfo(path, info); err != nil {
		return nil, err
	}
	return info, nil
}

func checkRootCacheInfo(path string, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Uid != 0 || stat.Nlink != 1 || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("privileged cache requires a private root-owned regular file without hard links: %s", path)
	}
	return nil
}
