//go:build !windows

package privatefile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// MakeRestoreTestDir chooses a workspace for temporary restores. The caller
// must restrict the new directory before materializing any backup data.
func MakeRestoreTestDir(cache, pattern string) (string, error) {
	return os.MkdirTemp(cache, pattern)
}

func Check(path string, info os.FileInfo) error {
	if info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("permissions on %s must be 0600 or stricter", path)
	}
	return nil
}

func CheckOpen(file *os.File, info os.FileInfo) error { return Check(file.Name(), info) }

func CheckConfig(path string, info os.FileInfo) error {
	if !info.Mode().IsRegular() || info.Mode().Perm()&0027 != 0 {
		return fmt.Errorf("configuration %s must be unreadable by others and not group-writable", path)
	}
	return nil
}

func CheckConfigOpen(file *os.File, info os.FileInfo) error { return CheckConfig(file.Name(), info) }

func CheckDirectory(path string, info os.FileInfo) error {
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return fmt.Errorf("repository %s must not be writable by group or others", path)
	}
	return nil
}

func CheckKeyDirectory(path string, info os.FileInfo) error { return CheckDirectory(path, info) }

func Restrict(path string, mode os.FileMode) error { return os.Chmod(path, mode) }

func RestrictRepositoryOpen(file *os.File) error { return RestrictOpen(file, 0700) }

func RestrictOpen(file *os.File, mode os.FileMode) error { return file.Chmod(mode) }

// Root must never create or chmod a backup destination beneath a directory
// another account can replace. Personal (non-root) repositories are unaffected.
func CheckRootPathForWrite(path string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("privileged destination must be absolute: %s", path)
	}
	current := string(filepath.Separator)
	parts := strings.Split(strings.TrimPrefix(filepath.Clean(path), current), current)
	stickyParent := false
	for i, part := range parts {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			if stickyParent {
				return fmt.Errorf("privileged destination cannot be created under a public temporary directory: %s", current)
			}
			return nil
		}
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("privileged destination requires a root-owned directory: %s", current)
		}
		stickyParent = i < len(parts)-1 && (current == "/tmp" || current == "/var/tmp" || current == "/private/tmp") && info.Mode()&os.ModeSticky != 0
		if info.Mode().Perm()&0022 != 0 && !stickyParent {
			return fmt.Errorf("privileged destination refuses a writable parent: %s", current)
		}
	}
	return nil
}

func ApplyDirectoryACL(_, _ string) error { return nil }

func Preserve(path string, info os.FileInfo, temp *os.File) error {
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot preserve private file ownership")
	}
	if owner.Nlink != 1 {
		return errors.New("private file has multiple hard links")
	}
	if err := temp.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if os.Geteuid() != int(owner.Uid) || os.Getegid() != int(owner.Gid) {
		return temp.Chown(int(owner.Uid), int(owner.Gid))
	}
	return nil
}
