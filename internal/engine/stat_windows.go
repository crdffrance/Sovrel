package engine

import (
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Directory enumeration exposes the creation and write times. The cache uses
// the stronger identity and change time obtained from the open file handle.
func stamp(info os.FileInfo) fileStamp {
	st := info.Sys().(*syscall.Win32FileAttributeData)
	return fileStamp{Size: info.Size(), Mtime: info.ModTime().UnixNano(), Ctime: st.CreationTime.Nanoseconds()}
}
func hardlinkCount(os.FileInfo) uint64   { return 1 }
func sourceOwner(os.FileInfo) (int, int) { return 0, 0 }
func openSource(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY, 0)
}

var reopenFile = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReOpenFile")

const fileIsRemoteDeviceInformation = 51

type fileBasicInfo struct {
	Creation, Access, Write, Change windows.Filetime
	Attributes                      uint32
	_                               uint32
}

// A zero stamp leaves the existing content-reading path in effect. NTFS provides
// a stable file ID and a change time independent of the last-write timestamp.
// Keep the guard open through the cache lookup so buffered writes on a live
// file cannot make old metadata look current. Frozen sources are already stable.
func openedFileCacheStamp(f *os.File, frozen bool, scanned fileStamp) (fileStamp, bool, func()) {
	handle := windows.Handle(f.Fd())
	var remote byte
	var status windows.IO_STATUS_BLOCK
	if err := windows.NtQueryInformationFile(handle, &status, &remote, 1, fileIsRemoteDeviceInformation); err != nil || remote != 0 {
		return fileStamp{}, false, nil
	}
	var fsName [16]uint16
	if err := windows.GetVolumeInformationByHandle(handle, nil, 0, nil, nil, nil, &fsName[0], uint32(len(fsName))); err != nil || windows.UTF16ToString(fsName[:]) != "NTFS" {
		return fileStamp{}, false, nil
	}
	var release func()
	if !frozen {
		reopened, _, _ := reopenFile.Call(uintptr(handle), windows.GENERIC_READ, windows.FILE_SHARE_READ, 0)
		if windows.Handle(reopened) == windows.InvalidHandle {
			return fileStamp{}, false, nil
		}
		handle = windows.Handle(reopened)
		release = func() { _ = windows.CloseHandle(handle) }
	}
	var basic fileBasicInfo
	var details windows.ByHandleFileInformation
	basicErr := windows.GetFileInformationByHandleEx(handle, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic)))
	detailsErr := windows.GetFileInformationByHandle(handle, &details)
	id := uint64(details.FileIndexHigh)<<32 | uint64(details.FileIndexLow)
	size := int64(uint64(details.FileSizeHigh)<<32 | uint64(details.FileSizeLow))
	if basicErr != nil || detailsErr != nil || id == 0 || (basic.Change == windows.Filetime{}) || size != scanned.Size ||
		basic.Attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		basic.Write.Nanoseconds() != scanned.Mtime || basic.Creation.Nanoseconds() != scanned.Ctime {
		return fileStamp{}, false, release
	}
	return fileStamp{
		Device: uint64(details.VolumeSerialNumber), Inode: id, Size: scanned.Size, Mtime: scanned.Mtime,
		Ctime: basic.Change.Nanoseconds(), Birthtime: scanned.Ctime,
	}, details.NumberOfLinks > 1 && details.VolumeSerialNumber != 0, release
}
