package app

import (
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"strings"
)

func ownedConsoleFile(os.FileInfo) bool { return true } // privatefile.Check enforces a protected DACL.
func treeIdentity(path string, i os.FileInfo) (string, error) {
	name, e := windows.UTF16PtrFromString(path)
	if e != nil {
		return "", e
	}
	h, e := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if e != nil {
		return "", e
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if e = windows.GetFileInformationByHandle(h, &info); e != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || !i.IsDir() && info.NumberOfLinks > 1 {
		return "", errPolicy
	}
	return fmt.Sprintf("%d:%d:%d", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
}
func sameTree(id, path string, i os.FileInfo) bool {
	v, e := treeIdentity(path, i)
	a, _, _ := strings.Cut(id, ":")
	return e == nil && strings.HasPrefix(v, a+":")
}
