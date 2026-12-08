//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const startupRegistryPath = `Software\Microsoft\Windows\CurrentVersion\Run`

func installedDesktopPath() (string, error) {
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return "", err
	}
	return filepath.Join(programFiles, "Sovrel", "Sovrel-GUI.exe"), nil
}

func desktopStartupStatus() (bool, error) {
	path, err := installedDesktopPath()
	if err != nil {
		return false, err
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, startupRegistryPath, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer key.Close()
	value, _, err := key.GetStringValue("Sovrel")
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	return err == nil && strings.EqualFold(value, `"`+path+`" --background`), err
}

func setDesktopStartup(enabled bool) error {
	path, err := installedDesktopPath()
	if err != nil {
		return err
	}
	current, err := os.Executable()
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(current), filepath.Clean(path)) {
		return fmt.Errorf("install Sovrel before enabling launch at sign-in")
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, startupRegistryPath, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if enabled {
		return key.SetStringValue("Sovrel", `"`+path+`" --background`)
	}
	value, _, err := key.GetStringValue("Sovrel")
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !strings.EqualFold(value, `"`+path+`" --background`) {
		return errors.New("the Sovrel startup entry belongs to another program")
	}
	return key.DeleteValue("Sovrel")
}
