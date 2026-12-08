//go:build darwin

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const macDesktopProgram = "/Applications/Sovrel.app/Contents/MacOS/Sovrel"
const macDesktopLabel = "fr.crdf.sovrel.gui"

func desktopStartupPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", macDesktopLabel+".plist"), nil
}

func desktopStartupStatus() (bool, error) {
	path, err := desktopStartupPath()
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return bytes.Equal(data, desktopStartupPlist()), nil
}

func desktopStartupPlist() []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>` + macDesktopLabel + `</string>
<key>ProgramArguments</key><array><string>` + macDesktopProgram + `</string><string>--background</string></array>
<key>RunAtLoad</key><true/>
</dict></plist>
`)
}

func setDesktopStartup(enabled bool) error {
	path, err := desktopStartupPath()
	if err != nil {
		return err
	}
	current, err := os.Executable()
	if err != nil {
		return err
	}
	if filepath.Clean(current) != macDesktopProgram {
		return fmt.Errorf("install Sovrel before enabling launch at sign-in")
	}
	if !enabled {
		status, err := desktopStartupStatus()
		if err != nil {
			return err
		}
		if !status {
			return nil
		}
		return os.Remove(path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return errors.New("startup entry is not a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".sovrel-startup-*.plist")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0600); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(desktopStartupPlist()); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
