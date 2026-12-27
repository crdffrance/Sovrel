//go:build windows

package maint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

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

func (r *blockReader) file(ctx context.Context, root *os.Root, name string, e model.Entry, progress *restoreProgress, state *restoreState, output string) (result error) {
	stage, err := state.stage(ctx, r, output, e)
	if err != nil {
		return err
	}
	temp := stage.name
	out, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if !stage.keep {
			result = errors.Join(result, root.Remove(temp))
		}
	}()
	defer out.Close()
	if err := state.write(ctx, r, out, stage, output, e, progress); err != nil {
		return err
	}
	// Set access and modification times on the same staged inode, before
	// the final sync. A zero timestamp retains the OS defaults.
	if !e.Mtime.IsZero() {
		stamp := windows.NsecToFiletime(e.Mtime.UnixNano())
		if err := windows.SetFileTime(windows.Handle(out.Fd()), nil, &stamp, &stamp); err != nil {
			return err
		}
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
	return root.Link(temp, name) // no-replace publication on the same volume
}

func materialize(ctx context.Context, root *os.Root, s store.Store, v *vault.Vault, c *catalog, names []string, outputNames map[string]string, entries map[string]*model.Entry, report func(RestoreProgress), workers int, state *restoreState) error {
	var err error
	reader := newBlockReader(s, v, c, workers)

	type linkTask struct{ name, source string }
	files := make([]restoreFile, 0, len(names)-len(state.existing))
	var totalBytes int64
	var links []linkTask
	var symlinks []linkTask
	var dirs []string
	materialized := make(map[string]string)
	// This is the single-threaded preflight. Consecutive siblings have
	// the same parent and no files are published until the loop finishes.
	// Recheck after each directory operation. All writes stay rooted.
	var checkedParent string
	for _, original := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := restoreName(outputNames, original)
		e := entries[original]
		if parent := path.Dir(name); parent != checkedParent || e.Kind == "dir" {
			if err := ensureParent(root, name); err != nil {
				return fmt.Errorf("restore %s: %w", name, err)
			}
			checkedParent = parent
		}
		switch e.Kind {
		case "dir":
			checkedParent = ""
			if !state.existing[name] {
				err = root.Mkdir(name, 0700)
			}
			dirs = append(dirs, original)
		case "symlink":
			if !state.existing[name] {
				symlinks = append(symlinks, linkTask{original, restoredLinkTarget(original, e.Target, outputNames)})
			}
		case "file", "hardlink":
			canonical := original
			if e.Kind == "hardlink" {
				canonical = e.Target
			}
			if previous, ok := materialized[canonical]; ok {
				if !state.existing[name] {
					links = append(links, linkTask{name, previous})
				}
			} else {
				if state.linkTargets[canonical] {
					materialized[canonical] = name
				}
				if !state.existing[name] {
					files = append(files, restoreFile{name, entries[canonical]})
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
	progress := startRestoreProgress(report, len(files), totalBytes)
	// Windows publishes individual files, without the Unix leaf batches.
	if m, _ := ctx.Value(activeMeasureKey{}).(*restoreMeasure); m != nil {
		reader.measure = m
		progress.measure = m
		m.Preparation = time.Since(m.start) - m.Manifest - m.Catalog
		m.Ordinary = len(files)
	}
	if err := reader.publishFiles(ctx, files, state.resuming, progress, func(ctx context.Context, task restoreFile) error {
		return reader.file(ctx, root, task.name, *task.entry, progress, state, task.name)
	}); err != nil {
		return fmt.Errorf("restore file: %w", err)
	}
	for _, link := range links {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := root.Link(link.source, link.name); err != nil {
			return fmt.Errorf("restore %s: %w", link.name, err)
		}
	}
	omittedLinks := 0
	for _, link := range symlinks {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := restoreName(outputNames, link.name)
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
		if err := ctx.Err(); err != nil {
			return err
		}
		name := restoreName(outputNames, original)
		e := entries[original]
		if err := root.Chmod(name, os.FileMode(e.Mode).Perm()); err != nil {
			return err
		}
		if err := root.Chtimes(name, e.Mtime, e.Mtime); err != nil {
			return err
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

// Windows rejects macOS attributes before this step.
func restoreForkTime(*os.Root, string, os.FileInfo, *model.Entry) error { return nil }
