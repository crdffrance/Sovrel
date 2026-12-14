//go:build windows

package app

import "golang.org/x/sys/windows"

func windowsProgramDataPath() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_ProgramData, windows.KF_FLAG_DEFAULT)
}
