package engine

import (
	"context"
	"os"
	"strings"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

// Keep a descriptor from the already validated Root. A single kernel path
// walk replaces opening each intermediate component twice per cache miss.
// All descriptors stay within the walk and its joined read workers.
type sourceAnchor struct {
	dir      *os.File
	disabled atomic.Bool
}

func pinSource(root *os.Root) *sourceAnchor {
	f, err := root.Open(".")
	if err != nil {
		return nil
	}
	return &sourceAnchor{dir: f}
}
func (a *sourceAnchor) close() {
	if a != nil {
		a.dir.Close()
	}
}
func (a *sourceAnchor) openFD(name string, flags uint64) (int, error) {
	if a == nil || a.disabled.Load() || !strings.Contains(name, "/") {
		return -1, nil
	}
	how := unix.OpenHow{Flags: flags | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS}
	fd, err := unix.Openat2(int(a.dir.Fd()), name, &how)
	switch err {
	case nil:
		return fd, nil
	case unix.ENOSYS, unix.EPERM, unix.EINVAL:
		a.disabled.Store(true)
		return -1, nil
	case unix.ENAMETOOLONG:
		return -1, nil // the component-by-component rooted fallback supports longer paths
	default:
		return -1, &os.PathError{Op: "openat2", Path: name, Err: err}
	}
}
func (a *sourceAnchor) open(name string, flags uint64) (*os.File, error) {
	fd, err := a.openFD(name, flags)
	if fd < 0 {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func (i sourceItem) openForRead() (*os.File, error) {
	if f, err := i.anchor.open(i.Rel, unix.O_RDONLY|unix.O_NONBLOCK); f != nil || err != nil {
		return f, err
	}
	return openSource(i.Root, i.Rel)
}
func (i sourceItem) statAfterRead() (os.FileInfo, error) {
	if f, err := i.anchor.open(i.Rel, unix.O_PATH); err != nil {
		return nil, err
	} else if f != nil {
		defer f.Close()
		return f.Stat()
	}
	return i.Root.Lstat(i.Rel)
}

// For small regular files a batch only needs bytes and a stamp. Avoid
// constructing three FileInfo values and registering short-lived files with
// the runtime poller. Verify both the opened inode and its path after EOF.
func (i sourceItem) readAnchored(ctx context.Context, want fileStamp) ([]byte, bool, error) {
	if i.anchor == nil || i.Cautious || i.Cloud || want.Inode == 0 || want.Size < 0 || want.Size > minChunk || i.Entry.Size != want.Size {
		return nil, false, nil
	}
	fd, err := i.anchor.openFD(i.Rel, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY)
	if fd < 0 {
		return nil, err != nil, sourceFilesystemError(err)
	}
	defer unix.Close(fd)
	check := func(f int) error {
		var st unix.Stat_t
		if err := unix.Fstat(f, &st); err != nil {
			return sourceFilesystemError(err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || uint64(st.Dev) != want.Device || st.Ino != want.Inode ||
			st.Size != want.Size || st.Mtim.Nano() != want.Mtime || st.Ctim.Nano() != want.Ctime {
			return errSourceChanged
		}
		return nil
	}
	if err = check(fd); err != nil {
		return nil, true, err
	}
	data := make([]byte, want.Size+1)
	n := 0
	for n < len(data) {
		if err = ctx.Err(); err != nil {
			return nil, true, err
		}
		got, e := unix.Read(fd, data[n:])
		if e == unix.EINTR {
			continue
		}
		if e != nil {
			return nil, true, sourceFilesystemError(&os.PathError{Op: "read", Path: i.Rel, Err: e})
		}
		if got == 0 {
			break
		}
		n += got
	}
	if int64(n) != want.Size {
		return nil, true, errSourceChanged
	}
	if err = check(fd); err != nil {
		return nil, true, err
	}
	path, err := i.anchor.openFD(i.Rel, unix.O_PATH)
	if err != nil {
		return nil, true, sourceFilesystemError(err)
	}
	if path < 0 {
		return nil, false, nil
	}
	defer unix.Close(path)
	if err = check(path); err != nil {
		return nil, true, err
	}
	return data[:n:n], true, nil
}
