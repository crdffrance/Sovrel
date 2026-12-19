package app

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// OverlayFS can assign a new inode number to the same directory after
// dentry eviction. Pin its opaque file ID instead when the kernel supports
// it. An old device/inode grant must still match exactly, never rebind it.
func directoryIdentity(path string, info os.FileInfo, previous string) (string, error) {
	legacy, err := treeIdentity(path, info)
	if err != nil || legacy == previous {
		return legacy, err
	}
	fd, err := unix.Open(path, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) {
		return "", errPolicy
	}
	var fs unix.Statfs_t
	if err = unix.Fstatfs(fd, &fs); err != nil {
		return "", err
	}
	if fs.Type != unix.OVERLAYFS_SUPER_MAGIC {
		return legacy, nil
	}

	const atHandleFID = 0x200 // AT_HANDLE_FID requests identification only.
	handle, _, err := unix.NameToHandleAt(fd, "", unix.AT_EMPTY_PATH|atHandleFID)
	switch err {
	case unix.EINVAL, unix.EOPNOTSUPP, unix.ENOSYS, unix.EPERM, unix.EACCES:
		// Retain inode checks on older kernels. A previously pinned handle
		// cannot match a legacy ID and will be rejected by the caller.
		return legacy, nil
	case nil:
	default:
		return "", err
	}
	if len(handle.Bytes()) == 0 {
		return "", errPolicy
	}
	device, _, _ := strings.Cut(legacy, ":")
	return fmt.Sprintf("%s:overlay:%d:%x", device, handle.Type(), sha256.Sum256(handle.Bytes())), nil
}

func sameSourceDirectory(path string, original, current os.FileInfo, id string) bool {
	if !strings.Contains(id, ":overlay:") {
		return os.SameFile(original, current)
	}
	actual, err := directoryIdentity(path, current, id)
	return err == nil && actual == id
}

func checkTreeEntry(anchor allowedTree, path string, info os.FileInfo) bool {
	// Non-directories on OverlayFS can report a backing device. Check the
	// overlay mount itself for every file, including individual bind mounts.
	if !info.IsDir() && strings.Contains(anchor.ID, ":overlay:") {
		st, ok := info.Sys().(*syscall.Stat_t)
		return ok && (!info.Mode().IsRegular() || st.Nlink == 1) && sameMount(anchor.Path, path)
	}
	return sameTree(anchor.ID, path, info) && (!info.IsDir() || sameMount(anchor.Path, path))
}
