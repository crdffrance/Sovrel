//go:build darwin

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const protectedRoot = "/Library/Application Support/Sovrel-System"

func main() {
	if os.Geteuid() != 0 || len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "Sovrel presentation links require the packaged root installer")
		os.Exit(1)
	}
	for _, entry := range []struct{ parent, name string }{
		{"/usr", "local"}, {"/usr/local", "bin"}, {"/usr/local", "sbin"},
	} {
		if err := ensureDirectory(entry.parent, entry.name); err != nil {
			fmt.Fprintf(os.Stderr, "prepare CLI presentation directory: %v\n", err)
			os.Exit(1)
		}
	}
	for _, entry := range []struct{ destination, target string }{
		{"/Applications/Sovrel.app", protectedRoot + "/Sovrel.app"},
		{"/usr/local/bin/sovrel", protectedRoot + "/bin/sovrel"},
		{"/usr/local/sbin/sovrel-install", protectedRoot + "/bin/sovrel-install"},
		{"/usr/local/sbin/sovrel-uninstall", protectedRoot + "/bin/sovrel-uninstall"},
	} {
		if err := publishLink(protectedRoot, entry.destination, entry.target); err != nil {
			fmt.Fprintf(os.Stderr, "publish %s: %v\n", entry.destination, err)
			os.Exit(1)
		}
	}
}

func ensureDirectory(parent, name string) error {
	fd, err := openDirNoFollow(parent)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	// The installer uses 0077 for the vault. Only newly created public
	// CLI directories should be traversable by the desktop user.
	previous := unix.Umask(0022)
	err = unix.Mkdirat(fd, name, 0755)
	unix.Umask(previous)
	if err != nil && !errors.Is(err, syscall.EEXIST) {
		return err
	}
	child, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	return unix.Close(child)
}

// openDirNoFollow pins each ancestor. Even if an administrator can edit the
// presentation directory, renameat never follows a swapped symlink there.
func openDirNoFollow(path string) (int, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return -1, errors.New("directory path must be absolute and clean")
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if part == "" {
			continue
		}
		next, openErr := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(fd)
		if openErr != nil {
			return -1, openErr
		}
		fd = next
	}
	return fd, nil
}

func publishLink(stageRoot, destination, target string) error {
	if !filepath.IsAbs(destination) || !filepath.IsAbs(target) || filepath.Clean(destination) != destination {
		return errors.New("presentation paths must be absolute and clean")
	}
	stageDir, err := os.MkdirTemp(stageRoot, ".sovrel-publish-")
	if err != nil {
		return err
	}
	keepStage := false
	defer func() {
		if !keepStage {
			_ = os.RemoveAll(stageDir)
		}
	}()
	if err := publicSymlink(target, filepath.Join(stageDir, "next")); err != nil {
		return err
	}
	stageFD, err := openDirNoFollow(stageDir)
	if err != nil {
		return err
	}
	defer unix.Close(stageFD)
	parentFD, err := openDirNoFollow(filepath.Dir(destination))
	if err != nil {
		return err
	}
	defer unix.Close(parentFD)
	name := filepath.Base(destination)
	var old unix.Stat_t
	oldExists := false
	if err := unix.Fstatat(parentFD, name, &old, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		oldExists = true
	} else if !errors.Is(err, syscall.ENOENT) {
		return err
	}
	if oldExists {
		if err := unix.Renameat(parentFD, name, stageFD, "legacy"); err != nil {
			return err
		}
	}
	if err := unix.Renameat(stageFD, "next", parentFD, name); err != nil {
		if oldExists {
			if restoreErr := unix.Renameat(stageFD, "legacy", parentFD, name); restoreErr != nil {
				keepStage = true
				return errors.Join(err, fmt.Errorf("previous application retained at %s: %w", stageDir, restoreErr))
			}
		}
		return err
	}
	if oldExists && old.Mode&unix.S_IFMT == unix.S_IFDIR {
		keepStage = true
		fmt.Fprintf(os.Stderr, "Previous Sovrel application retained at %s/legacy\n", stageDir)
	}
	return nil
}

// macOS applies umask to symlink permissions. The installer uses 0077 for
// private state, but these presentation links must be traversable by the
// signed-in desktop account. This publisher is a single-purpose process.
func publicSymlink(target, name string) error {
	previous := unix.Umask(0022)
	defer unix.Umask(previous)
	return os.Symlink(target, name)
}
