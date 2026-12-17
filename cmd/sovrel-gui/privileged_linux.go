package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func privilegedAgent(action string) (string, error) {
	if action != "enable" && action != "disable" {
		return "", errors.New("invalid agent action")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	unitDir := filepath.Join(base, "systemd", "user")
	unit := filepath.Join(unitDir, "sovrel-agent.service")
	// Never start two supervisors for the same plans. Existing user units
	// retain their session scope until explicitly disabled and re-enabled.
	if _, err := os.Lstat(unit); errors.Is(err, os.ErrNotExist) {
		binary, err := os.Executable()
		if err != nil {
			return "", err
		}
		if binary == "/usr/local/bin/sovrel-gui" && os.Geteuid() > 0 {
			const template = "/etc/systemd/system/sovrel-personal@.service"
			if info, statErr := os.Lstat(template); statErr == nil && info.Mode().IsRegular() {
				name := fmt.Sprintf("sovrel-personal@%d.service", os.Geteuid())
				output, err := exec.Command("/usr/bin/systemctl", "--system", action, "--now", name).CombinedOutput()
				if err != nil {
					return "", fmt.Errorf("systemctl %s %s: %s: %w", action, name, strings.TrimSpace(string(output)), err)
				}
				return "Sovrel personal boot agent " + action + "d.", nil
			} else if !errors.Is(statErr, os.ErrNotExist) {
				return "", errors.New("cannot use the installed personal backup service")
			}
		}
	}
	if err := exec.Command("systemctl", "--user", "show-environment").Run(); err != nil {
		return "", desktopSessionError{}
	}
	if action == "enable" {
		binary, err := os.Executable()
		if err != nil {
			return "", err
		}
		if strings.ContainsAny(binary, "\n\r\x00\"") {
			return "", errors.New("unsupported executable path for user agent")
		}
		if err := os.MkdirAll(unitDir, 0700); err != nil {
			return "", err
		}
		content := []byte(fmt.Sprintf("# Managed by Sovrel.\n[Unit]\nDescription=Sovrel user backup agent\nAfter=network-online.target\n[Service]\nType=simple\nExecStart=\"%s\" --agent\nRestart=on-failure\nRestartSec=30s\nTimeoutStopSec=180s\n[Install]\nWantedBy=default.target\n", binary))
		if info, err := os.Lstat(unit); err == nil && !info.Mode().IsRegular() {
			return "", errors.New("refusing a non-regular user service")
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if existing, err := os.ReadFile(unit); err == nil && !strings.HasPrefix(string(existing), "# Managed by Sovrel.\n") {
			return "", errors.New("refusing to replace an unmanaged user service")
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err := os.WriteFile(unit, content, 0600); err != nil {
			return "", err
		}
	} else {
		if existing, err := os.ReadFile(unit); err == nil && !strings.HasPrefix(string(existing), "# Managed by Sovrel.\n") {
			return "", errors.New("refusing to remove an unmanaged user service")
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	for _, args := range [][]string{{"--user", "daemon-reload"}, {"--user", action, "--now", "sovrel-agent.service"}} {
		out, err := exec.Command("systemctl", args...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("systemctl %s: %s: %w", strings.Join(args, " "), strings.TrimSpace(string(out)), err)
		}
	}
	if action == "disable" {
		if err := os.Remove(unit); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "Sovrel user agent " + action + "d.", nil
}
