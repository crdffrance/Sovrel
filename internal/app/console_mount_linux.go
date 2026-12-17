package app

import "golang.org/x/sys/unix"

// A bind mount can share a device number with the allowed tree.
func sameMount(a, b string) bool {
	var x, y unix.Statx_t
	for path, stat := range map[string]*unix.Statx_t{a: &x, b: &y} {
		if unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_MNT_ID, stat) != nil || stat.Mask&unix.STATX_MNT_ID == 0 {
			return false
		}
	}
	return x.Mnt_id == y.Mnt_id
}
