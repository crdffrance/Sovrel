//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func launchElevatedDesktopUpdate(cli string, rollback bool, pid int, channel string) error {
	flag := "--yes"
	if rollback {
		flag = "--rollback"
	}
	script := fmt.Sprintf("$ErrorActionPreference='Stop'; $p=Start-Process -FilePath $env:SOVREL_UPDATE_CLI -ArgumentList @('update','--desktop','--wait-pid','%d','--channel','%s','%s') -Verb RunAs -Wait -PassThru; if ($p.ExitCode -ne 0) { exit $p.ExitCode }", pid, channel, flag)
	command := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	command.Env = append(os.Environ(), "SOVREL_UPDATE_CLI="+cli)
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("administrator approval or update start failed: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}
