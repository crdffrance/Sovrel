package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func launchElevatedDesktopUpdate(cli string, rollback bool, pid int, channel string, _ bool) error {
	args := []string{"update", "--desktop", "--wait-pid", strconv.Itoa(pid), "--channel", channel}
	if rollback {
		args = append(args, "--rollback")
	} else {
		args = append(args, "--yes")
	}
	var command *exec.Cmd
	if os.Geteuid() == 0 {
		command = exec.Command(cli, args...)
	} else {
		if _, err := exec.LookPath("pkexec"); err != nil {
			return errors.New("install polkit or run sudo sovrel update from a terminal")
		}
		command = exec.Command("pkexec", append([]string{cli}, args...)...)
	}
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("administrator approval or update start failed: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}
