//go:build !windows

package maint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/filemeta"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// anchor opens each path component without following links. All names below
// the returned descriptor are single components, including during metadata work.
func anchor(root *os.Root, dir string, create bool) (*os.File, error) {
	f, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	if dir == "." {
		return f, nil
	}
	for part := range strings.SplitSeq(dir, "/") {
		flags := unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		fd, e := unix.Openat(int(f.Fd()), part, flags, 0)
		if errors.Is(e, unix.ENOENT) && create {
			e = unix.Mkdirat(int(f.Fd()), part, 0700)
			if e == nil || errors.Is(e, unix.EEXIST) {
				fd, e = unix.Openat(int(f.Fd()), part, flags, 0)
			}
		}
		f.Close()
		if e != nil {
			return nil, fmt.Errorf("open directory %q: %w", dir, e)
		}
		f = os.NewFile(uintptr(fd), part)
	}
	return f, nil
}

func setTimes(parent *os.File, name string, entry model.Entry) error {
	t := unix.Timespec{Sec: entry.Mtime.Unix(), Nsec: int64(entry.Mtime.Nanosecond())}
	return unix.UtimesNanoAt(int(parent.Fd()), name, []unix.Timespec{t, t}, unix.AT_SYMLINK_NOFOLLOW)
}

func fileMetadata(ctx context.Context, parent *os.File, name string, f *os.File, e model.Entry) error {
	if len(e.Attributes) > 0 && e.Mode&0200 == 0 && ctx.Value(metadataKey{}) == true {
		filemeta.StageReadOnly(f, e.Attributes)
	}
	if os.Geteuid() == 0 {
		if err := f.Chown(e.UID, e.GID); err != nil {
			return err
		}
	}
	if err := f.Chmod(os.FileMode(e.Mode)); err != nil {
		return err
	}
	return setTimes(parent, name, e)
}

