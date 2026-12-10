//go:build !windows

package maint

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/engine"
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

func fileMetadata(parent *os.File, name string, f *os.File, e model.Entry) error {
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

type cachedPack struct {
	id     string
	chunks map[string][]byte
}

type blockReader struct {
	s store.Store
	v *vault.Vault
	c *catalog
	// Most recently used first. Each v1 pack holds at most 10 MiB of chunk payload.
	packs   [4]cachedPack
	mu      sync.Mutex
	loading map[string]*packCall
	slots   chan struct{}
	workers int
}

type packCall struct {
	done   chan struct{}
	chunks map[string][]byte
	err    error
}

func (r *blockReader) readPack(ctx context.Context, id string) (map[string][]byte, error) {
	r.mu.Lock()
	for i, pack := range r.packs {
		if pack.id == id {
			copy(r.packs[1:i+1], r.packs[:i])
			r.packs[0] = pack
			r.mu.Unlock()
			return pack.chunks, nil
		}
	}
	if call := r.loading[id]; call != nil {
		r.mu.Unlock()
		select {
		case <-call.done:
			return call.chunks, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if r.loading == nil {
		r.loading = make(map[string]*packCall)
	}
	call := &packCall{done: make(chan struct{})}
	r.loading[id] = call
	r.mu.Unlock()
	if r.slots != nil {
		select {
		case r.slots <- struct{}{}:
		case <-ctx.Done():
			r.mu.Lock()
			delete(r.loading, id)
			call.err = ctx.Err()
			close(call.done)
			r.mu.Unlock()
			return nil, ctx.Err()
		}
	}
	chunks, err := r.c.readPack(ctx, r.s, r.v, id)
	if r.slots != nil {
		<-r.slots
	}
	r.mu.Lock()
	delete(r.loading, id)
	call.chunks, call.err = chunks, err
	if err == nil {
		last := len(r.packs) - 1
		r.packs[last] = cachedPack{}
		copy(r.packs[1:], r.packs[:last])
		r.packs[0] = cachedPack{id, chunks}
	}
	close(call.done)
	r.mu.Unlock()
	return chunks, err
}

func (r *blockReader) file(ctx context.Context, parent *os.File, name string, e model.Entry, progress *restoreProgress) error {
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := ".sovrel-restore-" + hex.EncodeToString(suffix[:])
	dirfd := int(parent.Fd())
	fd, err := unix.Openat(dirfd, tmp, unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_WRONLY|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	out := os.NewFile(uintptr(fd), tmp)
	defer unix.Unlinkat(dirfd, tmp, 0)
	defer out.Close()
	type packRun struct {
		pack       string
		start, end int
	}
	var runs []packRun
	for i, id := range e.Chunks {
		pack := r.c.chunks[id].pack
		if len(runs) == 0 || runs[len(runs)-1].pack != pack {
			runs = append(runs, packRun{pack: pack, start: i, end: i + 1})
		} else {
			runs[len(runs)-1].end = i + 1
		}
	}
	err = parallel.Each(ctx, min(r.workers, 2), len(runs), func(ctx context.Context, i int) (map[string][]byte, error) {
		chunks, err := r.readPack(ctx, runs[i].pack)
		if err != nil {
			return nil, failIntegrity(ctx, r.s, r.v, err)
		}
		return chunks, nil
	}, func(i int, chunks map[string][]byte) error {
		for _, id := range e.Chunks[runs[i].start:runs[i].end] {
			if err := ctx.Err(); err != nil {
				return err
			}
			loc := r.c.chunks[id]
			data := chunks[id]
			if int64(len(data)) != loc.size {
				return failIntegrity(ctx, r.s, r.v, fmt.Errorf("missing chunk %s", id))
			}
			if _, err := out.Write(data); err != nil {
				return err
			}
			progress.wrote(len(data))
		}
		return nil
	})
	if err != nil {
		// Pack failures are integrity failures; write failures and cancellations
		// have already been classified by the ordered writer above.
		return err
	}
	if err := fileMetadata(parent, tmp, out, e); err != nil {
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

// Restore keeps archive root aliases under dest, even for one selected file.
// Existing target entries are never overwritten.
func Restore(ctx context.Context, s store.Store, v *vault.Vault, id, selection, dest string, workerLimit ...int) error {
	return restore(ctx, s, v, id, selection, dest, "", nil, workerLimit...)
}

// RestoreWithCache uses local backup metadata as a hint for selected paths.
// Remote indexes and packs still authenticate every restored byte.
func RestoreWithCache(ctx context.Context, s store.Store, v *vault.Vault, id, selection, dest, cacheDir string, workerLimit ...int) error {
	return restore(ctx, s, v, id, selection, dest, cacheDir, nil, workerLimit...)
}

// RestoreWithProgress reports authenticated writes and file completions.
// The callback runs serially and may run on a restore worker.
func RestoreWithProgress(ctx context.Context, s store.Store, v *vault.Vault, id, selection, dest, cacheDir string, progress func(RestoreProgress), workerLimit ...int) error {
	return restore(ctx, s, v, id, selection, dest, cacheDir, progress, workerLimit...)
}

func snapshotForSelection(snap model.Snapshot, selection string) (model.Snapshot, error) {
	needed := make(map[string]bool)
	found := false
	for _, entry := range snap.Entries {
		if entry.Path == selection {
			found = true
		}
		if entry.Path == selection || strings.HasPrefix(entry.Path, selection+"/") {
			needed[entry.Path] = true
			if entry.Kind == "hardlink" {
				needed[entry.Target] = true
			}
		}
	}
	if !found {
		return snap, fmt.Errorf("path %q does not exist in snapshot", selection)
	}
	filtered := snap
	filtered.Entries = append([]model.Entry(nil), snap.Entries...)
	for i := range filtered.Entries {
		entry := &filtered.Entries[i]
		if entry.Kind == "file" && !needed[entry.Path] {
			// Validate the full namespace while checking chunk sizes only for
			// files that can be materialized by this selection.
			entry.Size = 0
			entry.Chunks = nil
		}
	}
	return filtered, nil
}

func restore(ctx context.Context, s store.Store, v *vault.Vault, id, selection, dest, cacheDir string, report func(RestoreProgress), workerLimit ...int) error {
	workers := parallel.DefaultWorkers
	if len(workerLimit) > 0 {
		workers = workerLimit[0]
	}
	if dest == "" {
		return errors.New("restore destination is required")
	}
	if selection == "." {
		selection = ""
	}
	if selection != "" && !validPath(selection) {
		return fmt.Errorf("invalid archive selection %q", selection)
	}
	snap, err := engine.ReadSnapshot(ctx, s, v, id)
	if err != nil {
		return err
	}
	var c *catalog
	var entries map[string]*model.Entry
	if selection != "" && cacheDir != "" {
		selected, err := snapshotForSelection(snap, selection)
		if err != nil {
			return err
		}
		if candidate, hintErr := readSelectedCatalog(ctx, s, v, cacheDir, selected, workers); hintErr == nil {
			if checked, checkErr := candidate.validateEntries(selected); checkErr == nil {
				c, entries = candidate, checked
			}
		}
	}
	if c == nil {
		c, err = readCatalog(ctx, s, v, workers)
		if err != nil {
			return failIntegrity(ctx, s, v, err)
		}
		entries, err = c.validateEntries(snap)
		if err != nil {
			return failIntegrity(ctx, s, v, err)
		}
	}
	if selection != "" && entries[selection] == nil {
		return fmt.Errorf("path %q does not exist in snapshot", selection)
	}
	if err := os.MkdirAll(dest, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dest)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("destination must be a real directory")
	}
	root, err := openRestoreRoot(dest, info)
	if err != nil {
		return err
	}
	defer root.Close()
	names := make([]string, 0, len(entries))
	for name := range entries {
		if selection == "" || selection == name || strings.HasPrefix(name, selection+"/") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	outputNames, err := planRestoreNames(root, names, report)
	if err != nil {
		return err
	}
	for _, original := range names {
		name := outputNames[original]
		parent, err := anchor(root, path.Dir(name), false)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		var st unix.Stat_t
		err = unix.Fstatat(int(parent.Fd()), path.Base(name), &st, unix.AT_SYMLINK_NOFOLLOW)
		parent.Close()
		if err == nil {
			return fmt.Errorf("refusing to overwrite %q", name)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	r := blockReader{s: s, v: v, c: c, slots: make(chan struct{}, workers), workers: workers}
	type fileTask struct {
		name  string
		entry model.Entry
	}
	type linkTask struct{ name, source string }
	var files []fileTask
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
			err = unix.Mkdirat(dirfd, base, 0700)
			dirs = append(dirs, original)
		case "symlink":
			symlinks = append(symlinks, linkTask{name: original, source: restoredLinkTarget(original, e.Target, outputNames)})
		case "file", "hardlink":
			canonical := original
			if e.Kind == "hardlink" {
				canonical = e.Target
			}
			if previous, ok := materialized[canonical]; ok {
				links = append(links, linkTask{name: name, source: previous})
			} else {
				files = append(files, fileTask{name: name, entry: *entries[canonical]})
				totalBytes += entries[canonical].Size
				materialized[canonical] = name
			}
		}
		parent.Close()
		if err != nil {
			return fmt.Errorf("restore %s: %w", name, err)
		}
	}
	progress := startRestoreProgress(report, len(files), totalBytes)
	if err := parallel.Each(ctx, workers, len(files), func(ctx context.Context, i int) (string, error) {
		task := files[i]
		parent, err := anchor(root, path.Dir(task.name), false)
		if err != nil {
			return task.name, err
		}
		defer parent.Close()
		return task.name, r.file(ctx, parent, path.Base(task.name), task.entry, progress)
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
			err = fileMetadata(parent, path.Base(name), dir, *entries[original])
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
