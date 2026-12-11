package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func desktopStartupPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "autostart", "sovrel.desktop"), nil
}

func desktopStartupEntry() ([]byte, error) {
	binary, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if strings.ContainsAny(binary, "\n\r\x00\"") {
		return nil, errors.New("unsupported executable path for desktop startup")
	}
	return []byte(fmt.Sprintf("[Desktop Entry]\nType=Application\nName=%s\nExec=\"%s\" --background\nIcon=sovrel\nTerminal=false\nX-GNOME-Autostart-enabled=true\n", productName, binary)), nil
}

func isSovrelStartup(data, want []byte) bool {
	legacy := bytes.Replace(want, []byte("Name="+productName+"\n"), []byte("Name=Sovrel\n"), 1)
	return bytes.Equal(data, want) || bytes.Equal(data, legacy)
}

func desktopStartupStatus() (bool, error) {
	path, err := desktopStartupPath()
	if err != nil {
		return false, err
	}
	want, err := desktopStartupEntry()
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return isSovrelStartup(data, want), err
}
func setDesktopStartup(enabled bool) error {
	path, err := desktopStartupPath()
	if err != nil {
		return err
	}
	if !enabled {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		want, err := desktopStartupEntry()
		if err != nil {
			return err
		}
		if !isSovrelStartup(data, want) {
			return errors.New("refusing to remove a startup entry not created by Sovrel")
		}
		return os.Remove(path)
	}
	data, err := desktopStartupEntry()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return errors.New("refusing non-regular startup entry")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.WriteFile(path, data, 0600)
}
