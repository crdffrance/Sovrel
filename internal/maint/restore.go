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
	"time"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/filemeta"
	"sovrel.local/sovrel/internal/model"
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
	return setFileTimes(parent, name, f, e)
}

// A staged file stays private until its data and metadata have been
// synced and the descriptor has been closed successfully.
type pendingFile struct {
	rawPlusOne int // Linux AIO only. Zero means no raw descriptor, including after close.
	out        *os.File
	stage      *restoreStage
	name       string
}

func (r *blockReader) stageFile(ctx context.Context, parent *os.File, task restoreFile, progress *restoreProgress, state *restoreState) (pendingFile, error) {
	e := *task.entry
	stage, err := state.stage(ctx, r, task.name, e)
	if err != nil {
		return pendingFile{}, err
	}
	tmp := path.Base(stage.name)
	fd, err := unix.Openat(int(parent.Fd()), tmp, unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_WRONLY|unix.O_CLOEXEC, 0600)
	if err != nil {
		return pendingFile{}, err
	}
	p := pendingFile{out: os.NewFile(uintptr(fd), tmp), stage: stage, name: path.Base(task.name)}
	if err = state.write(ctx, r, p.out, stage, task.name, e, progress); err == nil {
		err = fileMetadata(ctx, parent, tmp, p.out, e)
	}
	return p, err
}

func (p *pendingFile) finish(parent *os.File, publish bool) error {
	if p.out == nil {
		return nil
	}
	out := p.out
	p.out = nil
	if p.stage == nil {
		if !publish {
			return out.Close()
		}
		return publishAnonymous(parent, out, p.name)
	}
	tmp := out.Name()
	dirfd := int(parent.Fd())
	var original, now unix.Stat_t
	err := unix.Fstat(int(out.Fd()), &original)
	if err == nil {
		err = unix.Fstatat(dirfd, tmp, &now, unix.AT_SYMLINK_NOFOLLOW)
	}
	if err == nil && (now.Dev != original.Dev || now.Ino != original.Ino || now.Mode&unix.S_IFMT != unix.S_IFREG) {
		err = fmt.Errorf("restore staging file changed for %s", p.name)
	}
	if err != nil {
		return errors.Join(err, out.Close())
	}
	err = out.Close()
	if publish && err == nil {
		p.stage.keep, err = publishStaged(dirfd, tmp, p.name)
	}
	if !p.stage.keep {
		err = errors.Join(err, unix.Unlinkat(dirfd, tmp, 0))
	}
	return err
}

func (r *blockReader) restoreOne(ctx context.Context, root *os.Root, task restoreFile, progress *restoreProgress, state *restoreState) error {
	parent, err := anchor(root, path.Dir(task.name), false)
	if err != nil {
		return err
	}
	defer parent.Close()
	p, err := r.stageFile(ctx, parent, task, progress, state)
	if err == nil {
		err = p.out.Sync()
	}
	if err == nil {
		err = ctx.Err()
	}
	return errors.Join(err, p.finish(parent, err == nil))
}

// A leaf is a complete directory of single-chunk files. Its optional
// read-ahead hint always belongs to another selected file in this plan.
type restoreLeaf struct {
	names     []string
	ahead     string
	fullCache bool
}

func materialize(ctx context.Context, root *os.Root, s store.Store, v *vault.Vault, c *catalog, names []string, outputNames map[string]string, entries map[string]*model.Entry, report func(RestoreProgress), workers int, state *restoreState) error {
	r := newBlockReader(s, v, c, workers)

	leaves, grouped, err := r.planLeaves(ctx, state, names, outputNames, entries)
	if err != nil {
		return err
	}
	var leafOrder []string
	var denseBytes int64
	if state.dense != nil {
		if grouped != state.dense.count {
			// Unsupported destination or a fragmented sequence. Publish
			// with exactly the same authenticated metadata, in ordinary order.
			if err := state.dense.expand(ctx, entries); err != nil {
				return err
			}
			state.dense = nil
			leaves, grouped, err = r.planLeaves(ctx, state, names, outputNames, entries)
			if err != nil {
				return err
			}
		} else {
			denseBytes = state.dense.bytes
		}
	}
	type linkTask struct{ name, source string }
	files := make([]restoreFile, 0, len(names)-len(state.existing)-grouped)
	totalBytes := denseBytes
	var links []linkTask
	var symlinks []linkTask
	materialized := make(map[string]string)
	var dirs []string
	var lastParent string
	for _, original := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := restoreName(outputNames, original)
		e := entries[original]
		if e == nil && state.dense != nil {
			// Every compact file belongs to a complete, validated leaf.
			continue
		}
		if leaves != nil {
			if e.Kind == "dir" && leaves[name] != nil {
				leafOrder = append(leafOrder, name)
				dirs = append(dirs, original)
				continue
			}
			if e.Kind == "file" && leaves[path.Dir(name)] != nil {
				totalBytes += e.Size
				continue
			}
		}
		// Opening a parent on every preflight iteration is redundant.
		// Re-open every component without following links at publication.
		var err error
		if e.Kind == "dir" || path.Dir(name) != lastParent {
			parent, openErr := anchor(root, path.Dir(name), true)
			if openErr != nil {
				return openErr
			}
			if e.Kind == "dir" && !state.existing[name] {
				err = unix.Mkdirat(int(parent.Fd()), path.Base(name), 0700)
			}
			if err == nil && state.resuming && e.Kind == "dir" {
				err = r.recoverLeaf(ctx, parent, state, name, names, entries)
			}
			parent.Close()
			lastParent = path.Dir(name)
		}
		switch e.Kind {
		case "dir":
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
				if state.linkTargets[canonical] {
					materialized[canonical] = name
				}
				if !state.existing[name] {
					files = append(files, restoreFile{name: name, entry: entries[canonical]})
					totalBytes += entries[canonical].Size
				}
			}
		}
		if err != nil {
			return fmt.Errorf("restore %s: %w", name, err)
		}
	}
	if err := groupRestoreFiles(ctx, files, c); err != nil {
		return err
	}
	progress := startRestoreProgress(report, len(files)+grouped, totalBytes)
	if m, _ := ctx.Value(activeMeasureKey{}).(*restoreMeasure); m != nil {
		r.measure = m
		progress.measure = m
		m.Preparation = time.Since(m.start) - m.Manifest - m.Catalog
		m.Directories, m.Grouped, m.Ordinary = len(leafOrder), grouped, len(files)
	}
	if len(leafOrder) > 0 {
		if err := r.publishLeaves(ctx, state, leafOrder, leaves, entries, progress); err != nil {
			return fmt.Errorf("restore folder: %w", err)
		}
	}
	if err := r.publishUnix(ctx, root, files, state, progress); err != nil {
		return fmt.Errorf("restore file: %w", err)
	}
	for _, link := range links {
		if err := ctx.Err(); err != nil {
			return err
		}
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
		name := restoreName(outputNames, link.name)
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
		if err := ctx.Err(); err != nil {
			return err
		}
		name := restoreName(outputNames, original)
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
	if err := ctx.Err(); err != nil {
		return err
	}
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
