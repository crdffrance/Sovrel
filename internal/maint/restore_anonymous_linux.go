//go:build linux && (amd64 || arm64)

package maint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strconv"

	"golang.org/x/sys/unix"
)

// An unlinked inode has no staging name to resolve or replace. Only use
// this for small files without a prior partial copy. After interruption, completed files
// remain authenticated by the resume check and missing files are retried.
func (a *aioSync) supportsUnnamedFiles() {}

func (r *blockReader) stageAnonymous(ctx context.Context, parent *os.File, task restoreFile) (pendingFile, error) {
	fd, err := unix.Openat(int(parent.Fd()), ".", unix.O_TMPFILE|unix.O_WRONLY|unix.O_CLOEXEC, 0600)
	if err != nil {
		if unsupportedAnonymous(err) || errors.Is(err, unix.EISDIR) {
			return pendingFile{}, errNamedStage
		}
		return pendingFile{}, err
	}
	p := pendingFile{out: os.NewFile(uintptr(fd), ""), name: path.Base(task.name)}
	if err = r.writeFile(ctx, p.out, *task.entry, &restoreProgress{}); err == nil {
		err = fileMetadata(ctx, parent, "", p.out, *task.entry)
		if unsupportedAnonymous(err) {
			err = errNamedStage
		}
	}
	return p, err
}

func unsupportedAnonymous(err error) bool {
	return err == unix.EOPNOTSUPP || err == unix.ENOSYS || err == unix.EINVAL || err == unix.EPERM || err == unix.ENOENT || err == unix.EACCES
}

// Pin the exact inode with a path-only descriptor. This lets us check
// the last writer's close result before linking it with no replacement.
// Never use the proc path itself as the source of the publication.
func publishAnonymous(parent *os.File, out *os.File, name string) (result error) {
	fd := int(out.Fd())
	pin, err := unix.Open("/proc/self/fd/"+strconv.Itoa(fd), unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		if closeErr := out.Close(); closeErr != nil {
			return closeErr
		}
		if unsupportedAnonymous(err) || err == unix.EMFILE || err == unix.ENFILE {
			return errNamedStage
		}
		return err
	}
	defer func() {
		if err := unix.Close(pin); err != nil {
			result = errors.Join(result, err)
		}
	}()
	var a, b unix.Stat_t
	err = unix.Fstat(fd, &a)
	if err == nil {
		err = unix.Fstat(pin, &b)
	}
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	if a.Dev != b.Dev || a.Ino != b.Ino || b.Mode&unix.S_IFMT != unix.S_IFREG || a.Nlink != 0 || b.Nlink != 0 {
		return fmt.Errorf("restore staging file changed for %s", name)
	}
	err = unix.Linkat(pin, "", int(parent.Fd()), name, unix.AT_EMPTY_PATH)
	if unsupportedAnonymous(err) {
		return errNamedStage
	}
	return err
}
