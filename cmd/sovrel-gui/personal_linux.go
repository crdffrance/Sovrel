package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func removePersonalData() error {
	if os.Geteuid() == 0 {
		return errors.New("run personal data removal as the desktop user, not root")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return removePersonalDataAt(home)
}

func removePersonalDataAt(home string) error {
	data := filepath.Join(home, ".local", "share", "sovrel")
	kit := filepath.Join(home, "Sovrel-Recovery-Kit")
	configBase := os.Getenv("XDG_CONFIG_HOME")
	if configBase == "" {
		configBase = filepath.Join(home, ".config")
	}
	if !filepath.IsAbs(configBase) || (configBase != home && !strings.HasPrefix(configBase, home+string(filepath.Separator))) {
		return errors.New("XDG_CONFIG_HOME must be within the user's home for automatic removal")
	}
	unit := filepath.Join(configBase, "systemd", "user", "sovrel-agent.service")
	startup := filepath.Join(configBase, "autostart", "sovrel.desktop")
	for _, path := range []string{home, filepath.Join(home, ".local"), filepath.Join(home, ".local", "share"), configBase, filepath.Join(configBase, "systemd"), filepath.Join(configBase, "systemd", "user"), filepath.Join(configBase, "autostart"), data, kit, unit, startup} {
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symbolic link in personal Sovrel path: %s", path)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if content, err := os.ReadFile(unit); err == nil {
		if !strings.HasPrefix(string(content), "# Managed by Sovrel.\n") {
			return errors.New("refusing to remove an unmanaged user agent")
		}
		if output, err := exec.Command("systemctl", "--user", "disable", "--now", "sovrel-agent.service").CombinedOutput(); err != nil {
			return fmt.Errorf("stop user agent: %s: %w", strings.TrimSpace(string(output)), err)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if content, err := os.ReadFile(startup); err == nil {
		if !strings.Contains(string(content), "Name="+productName+"\n") && !strings.Contains(string(content), "Name=Sovrel\n") {
			return errors.New("refusing to remove an unmanaged startup entry")
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, path := range []string{unit, startup} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, path := range []string{data, kit} {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}
