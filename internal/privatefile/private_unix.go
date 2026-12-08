//go:build !windows

package privatefile

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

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

func Restrict(path string, mode os.FileMode) error { return os.Chmod(path, mode) }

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
