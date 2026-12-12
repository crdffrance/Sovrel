package maint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/space"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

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
	if len(workerLimit) > 0 && workerLimit[0] > 0 {
		workers = min(workerLimit[0], parallel.MaxWorkers)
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
	if cacheDir != "" {
		selected := snap
		if selection != "" {
			selected, err = snapshotForSelection(snap, selection)
			if err != nil {
				return err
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
	if selection != "" && entries[selection] == nil {
		return fmt.Errorf("path %q does not exist in snapshot", selection)
	}
	if err := space.Check(dest, 1); err != nil {
		return err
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
	state, err := prepareRestore(ctx, root, v, snap, selection, names, outputNames, entries, c, report)
	if err != nil {
		return err
	}
	defer state.close()
	if err := materialize(ctx, root, s, v, c, names, outputNames, entries, report, workers, state); err != nil {
		var partial PartialRestoreError
		if !errors.As(err, &partial) {
			return err
		}
		if cleanup := state.finish(); cleanup != nil {
			return errors.Join(err, cleanup)
		}
		return err
	}
	return state.finish()
}
