//go:build darwin

package main

import (
	"errors"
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
		return "", macAgentError(string(output), err)
	}
	return strings.TrimSpace(string(output)), nil
}

// A failing CLI command also makes osascript exit nonzero. Its diagnostic
// should not be mistaken for an administrator declining the prompt.
func macAgentError(output string, cause error) error {
	detail := strings.TrimSpace(output)
	if strings.HasSuffix(detail, "(-128)") {
		return errors.New(tr("Administrator approval was cancelled."))
	}
	if _, diagnostic, ok := strings.Cut(detail, "ERRO["); ok {
		if _, message, ok := strings.Cut(diagnostic, "] "); ok {
			detail = strings.TrimSuffix(strings.TrimSpace(message), " (1)")
		}
	}
	if detail == "" {
		return cause
	}
	return errors.New(detail)
}
