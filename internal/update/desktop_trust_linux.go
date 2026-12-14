//go:build linux

package update

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"sovrel.local/sovrel/internal/privatefile"
)

func requireTrustedDesktopTargets(targets DesktopTargets) error {
	if os.Geteuid() != 0 {
		return nil
	}
	for _, path := range []string{targets.CLI, targets.GUI} {
		if path == "" {
			continue
		}
		if err := checkRootUpdateExecutable(path); err != nil {
			return fmt.Errorf("refusing a root desktop update from %s: %w", path, err)
		}
	}
	if targets.BundleInfo != "" {
		if err := privatefile.CheckRootPathForWrite(filepath.Dir(targets.BundleInfo)); err != nil {
			return err
		}
		info, err := os.Lstat(targets.BundleInfo)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !info.Mode().IsRegular() || !ok || stat.Uid != 0 || info.Mode().Perm()&0022 != 0 {
			return errors.New("desktop bundle metadata must be a root-owned regular file")
		}
	}
	return nil
}

func requireTrustedAutomaticCLI(path string) error { return checkRootUpdateExecutable(path) }

func requireTrustedRollbackSeal(path string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	if err := privatefile.CheckRootPathForWrite(filepath.Dir(path)); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Uid != 0 || info.Mode().Perm()&0022 != 0 {
		return errors.New("previous-version seal must be a root-owned regular file")
	}
	return nil
}

func protectRollbackSeal(file *os.File) error { return file.Chmod(0600) }
