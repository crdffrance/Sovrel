package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func launchElevatedDesktopUpdate(cli string, rollback bool, pid int, channel string, background bool) error {
	return launchUnixDesktopUpdate(cli, rollback, pid, channel, background, func(args []string) error {
		return runElevatedCLI(cli, args)
	})
}

func runElevatedCLI(cli string, args []string) error {
	if err := trustedLinuxInstalledCLI(cli); err != nil {
		return err
	}
	var command *exec.Cmd
	if os.Geteuid() == 0 {
		command = exec.Command(cli, args...)
	} else {
		if _, err := os.Stat("/usr/bin/pkexec"); err != nil {
			return errors.New("install polkit or run the Sovrel command with sudo in a terminal")
		}
		command = exec.Command("/usr/bin/pkexec", append([]string{cli}, args...)...)
	}
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("administrator approval or command failed: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}

// Polkit executes the selected program as root. The check must run before
// invoking it, while we still know the entire path cannot be replaced by a
// less-privileged account between the check and the privileged execution.
func trustedLinuxInstalledCLI(cli string) error {
	if filepath.Clean(cli) != "/usr/local/bin/sovrel" {
		return errors.New("administrator updates require the installed Sovrel CLI")
	}
	for _, item := range []struct {
		path      string
		directory bool
	}{
		{path: "/usr/local", directory: true},
		{path: "/usr/local/bin", directory: true},
		{path: cli},
	} {
		info, err := os.Lstat(item.path)
		if err != nil {
			return err
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || owner.Uid != 0 || info.Mode()&os.ModeSymlink != 0 ||
			info.Mode().Perm()&0022 != 0 || item.directory && !info.IsDir() ||
			!item.directory && !info.Mode().IsRegular() {
			return fmt.Errorf("administrator updates require a root-owned installation; review %s", item.path)
		}
	}
	return nil
}

func handleUpdateArrival([]string) (bool, error) { return false, nil }

func reopenUnixDesktop(gui string, args []string) error {
	return startUnixDesktop(gui, args...)
}
