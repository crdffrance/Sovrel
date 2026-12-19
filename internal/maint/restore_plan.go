package maint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/filemeta"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/space"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type restoreWarningKey struct{}

func WithRestoreWarning(ctx context.Context, warn func(int64)) context.Context {
	return context.WithValue(ctx, restoreWarningKey{}, warn)
}

type restoreSourceKey struct{}

// WithRestoreSource identifies the source from the authenticated manifest,
// without downloading a second copy or exposing the restore destination.
func WithRestoreSource(ctx context.Context, report func(host, job string)) context.Context {
	return context.WithValue(ctx, restoreSourceKey{}, report)
}

// Restore keeps archive root aliases under dest, even for one selected file.
// Existing target entries are never overwritten.
func Restore(ctx context.Context, s store.Store, v *vault.Vault, id, selection, dest string, workerLimit ...int) error {
	return restore(ctx, s, v, id, selection, dest, "", nil, workerLimit...)
}

// RestoreWithCache uses local backup metadata as a hint for needed packs.
// Remote indexes and packs still authenticate every restored byte.
func RestoreWithCache(ctx context.Context, s store.Store, v *vault.Vault, id, selection, dest, cacheDir string, workerLimit ...int) error {
	return restore(ctx, s, v, id, selection, dest, cacheDir, nil, workerLimit...)
}

// RestoreWithProgress reports authenticated writes and file completions.
// The callback runs serially and may run on a restore worker.
func RestoreWithProgress(ctx context.Context, s store.Store, v *vault.Vault, id, selection, dest, cacheDir string, progress func(RestoreProgress), workerLimit ...int) error {
	return restore(ctx, s, v, id, selection, dest, cacheDir, progress, workerLimit...)
}

// RestorePathsWithProgress restores several paths as one resumable operation.
// The same set of paths must be supplied when resuming an interrupted restore.
func RestorePathsWithProgress(ctx context.Context, s store.Store, v *vault.Vault, id string, paths []string, dest, cacheDir string, progress func(RestoreProgress), workerLimit ...int) error {
	return restorePaths(ctx, s, v, id, paths, dest, cacheDir, progress, nil, workerLimit...)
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
	if selection == "" || selection == "." {
		return restorePaths(ctx, s, v, id, nil, dest, cacheDir, report, nil, workerLimit...)
	}
	return restorePaths(ctx, s, v, id, []string{selection}, dest, cacheDir, report, nil, workerLimit...)
}

