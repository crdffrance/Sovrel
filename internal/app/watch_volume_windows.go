package app

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

func localWatchVolume(root string) bool {
	if len(filepath.VolumeName(root)) != 2 || !filepath.IsAbs(root) {
		return false
	}
	p, err := windows.UTF16PtrFromString(root)
	var mount [32768]uint16
	return err == nil && windows.GetVolumePathName(p, &mount[0], uint32(len(mount))) == nil && windows.GetDriveType(&mount[0]) == windows.DRIVE_FIXED
}
