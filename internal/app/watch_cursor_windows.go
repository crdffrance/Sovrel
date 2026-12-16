package app

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"golang.org/x/sys/windows"
	"path/filepath"
	"strings"
)

// FSCTL_QUERY_USN_JOURNAL is read-only. Never create or reset a journal.
// A changed volume is a reason to rescan, never a reason to trust file data.
func sourceCursor(roots []string) string {
	if len(roots) == 0 {
		return ""
	}
	seen := map[string]bool{}
	h := sha256.New()
	h.Write([]byte(watchScope(roots)))
	for _, root := range roots {
		if len(filepath.VolumeName(root)) != 2 || !filepath.IsAbs(root) {
			return ""
		}
		p, err := windows.UTF16PtrFromString(root)
		if err != nil {
			return ""
		}
		var mount [32768]uint16
		var guid [64]uint16
		if windows.GetVolumePathName(p, &mount[0], uint32(len(mount))) != nil || windows.GetVolumeNameForVolumeMountPoint(&mount[0], &guid[0], uint32(len(guid))) != nil {
			return ""
		}
		name := strings.TrimSuffix(windows.UTF16ToString(guid[:]), "\\")
		h.Write([]byte(name))
		if seen[name] {
			continue
		}
		seen[name] = true
		device, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return ""
		}
		fd, err := windows.CreateFile(device, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			return ""
		}
		var output [128]byte
		var n uint32
		const fsctlQueryUSNJournal = 0x000900f4
		err = windows.DeviceIoControl(fd, fsctlQueryUSNJournal, nil, 0, &output[0], uint32(len(output)), &n, nil)
		windows.CloseHandle(fd)
		if err != nil || n < 56 || binary.LittleEndian.Uint64(output[16:]) == 0 {
			return ""
		}
		h.Write(output[:24]) // journal ID, first retained and next USN
	}
	return "usn:" + hex.EncodeToString(h.Sum(nil))
}

// Live changes use ReadDirectoryChangesW via fsnotify after reconciling USN.
func nativeWatch(context.Context, []string, string, bool, func(string) bool, chan struct{}, *runLog) bool {
	return false
}
