package maint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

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

// Paths have already passed validPath. With many selections, lookup is
// proportional to path depth instead of the number of selected roots.
func restoreMatcher(paths []string) func(string) bool {
	if len(paths) == 0 {
		return func(string) bool { return true }
	}
	if len(paths) == 1 {
		name := paths[0]
		prefix := name + "/"
		return func(p string) bool { return p == name || strings.HasPrefix(p, prefix) }
	}
	selected := make(map[string]bool, len(paths))
	for _, p := range paths {
		selected[p] = true
	}
	return func(p string) bool {
		for !selected[p] {
			i := strings.LastIndexByte(p, '/')
			if i < 0 {
				return false
			}
			p = p[:i]
		}
		return true
	}
}

func restore(ctx context.Context, s store.Store, v *vault.Vault, id, selection, dest, cacheDir string, report func(RestoreProgress), workerLimit ...int) error {
	if selection == "" || selection == "." {
		return restorePaths(ctx, s, v, id, nil, dest, cacheDir, report, nil, workerLimit...)
	}
	return restorePaths(ctx, s, v, id, []string{selection}, dest, cacheDir, report, nil, workerLimit...)
}

// Reuse the authenticated page order for both recovery drills and
// ordinary restores. restoreEntries still sorts legacy unordered trees.
func collectOrder(ordered *[]string, ctx context.Context) func([]model.Entry, int) error {
	return func(page []model.Entry, capacity int) error {
		if *ordered == nil {
			*ordered = make([]string, 0, capacity)
		}
		for i := range page {
			*ordered = append(*ordered, page[i].Path)
		}
		return ctx.Err()
	}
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
	chosen := restoreMatcher(selections)
	filter, filtering := ctx.Value(restoreFilterKey{}).(restoreFilter)
	if filtering {
		if file != nil || len(selections) != 0 {
			return errors.New("restore patterns cannot be combined with a literal path")
		}
		selectionKey, chosen = filter.key(), filter.matches
	}
	selective := filtering || len(selections) > 0
	// Current snapshots are usually already in publication order. Keep
	// that order while decoding instead of iterating a randomized map and
	// sorting millions of names. Legacy and multi-root trees still sort.
	var ordered []string
	var collect func([]model.Entry, int) error
	selectEntry := chosen
	if !selective {
		collect = collectOrder(&ordered, ctx)
	} else if file == nil {
		// Record exactly what the user selected in authenticated page order.
		// Additional hard-link targets are needed for reads, never publication.
		selectEntry = func(name string) bool {
			match := chosen(name)
			if match {
				ordered = append(ordered, name)
			}
			return match
		}
	}
	var dense *denseTree
	if !selective && workers >= 2 && runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64") {
		dense = &denseTree{}
	}
	var m *restoreMeasure
	if log, _ := ctx.Value(restoreMeasureKey{}).(func(RestoreMetrics)); log != nil {
		m = &restoreMeasure{start: time.Now(), seen: make(map[string]bool)}
		ctx = context.WithValue(ctx, activeMeasureKey{}, m)
		defer func() { log(m.summary()) }()
	}
	snap, entries, err := walkRestoreTree(ctx, s, v, id, workers, selective, selectEntry, collect, dense, nil)
	if err != nil {
		return err
	}
	if m != nil {
		m.Manifest = time.Since(m.start)
	}
	if warn, _ := ctx.Value(restoreWarningKey{}).(func(int64)); warn != nil && snap.OmittedEntries() > 0 {
		warn(int64(snap.OmittedEntries()))
	}
	if notify, _ := ctx.Value(restoreSourceKey{}).(func(string, string)); notify != nil {
		notify(snap.Host, snap.Job)
	}
	if filtering {
		if len(ordered) == 0 {
			return errors.New("no entries match the restore patterns")
		}
		if filter.preview != nil {
			var bytes int64
			for _, name := range ordered {
				if err := ctx.Err(); err != nil {
					return err
				}
				if e := entries[name]; e.Kind == "file" {
					if e.Size > math.MaxInt64-bytes {
						return errors.New("restore size exceeds supported range")
					}
					bytes += e.Size
				}
			}
			filter.preview(len(ordered), bytes)
			return nil
		}
	}
	var c *catalog
	if dense != nil && dense.count > 0 {
		ids := slices.Clone(snap.Packs)
		slices.Sort(ids)
		ids = slices.Compact(ids)
		// collectOrder holds the same immutable path strings as the
		// directory lists. Share the corresponding sub-slices after
		// strict ordering has been established by the namespace walk.
		pos := 0
		for _, dir := range dense.order {
			f := dense.folders[dir]
			for pos < len(ordered) && ordered[pos] != dir {
				pos++
			}
			pos++
			if pos > len(ordered) || len(f.names) > len(ordered)-pos || !slices.Equal(f.names, ordered[pos:pos+len(f.names)]) {
				return errors.New("inconsistent restore path order")
			}
			end := pos + len(f.names)
			f.names = ordered[pos:end:end]
			pos = end
		}
		c, err = loadBoundCatalog(ctx, s, v, workers, ids, ids, len(ids) >= 8, dense)
		if err != nil || !dense.matches(ctx, c) {
			if err = dense.expand(ctx, entries); err != nil {
				return err
			}
		}
	}
	if dense == nil || dense.count == 0 {
		dense = nil
		c, err = restoreCatalog(ctx, s, v, snap, entries, cacheDir, workers, selective)
	}
	if err != nil {
		return err
	}
	if m != nil {
		m.Catalog = time.Since(m.start) - m.Manifest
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
	return restoreEntriesPlan(ctx, s, v, snap, selectionKey, dest, chosen, ordered, entries, c, report, workers, nil, dense)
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

func restoreEntries(ctx context.Context, s store.Store, v *vault.Vault, snap model.Snapshot, selectionKey, dest string, chosen func(string) bool, names []string, entries map[string]*model.Entry, c *catalog, report func(RestoreProgress), workers int, check restoredCheck) error {
	return restoreEntriesPlan(ctx, s, v, snap, selectionKey, dest, chosen, names, entries, c, report, workers, check, nil)
}

func restoreEntriesPlan(ctx context.Context, s store.Store, v *vault.Vault, snap model.Snapshot, selectionKey, dest string, chosen func(string) bool, names []string, entries map[string]*model.Entry, c *catalog, report func(RestoreProgress), workers int, check restoredCheck, dense *denseTree) error {
	if err := space.Check(dest, 1); err != nil {
		return err
	}
	root, err := openRestoreRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	if names == nil {
		names = make([]string, 0, len(entries))
		for name := range entries {
			if chosen(name) {
				names = append(names, name)
			}
		}
	}
	if !slices.IsSorted(names) {
		slices.Sort(names)
	}
	outputNames, err := planRestoreNames(root, names, report)
	if err != nil {
		return err
	}
	state, err := prepareRestorePlan(ctx, root, dest, v, snap, selectionKey, names, outputNames, entries, c, report, dense)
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
	if (dense == nil || dense.count == 0) && ctx.Value(metadataKey{}) == true {
		var missed int
		seen := map[string]bool{}
		for i := len(names) - 1; i >= 0; i-- {
			if err := ctx.Err(); err != nil {
				return err
			}
			original := names[i]
			e := entries[original]
			if e.Kind == "hardlink" {
				e = entries[e.Target]
			}
			if len(e.Attributes) == 0 || seen[e.Path] || e.Kind != "file" && e.Kind != "dir" {
				continue
			}
			seen[e.Path] = true
			if err := applyAttributes(root, restoreName(outputNames, original), e); err != nil {
				missed++
				restoreNotice(report, fmt.Sprintf("Could not restore metadata for %q: %v", original, err))
			}
		}
		partial.OmittedMetadata += missed
		incomplete = incomplete || missed > 0
	}
	if err := ctx.Err(); err != nil {
		return err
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
