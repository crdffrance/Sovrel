package engine

import (
	"os"
	"syscall"
)

// Go's Windows FileInfo exposes times and attributes but not a stable file ID.
// Disable the path cache until a handle-based ID has been collected. Remote
// chunk deduplication remains active.
func stamp(info os.FileInfo) fileStamp {
	st := info.Sys().(*syscall.Win32FileAttributeData)
	return fileStamp{Size: info.Size(), Mtime: info.ModTime().UnixNano(), Ctime: st.CreationTime.Nanoseconds()}
}
func hardlinkCount(os.FileInfo) uint64   { return 1 }
func sourceOwner(os.FileInfo) (int, int) { return 0, 0 }
func openSource(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY, 0)
}
