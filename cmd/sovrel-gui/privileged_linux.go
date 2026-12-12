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
	if output, err := exec.Command("systemctl", "--user", "show-environment").CombinedOutput(); err != nil {
		return "", fmt.Errorf("a running systemd user manager is required: %s: %w", strings.TrimSpace(string(output)), err)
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
