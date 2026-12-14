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

// The privileged updater executes both the installed CLI and a rollback
// binary. A file left by an older installation must not remain writable by a
// less privileged account merely because its parent is now protected.
func checkRootUpdateExecutable(path string) error {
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
		return fmt.Errorf("privileged updater requires a root-owned executable that other accounts cannot modify: %s", path)
	}
	if info.Mode().Perm()&0111 == 0 {
		return errors.New("update target is not executable")
	}
	return nil
}
