//go:build darwin

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

func privilegedAgent(action string) (string, error) {
	if action != "enable" && action != "disable" {
		return "", errors.New("invalid agent action")
	}
	if err := trustedMacInstalledCLI(macProtectedCLI); err != nil {
		return "", err
	}
	command := shellQuote(macProtectedCLI) + " --config '/Library/Application Support/Sovrel/config.yaml' agent " + action
	script := "do shell script " + strconv.Quote(command) + " with administrator privileges"
	output, err := exec.Command("/usr/bin/osascript", "-e", script).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("agent %s requires administrator approval: %s: %w", action, strings.TrimSpace(string(output)), err)
	}
	return strings.TrimSpace(string(output)), nil
}
