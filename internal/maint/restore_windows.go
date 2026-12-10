//go:build windows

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

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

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

// ensureParent refuses a pre-existing junction or symlink in the destination.
// os.Root keeps all operations confined even if another process replaces a parent.
func ensureParent(root *os.Root, name string) error {
	dir := path.Dir(name)
	if dir == "." {
		return nil
	}
	current := ""
	for _, part := range strings.Split(dir, "/") {
		if current == "" {
			current = part
		} else {
			current += "/" + part
		}
		info, err := root.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			if err = root.Mkdir(current, 0700); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("destination parent %q is not a real directory", current)
		}
	}
	return nil
}

func (r *blockReader) file(ctx context.Context, root *os.Root, name string, e model.Entry, progress *restoreProgress) error {
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	temp := path.Join(path.Dir(name), ".sovrel-restore-"+hex.EncodeToString(suffix[:]))
	out, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	defer out.Close()
	type packRun struct {
		pack       string
		start, end int
	}
	var runs []packRun
	for i, id := range e.Chunks {
		pack := r.c.chunks[id].pack
		if len(runs) == 0 || runs[len(runs)-1].pack != pack {
			runs = append(runs, packRun{pack, i, i + 1})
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
		return err
	}
	if err := out.Chmod(os.FileMode(e.Mode).Perm()); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := root.Chtimes(temp, e.Mtime, e.Mtime); err != nil {
		return err
	}
	return root.Link(temp, name) // no-replace publication on the same volume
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
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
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
		_, err := root.Lstat(name)
		if err == nil {
			return fmt.Errorf("refusing to overwrite %q", name)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	reader := blockReader{s: s, v: v, c: c, slots: make(chan struct{}, workers), workers: workers}
	type fileTask struct {
		name  string
		entry model.Entry
	}
	type linkTask struct{ name, source string }
	var files []fileTask
	var totalBytes int64
	var links []linkTask
	var symlinks []linkTask
	var dirs []string
	materialized := make(map[string]string)
	for _, original := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := outputNames[original]
		e := entries[original]
		if err := ensureParent(root, name); err != nil {
			return fmt.Errorf("restore %s: %w", name, err)
		}
		switch e.Kind {
		case "dir":
			err = root.Mkdir(name, 0700)
			dirs = append(dirs, original)
		case "symlink":
			symlinks = append(symlinks, linkTask{original, restoredLinkTarget(original, e.Target, outputNames)})
		case "file", "hardlink":
			canonical := original
			if e.Kind == "hardlink" {
				canonical = e.Target
			}
			if previous, ok := materialized[canonical]; ok {
				links = append(links, linkTask{name, previous})
			} else {
				files = append(files, fileTask{name, *entries[canonical]})
				totalBytes += entries[canonical].Size
				materialized[canonical] = name
			}
		}
		if err != nil {
			return fmt.Errorf("restore %s: %w", name, err)
		}
	}
	progress := startRestoreProgress(report, len(files), totalBytes)
	if err := parallel.Each(ctx, workers, len(files), func(ctx context.Context, i int) (string, error) {
		task := files[i]
		return task.name, reader.file(ctx, root, task.name, task.entry, progress)
	}, func(_ int, _ string) error {
		progress.fileDone()
		return nil
	}); err != nil {
		return fmt.Errorf("restore file: %w", err)
	}
	for _, link := range links {
		if err := root.Link(link.source, link.name); err != nil {
			return fmt.Errorf("restore %s: %w", link.name, err)
		}
	}
	omittedLinks := 0
	for _, link := range symlinks {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := outputNames[link.name]
		if err := root.Symlink(link.source, name); err != nil {
			if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) || errors.Is(err, windows.ERROR_INVALID_FUNCTION) || errors.Is(err, os.ErrPermission) {
				omittedLinks++
				restoreNotice(report, fmt.Sprintf("Omitted symbolic link %q: %v", link.name, err))
				continue
			}
			return fmt.Errorf("restore %s: %w", name, err)
		}
	}
	slices.Reverse(dirs)
	for _, original := range dirs {
		name := outputNames[original]
		e := entries[original]
		if err := root.Chmod(name, os.FileMode(e.Mode).Perm()); err != nil {
			return err
		}
		if err := root.Chtimes(name, e.Mtime, e.Mtime); err != nil {
			return err
		}
	}
	progress.finish()
	if omittedLinks > 0 {
		return PartialRestoreError{OmittedLinks: omittedLinks}
	}
	return nil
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