func restorePaths(ctx context.Context, s store.Store, v *vault.Vault, id string, selections []string, dest, cacheDir string, report func(RestoreProgress), file *singleFileTarget, workerLimit ...int) error {
	workers := parallel.DefaultWorkers
	if len(workerLimit) > 0 && workerLimit[0] > 0 {
		workers = min(workerLimit[0], parallel.MaxWorkers)
	}
	if dest == "" {
		return errors.New("restore destination is required")
	}
	selections = append([]string(nil), selections...)
	for _, selection := range selections {
		if !validPath(selection) || selection == "." {
			return fmt.Errorf("invalid archive selection %q", selection)
		}
	}
	selectionKey := RestoreSelectionKey(selections)
	chosen := func(name string) bool {
		if len(selections) == 0 {
			return true
		}
		for _, selection := range selections {
			if name == selection || strings.HasPrefix(name, selection+"/") {
				return true
			}
		}
		return false
	}
	snap, err := engine.ReadSnapshot(ctx, s, v, id)
	if err != nil {
		return err
	}
	if warn, _ := ctx.Value(restoreWarningKey{}).(func(int64)); warn != nil && snap.OmittedEntries() > 0 {
		warn(int64(snap.OmittedEntries()))
	}
	if notify, _ := ctx.Value(restoreSourceKey{}).(func(string, string)); notify != nil {
		notify(snap.Host, snap.Job)
	}
	var c *catalog
	var entries map[string]*model.Entry
	if cacheDir != "" || len(snap.Packs) > 0 {
		selected := snap
		if len(selections) > 0 {
			selected = snap
			selected.Entries = append([]model.Entry(nil), snap.Entries...)
			neededTarget := make(map[string]bool)
			for _, entry := range snap.Entries {
				if chosen(entry.Path) && entry.Kind == "hardlink" {
					neededTarget[entry.Target] = true
				}
			}
			for i := range selected.Entries {
				entry := &selected.Entries[i]
				if entry.Kind == "file" && !chosen(entry.Path) && !neededTarget[entry.Path] {
					entry.Size, entry.Chunks = 0, nil
				}
			}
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
	for _, selection := range selections {
		if entries[selection] == nil {
			return fmt.Errorf("path %q does not exist in snapshot", selection)
		}
	}
	if file != nil {
		entry := entries[selections[0]]
		if entry.Kind == "hardlink" {
			entry = entries[entry.Target]
		}
		if entry == nil || entry.Kind != "file" {
			return errors.New("select a single regular file or hard link")
		}
		return file.publish(ctx, newBlockReader(s, v, c, workers), *entry, report)
	}
	return restoreEntries(ctx, s, v, snap, selectionKey, dest, chosen, entries, c, report, workers, nil)
}

type metadataKey struct{}

func WithExtendedMetadata(ctx context.Context) context.Context {
	return context.WithValue(ctx, metadataKey{}, true)
}

// Apply access rules after all contents have been safely published.
func applyAttributes(root *os.Root, name string, e *model.Entry) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if e.Kind == "file" && !info.Mode().IsRegular() || e.Kind == "dir" && !info.IsDir() {
		return errors.New("unexpected restore file type")
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	now, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, now) {
		return errors.New("restored file changed")
	}
	if err := filemeta.Apply(f, e.Attributes); err != nil {
		return err
	}
	if _, fork := e.Attributes["com.apple.ResourceFork"]; fork && e.Kind == "file" {
		return restoreForkTime(root, name, now, e)
	}
	return nil
}

type restoredCheck func(*os.Root, map[string]string) error

func restoreEntries(ctx context.Context, s store.Store, v *vault.Vault, snap model.Snapshot, selectionKey, dest string, chosen func(string) bool, entries map[string]*model.Entry, c *catalog, report func(RestoreProgress), workers int, check restoredCheck) error {
	if err := space.Check(dest, 1); err != nil {
		return err
	}
	root, err := openRestoreRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	names := make([]string, 0, len(entries))
	for name := range entries {
		if chosen(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	outputNames, err := planRestoreNames(root, names, report)
	if err != nil {
		return err
	}
	state, err := prepareRestore(ctx, root, dest, v, snap, selectionKey, names, outputNames, entries, c, report)
	if err != nil {
		return err
	}
	defer state.close()
	var partial PartialRestoreError
	var incomplete bool
	if err := materialize(ctx, root, s, v, c, names, outputNames, entries, report, workers, state); err != nil {
		incomplete = true
		if !errors.As(err, &partial) {
			return err
		}
	}
	if ctx.Value(metadataKey{}) == true {
		var missed int
		seen := map[string]bool{}
		for i := len(names) - 1; i >= 0; i-- {
			original := names[i]
			e := entries[original]
			if e.Kind == "hardlink" {
				e = entries[e.Target]
			}
			if len(e.Attributes) == 0 || seen[e.Path] || e.Kind != "file" && e.Kind != "dir" {
				continue
			}
			seen[e.Path] = true
			if err := applyAttributes(root, outputNames[original], e); err != nil {
				missed++
				restoreNotice(report, fmt.Sprintf("Could not restore metadata for %q: %v", original, err))
			}
		}
		partial.OmittedMetadata += missed
		incomplete = incomplete || missed > 0
	}
	if incomplete {
		if cleanup := state.finish(); cleanup != nil {
			return errors.Join(partial, cleanup)
		}
		return partial
	}
	if check != nil {
		// Reopen the marker and all outputs using the same authenticated
		// readback used when resuming an interrupted restoration.
		state.close()
		verified, err := prepareRestore(ctx, root, dest, v, snap, selectionKey, names, outputNames, entries, c, nil)
		if err != nil {
			return err
		}
		defer verified.close()
		if !verified.resuming || len(verified.existing) != len(names) {
			return errors.New("incomplete restore drill")
		}
		if err := check(root, outputNames); err != nil {
			return err
		}
		return verified.finish()
	}
	return state.finish()
}

func RestoreSelectionKey(paths []string) string {
	selections := slices.Clone(paths)
	slices.Sort(selections)
	selections = slices.Compact(selections)
	selectionKey := ""
	if len(selections) == 1 {
		selectionKey = selections[0]
	} else if len(selections) > 1 {
		encoded, _ := json.Marshal(selections)
		selectionKey = "\x00multi:" + string(encoded)
	}
	return selectionKey
}
