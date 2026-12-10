package engine

import (
	"io/fs"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

func sourceReparseType(root, rel string, info fs.FileInfo) (sourceReparse, error) {
	attrs, ok := info.Sys().(*syscall.Win32FileAttributeData)
	const directoryReparse = windows.FILE_ATTRIBUTE_DIRECTORY | windows.FILE_ATTRIBUTE_REPARSE_POINT
	if !ok || attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 || info.IsDir() || info.Mode().IsRegular() {
		return ordinarySource, nil
	}
	// FindFirstFile returns the junction's own attributes, even if Windows
	// prevents directory enumeration through the junction's compatibility ACL.
	name := filepath.Join(root, filepath.FromSlash(rel))
	switch {
	case strings.HasPrefix(name, `\\?\`), strings.HasPrefix(name, `\\.\`):
		// VSS sources already use an extended device path.
	case strings.HasPrefix(name, `\\`):
		name = `\\?\UNC\` + name[2:]
	default:
		name = `\\?\` + name
	}
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return ordinarySource, err
	}
	var data windows.Win32finddata
	handle, err := windows.FindFirstFile(path, &data)
	if err != nil {
		return ordinarySource, err
	}
	defer windows.FindClose(handle)
	if data.FileAttributes&directoryReparse == directoryReparse && data.Reserved0 == windows.IO_REPARSE_TAG_MOUNT_POINT {
		return junctionSource, nil
	}
	// The cloud filter uses tags 0x9000001a through 0x9000f01a. Files
	// already on disk have ordinary file contents even though Go reports
	// the placeholder tag as irregular.
	const cloudTag = 0x9000001a
	const recallOnDataAccess = 0x00400000
	if data.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 && data.Reserved0&^uint32(0xf000) == cloudTag {
		if data.FileAttributes&(windows.FILE_ATTRIBUTE_OFFLINE|recallOnDataAccess) != 0 {
			return offlineCloudSource, nil
		}
		return cloudSource, nil
	}
	return ordinarySource, nil
}
