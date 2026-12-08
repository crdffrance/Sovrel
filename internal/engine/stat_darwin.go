//go:build darwin

package engine

import (
	"os"
	"syscall"
)

func changeTime(s *syscall.Stat_t) int64 { return s.Ctimespec.Nano() }

func stamp(info os.FileInfo) fileStamp {
	st := info.Sys().(*syscall.Stat_t)
	return fileStamp{Device: uint64(st.Dev), Inode: uint64(st.Ino), Size: info.Size(), Mtime: info.ModTime().UnixNano(), Ctime: changeTime(st)}
}
func hardlinkCount(info os.FileInfo) uint64 { return uint64(info.Sys().(*syscall.Stat_t).Nlink) }
func sourceOwner(info os.FileInfo) (int, int) {
	st := info.Sys().(*syscall.Stat_t)
	return int(st.Uid), int(st.Gid)
}
func openSource(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
