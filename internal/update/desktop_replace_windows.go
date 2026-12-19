//go:build windows

package update

import (
	"golang.org/x/sys/windows"
	"os"
	"unsafe"
)

// Keep the installed name present even if the updater is interrupted.
// NTFS supports replacing mapped executables with POSIX rename semantics.
// On older volumes fail safely if the normal atomic replacement is denied.
func replaceDesktopExecutable(source, target string) error {
	from, e := windows.UTF16PtrFromString(source)
	if e != nil {
		return e
	}
	to, e := windows.UTF16FromString(target)
	if e != nil {
		return e
	}
	if e = windows.MoveFileEx(from, &to[0], windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); e == nil {
		return nil
	}
	h, e := windows.CreateFile(from, windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if e != nil {
		return &os.LinkError{Op: "open for rename", Old: source, New: target, Err: e}
	}
	defer windows.CloseHandle(h)
	type renameInfo struct {
		Flags  uint32
		Root   windows.Handle
		Length uint32
		Name   [1]uint16
	}
	n := len(to) - 1
	buf := make([]byte, int(unsafe.Offsetof(renameInfo{}.Name))+2*n)
	info := (*renameInfo)(unsafe.Pointer(&buf[0]))
	info.Flags = windows.FILE_RENAME_REPLACE_IF_EXISTS | windows.FILE_RENAME_POSIX_SEMANTICS
	info.Length = uint32(n * 2)
	copy(unsafe.Slice(&info.Name[0], n), to)
	if e = windows.SetFileInformationByHandle(h, windows.FileRenameInfoEx, &buf[0], uint32(len(buf))); e != nil {
		return &os.LinkError{Op: "rename", Old: source, New: target, Err: e}
	}
	return nil
}
