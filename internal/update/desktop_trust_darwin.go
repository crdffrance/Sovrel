//go:build darwin

package update

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// A root updater executes the desktop binary for its version check. Every
// ancestor must be controlled by root, including the directory containing a
// staged or previous executable. Sticky root-owned temporary directories are
// safe ancestors, but group-writable application directories are not.
func requireTrustedDesktopTargets(targets DesktopTargets) error {
	if os.Geteuid() != 0 {
		return nil
	}
	for _, path := range []string{targets.CLI, targets.GUI, targets.BundleInfo} {
		if path == "" {
			continue
		}
		if err := requireTrustedRootPath(path); err != nil {
			return fmt.Errorf("refusing a root desktop update from %s: %w", path, err)
		}
	}
	return nil
}

func requireTrustedAutomaticCLI(path string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	return requireTrustedRootPath(path)
}

func requireTrustedRollbackSeal(path string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	return requireTrustedRootPath(path)
}

func protectRollbackSeal(file *os.File) error { return file.Chmod(0600) }

func requireTrustedRootPath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path must be absolute and clean")
	}
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if current == path {
			if !info.Mode().IsRegular() {
				return errors.New("expected a regular file")
			}
		} else if !info.IsDir() {
			return errors.New("expected a directory ancestor")
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 {
			return errors.New("path is not root-owned")
		}
		if info.Mode().Perm()&022 != 0 &&
			(current == path || info.Mode()&os.ModeSticky == 0) {
			return errors.New("path is writable by another account")
		}
		output, err := exec.Command("/bin/ls", "-lde", current).Output()
		if err != nil {
			return fmt.Errorf("inspect path ACL: %w", err)
		}
		if strings.Count(string(output), "\n") != 1 {
			return errors.New("path has an extended ACL")
		}
		if current == "/" {
			break
		}
	}
	return nil
}
