//go:build !windows

package sqlbackup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"sovrel.local/sovrel/internal/privatefile"
)

// Keep support for SQL clients installed outside /usr/bin, but never let a
// root backup execute a client selected from another user's writable PATH.
func trustedSQLExecutable(name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	if os.Geteuid() != 0 {
		return path, nil
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	if err := privatefile.CheckRootPathForWrite(filepath.Dir(resolved)); err != nil {
		return "", fmt.Errorf("refusing an untrusted SQL client path: %w", err)
	}
	info, err := os.Lstat(resolved)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Uid != 0 || info.Mode().Perm()&0022 != 0 || info.Mode().Perm()&0111 == 0 {
		return "", errors.New("SQL client must be a root-owned, non-writable executable")
	}
	if err := checkSQLClientACL(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}
