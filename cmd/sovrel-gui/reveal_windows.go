package main

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// Pass a native directory path to Explorer. File URLs can otherwise be
// interpreted as a web address or lose characters in the URL handler.
func (u *desktopUI) revealDirectory(dir string) error {
	path, err := windows.UTF16PtrFromString(filepath.Clean(dir))
	if err != nil {
		return err
	}
	verb, _ := windows.UTF16PtrFromString("explore")
	return windows.ShellExecute(0, verb, path, nil, nil, windows.SW_SHOWNORMAL)
}
