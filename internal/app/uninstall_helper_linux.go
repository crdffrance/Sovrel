//go:build linux

package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"sovrel.local/sovrel/internal/privatefile"
)

func validateInstalledUninstallHelper(helper string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	switch helper {
	case "/usr/local/sbin/sovrel-uninstall", "/volume1/sovrel-admin/uninstall.sh":
		return checkRootUninstallHelperPath(helper)
	default:
		return fmt.Errorf("uninstall helper is outside the protected installation: %s", helper)
	}
}

func checkRootUninstallHelperPath(helper string) error {
	if err := privatefile.CheckRootPathForWrite(filepath.Dir(helper)); err != nil {
		return fmt.Errorf("untrusted uninstall helper parent: %w", err)
	}
	info, err := os.Lstat(helper)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Uid != 0 || info.Mode().Perm()&0022 != 0 || info.Mode().Perm()&0111 == 0 {
		return errors.New("uninstall helper must be a root-owned, non-writable executable")
	}
	return nil
}
