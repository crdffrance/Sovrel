package app

import "golang.org/x/sys/unix"

func localWatchVolume(root string) bool {
	var st unix.Statfs_t
	return unix.Statfs(root, &st) == nil && st.Flags&unix.MNT_LOCAL != 0
}
