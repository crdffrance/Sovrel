package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func launchElevatedDesktopUpdate(cli string, rollback bool, pid int, channel string, background bool) error {
	return launchUnixDesktopUpdate(cli, rollback, pid, channel, background, func(args []string) error {
		return runElevatedCLI(cli, args)
	})
}

func runElevatedCLI(cli string, args []string) error {
	var command *exec.Cmd
	if os.Geteuid() == 0 {
		command = exec.Command(cli, args...)
	} else {
		if _, err := exec.LookPath("pkexec"); err != nil {
			return errors.New("install polkit or run the Sovrel command with sudo in a terminal")
		}
		command = exec.Command("pkexec", append([]string{cli}, args...)...)
	}
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("administrator approval or command failed: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}