func (r *blockReader) file(ctx context.Context, parent *os.File, name string, e model.Entry, progress *restoreProgress, state *restoreState, output string) (result error) {
	stage, err := state.stage(ctx, r, output, e)
	if err != nil {
		return err
	}
	tmp := path.Base(stage.name)
	dirfd := int(parent.Fd())
	fd, err := unix.Openat(dirfd, tmp, unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_WRONLY|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	out := os.NewFile(uintptr(fd), tmp)
	defer func() {
		if !stage.keep {
			result = errors.Join(result, unix.Unlinkat(dirfd, tmp, 0))
		}
	}()
	defer out.Close()
	if err := state.write(ctx, r, out, stage, output, e, progress); err != nil {
		return err
	}
	if err := fileMetadata(ctx, parent, tmp, out, e); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	// Linkat publishes the whole verified file with a no-replace guarantee.
	return unix.Linkat(dirfd, tmp, dirfd, name, 0)
}

func materialize(ctx context.Context, root *os.Root, s store.Store, v *vault.Vault, c *catalog, names []string, outputNames map[string]string, entries map[string]*model.Entry, report func(RestoreProgress), workers int, state *restoreState) error {
	r := newBlockReader(s, v, c, workers)

	type linkTask struct{ name, source string }
	var files []restoreFile
	var totalBytes int64
	var links []linkTask
	var symlinks []linkTask
	materialized := make(map[string]string)
	var dirs []string
	for _, original := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := outputNames[original]
		e := entries[original]
		parent, err := anchor(root, path.Dir(name), true)
		if err != nil {
			return err
		}
		base := path.Base(name)
		dirfd := int(parent.Fd())
		switch e.Kind {
		case "dir":
			if !state.existing[name] {
				err = unix.Mkdirat(dirfd, base, 0700)
			}
			dirs = append(dirs, original)
		case "symlink":
			if !state.existing[name] {
				symlinks = append(symlinks, linkTask{name: original, source: restoredLinkTarget(original, e.Target, outputNames)})
			}
		case "file", "hardlink":
			canonical := original
			if e.Kind == "hardlink" {
				canonical = e.Target
			}
			if previous, ok := materialized[canonical]; ok {
				if !state.existing[name] {
					links = append(links, linkTask{name: name, source: previous})
				}
			} else {
				materialized[canonical] = name
				if !state.existing[name] {
					files = append(files, restoreFile{name: name, entry: entries[canonical]})
					totalBytes += entries[canonical].Size
				}
			}
		}
		parent.Close()
		if err != nil {
			return fmt.Errorf("restore %s: %w", name, err)
		}
	}
	groupRestoreFiles(files, c)
	progress := startRestoreProgress(report, len(files), totalBytes)
	if err := parallel.Each(ctx, workers, len(files), func(ctx context.Context, i int) (string, error) {
		task := files[i]
		parent, err := anchor(root, path.Dir(task.name), false)
		if err != nil {
			return task.name, err
		}
		defer parent.Close()
		return task.name, r.file(ctx, parent, path.Base(task.name), *task.entry, progress, state, task.name)
	}, func(_ int, _ string) error {
		progress.fileDone()
		return nil
	}); err != nil {
		return fmt.Errorf("restore file: %w", err)
	}
	for _, link := range links {
		from, err := anchor(root, path.Dir(link.source), false)
		if err != nil {
			return fmt.Errorf("restore %s: %w", link.name, err)
		}
		parent, err := anchor(root, path.Dir(link.name), false)
		if err == nil {
			err = unix.Linkat(int(from.Fd()), path.Base(link.source), int(parent.Fd()), path.Base(link.name), 0)
			parent.Close()
		}
		from.Close()
		if err != nil {
			return fmt.Errorf("restore %s: %w", link.name, err)
		}
	}
	omittedLinks := 0
	for _, link := range symlinks {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := outputNames[link.name]
		parent, err := anchor(root, path.Dir(name), false)
		if err != nil {
			return err
		}
		base := path.Base(name)
		dirfd := int(parent.Fd())
		err = unix.Symlinkat(link.source, dirfd, base)
		if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) {
			parent.Close()
			omittedLinks++
			restoreNotice(report, fmt.Sprintf("Omitted symbolic link %q: %v", link.name, err))
			continue
		}
		e := entries[link.name]
		if err == nil && os.Geteuid() == 0 {
			err = unix.Fchownat(dirfd, base, e.UID, e.GID, unix.AT_SYMLINK_NOFOLLOW)
		}
		if err == nil {
			err = setTimes(parent, base, *e)
		}
		parent.Close()
		if err != nil {
			return fmt.Errorf("restore %s: %w", name, err)
		}
	}
	// Apply directory modes and timestamps only after all children exist.
	slices.Reverse(dirs)
	for _, original := range dirs {
		name := outputNames[original]
		parent, err := anchor(root, path.Dir(name), false)
		if err != nil {
			return err
		}
		dir, err := anchor(root, name, false)
		if err == nil {
			err = fileMetadata(ctx, parent, path.Base(name), dir, *entries[original])
			dir.Close()
		}
		parent.Close()
		if err != nil {
			return fmt.Errorf("restore directory metadata %s: %w", name, err)
		}
	}
	progress.finish()
	if omittedLinks > 0 {
		return PartialRestoreError{OmittedLinks: omittedLinks}
	}
	return nil
}

// Writing a resource fork changes the mtime on macOS. Reapply the archived
// timestamp at nanosecond precision, without following a replaced symlink.
func restoreForkTime(root *os.Root, name string, expected os.FileInfo, e *model.Entry) error {
	parent, err := anchor(root, path.Dir(name), false)
	if err != nil {
		return err
	}
	defer parent.Close()
	base := path.Base(name)
	var st unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), base, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	original, ok := expected.Sys().(*syscall.Stat_t)
	if !ok || original.Dev != st.Dev || original.Ino != st.Ino {
		return errors.New("restored file changed")
	}
	return setTimes(parent, base, *e)
}
