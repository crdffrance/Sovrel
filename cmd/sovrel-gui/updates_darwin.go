//go:build darwin

package main

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

func launchElevatedDesktopUpdate(cli string, rollback bool, pid int, channel string, background bool) error {
	return launchUnixDesktopUpdate(cli, rollback, pid, channel, background, func(args []string) error {
		return runElevatedCLI(cli, args)
	})
}

func runElevatedCLI(cli string, args []string) error {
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
