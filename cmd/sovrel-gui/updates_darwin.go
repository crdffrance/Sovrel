//go:build darwin

package main

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

func launchElevatedDesktopUpdate(cli string, rollback bool, pid int, channel string, _ bool) error {
	args := []string{"update", "--desktop", "--wait-pid", strconv.Itoa(pid), "--channel", channel}
	if rollback {
		args = append(args, "--rollback")
	} else {
		args = append(args, "--yes")
	}
	command := shellQuote(cli)
	for _, arg := range args {
		command += " " + shellQuote(arg)
	}
	script := "do shell script " + strconv.Quote(command) + " with administrator privileges"
	output, err := exec.Command("/usr/bin/osascript", "-e", script).CombinedOutput()
	if err != nil {
		return fmt.Errorf("administrator approval or update start failed: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}
