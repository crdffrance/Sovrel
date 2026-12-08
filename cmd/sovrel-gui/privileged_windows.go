//go:build windows

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func privilegedAgent(action string) (string, error) {
	if action != "enable" && action != "disable" {
		return "", errors.New("invalid agent action")
	}
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return "", err
	}
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return "", err
	}
	program := filepath.Join(programFiles, "Sovrel", "sovrel.exe")
	config := filepath.Join(programData, "Sovrel", "config.yaml")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	arguments := "'--config'," + quote("\""+config+"\"") + ",'agent'," + quote(action)
	script := "$p=Start-Process -FilePath " + quote(program) + " -ArgumentList @(" + arguments + ") -Verb RunAs -Wait -PassThru; if ($p.ExitCode -ne 0) { exit $p.ExitCode }"
	output, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("agent %s requires administrator approval: %s: %w", action, strings.TrimSpace(string(output)), err)
	}
	return "Sovrel agent " + action + "d.", nil
}
