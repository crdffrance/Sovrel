//go:build darwin

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/update"
)

const (
	macProtectedRoot   = "/Library/Application Support/Sovrel-System"
	macProtectedCLI    = macProtectedRoot + "/bin/sovrel"
	macProtectedBundle = macProtectedRoot + "/Sovrel.app"
	macProtectedGUI    = macProtectedBundle + "/Contents/MacOS/Sovrel"
	macLegacyGUI       = "/Applications/Sovrel.app/Contents/MacOS/Sovrel"
)

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

func installerMigrationNeeded() bool {
	executable, err := os.Executable()
	if err != nil {
		return false
	}
	return installerMigrationForPaths(executable, macLegacyGUI, macProtectedCLI)
}

func installerMigrationForPaths(executable, legacyGUI, protectedCLI string) bool {
	if filepath.Clean(executable) != filepath.Clean(legacyGUI) {
		return false
	}
	_, err := os.Lstat(protectedCLI)
	return errors.Is(err, os.ErrNotExist)
}

func prepareInstallerMigration(channel string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	client := update.NewClient()
	candidate, err := client.CheckForPlatformChannel(ctx, app.Version, "darwin", runtime.GOARCH, channel)
	if err != nil {
		return "", err
	}
	if candidate == nil {
		return "", errors.New("the installed version is already current")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(cache, 0700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(cache, "sovrel-installer-")
	if err != nil {
		return "", err
	}
	packagePath, err := client.DownloadVerifiedMacInstaller(ctx, candidate, dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	if err := exec.Command("/usr/bin/open", "-a", "Installer", packagePath).Run(); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("open verified macOS installer: %w", err)
	}
	return tr("Complete the installation in macOS Installer, then quit and reopen %s.", productName), nil
}

func launchElevatedDesktopUpdate(cli string, rollback bool, pid int, channel string, background bool) error {
	if err := trustedMacDesktopBundle(); err != nil {
		return err
	}
	return launchUnixDesktopUpdate(cli, rollback, pid, channel, background, func(args []string) error {
		return runElevatedCLI(cli, args)
	})
}

func runElevatedCLI(cli string, args []string) error {
	if err := trustedMacInstalledCLI(cli); err != nil {
		return err
	}
	command := shellQuote(cli)
	for _, arg := range args {
		command += " " + shellQuote(arg)
	}
	script := "do shell script " + strconv.Quote(command) + " with administrator privileges"
	output, err := exec.Command("/usr/bin/osascript", "-e", script).CombinedOutput()
	if err != nil {
		return fmt.Errorf("administrator approval or command failed: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}

// An administrator prompt must never execute a CLI replaceable by the
// desktop account. The package installer can run its own trusted copy even
// when a Homebrew-managed /usr/local prevents this condition.
func trustedMacInstalledCLI(cli string) error {
	if filepath.Clean(cli) != macProtectedCLI {
		return errors.New("administrator actions require the installed Sovrel CLI")
	}
	for _, item := range []struct {
		path      string
		directory bool
	}{
		{"/Library", true}, {"/Library/Application Support", true},
		{macProtectedRoot, true}, {macProtectedRoot + "/bin", true}, {cli, false},
	} {
		if err := trustedMacInstalledPath(item.path, item.directory); err != nil {
			return err
		}
	}
	return nil
}

func trustedMacDesktopBundle() error {
	for _, item := range []struct {
		path      string
		directory bool
	}{
		{"/Library", true},
		{"/Library/Application Support", true},
		{macProtectedRoot, true},
		{macProtectedBundle, true},
		{macProtectedBundle + "/Contents", true},
		{macProtectedBundle + "/Contents/MacOS", true},
		{macProtectedGUI, false},
		{macProtectedBundle + "/Contents/Info.plist", false},
	} {
		if err := trustedMacInstalledPath(item.path, item.directory); err != nil {
			return err
		}
	}
	return nil
}

func trustedMacInstalledPath(path string, directory bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 ||
		(!directory && !info.Mode().IsRegular()) || (directory && !info.IsDir()) {
		return fmt.Errorf("administrator actions require a root-owned Sovrel installation; review %s", path)
	}
	acl, err := macInstalledPathHasExtendedACL(path)
	if err != nil {
		return err
	}
	if acl {
		return fmt.Errorf("administrator actions refuse an extended ACL on %s", path)
	}
	return nil
}

func macInstalledPathHasExtendedACL(path string) (bool, error) {
	output, err := exec.Command("/bin/ls", "-lde", path).Output()
	if err != nil {
		return false, err
	}
	lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	if len(lines) != 1 {
		return true, nil
	}
	fields := strings.Fields(lines[0])
	if len(fields) == 0 {
		return false, errors.New("could not read macOS path permissions")
	}
	return strings.Contains(fields[0], "+"), nil
}
