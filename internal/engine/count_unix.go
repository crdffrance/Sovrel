//go:build linux || darwin

package engine

import (
	"io"
	"io/fs"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// A File opened through os.Root eagerly stats every entry in ReadDir.
// Duplicate the already checked descriptor for enumeration only. Never
// call DirEntry.Info on this view or reopen anything by absolute path.
// Unknown d_type is resolved by Go with a no-follow stat on the descriptor.
func (s sourceDirectoryFS) countChildren(f *os.File, dir *os.Root, prefix string, consume func(string, fs.FileInfo, error) error, visit fs.WalkDirFunc) error {
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	runtime.KeepAlive(f)
	f.Close()
	if err != nil {
		return err
	}
	listing := os.NewFile(uintptr(fd), "inventory")
	defer listing.Close()
	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		entries, err := listing.ReadDir(512)
		for _, entry := range entries {
			if entry.IsDir() {
				info, e := dir.Lstat(entry.Name())
				if e != nil {
					return e
				}
				if !info.IsDir() {
					return errSourceChanged
				}
				if e = consume(entry.Name(), info, nil); e != nil {
					return e
				}
			} else if entry.Type().IsRegular() {
				if e := visit(prefix+entry.Name(), entry, nil); e != nil {
					return e
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
