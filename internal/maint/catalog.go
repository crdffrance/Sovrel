// Package maint restores and verifies immutable snapshots and reclaims unused data.
// All operations run under the repository lock acquired by the caller.
package maint

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"maps"
	"math"
	"path"
	"slices"
	"strings"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type location struct {
	pack string
	size int64
}

type catalog struct {
	compact *compactIndex
	packs   []string
	index   map[string]map[string]int64
	chunks  map[string]location
}

func objectIDs(ctx context.Context, s store.Store, prefix string) ([]string, error) {
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		id, ok := strings.CutPrefix(key, prefix)
		if !ok || len(id) != 64 || strings.ToLower(id) != id {
			return nil, fmt.Errorf("unexpected repository key %q", key)
		}
		if _, err := hex.DecodeString(id); err != nil {
			return nil, fmt.Errorf("invalid repository key %q", key)
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}

func readCatalog(ctx context.Context, s store.Store, v *vault.Vault, workers int) (*catalog, error) {
	return loadCatalog(ctx, s, v, workers, false)
}
func loadCatalog(ctx context.Context, s store.Store, v *vault.Vault, workers int, compact bool) (*catalog, error) {
	var packs, indices []string
	prefixes := []string{"packs/", "indexes/"}
	err := parallel.Each(ctx, workers, len(prefixes), func(ctx context.Context, i int) ([]string, error) {
		return objectIDs(ctx, s, prefixes[i])
	}, func(i int, ids []string) error {
		if i == 0 {
			packs = ids
		} else {
			indices = ids
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Full verification and ordinary discovery retain the existing threshold.
	// Only dense restores need the smaller layout below 32 indexes.
	return loadCatalogIDs(ctx, s, v, workers, packs, indices, compact && len(indices) >= 32)
}

func catalogFromIDs(ctx context.Context, s store.Store, v *vault.Vault, workers int, packs, indices []string) (*catalog, error) {
	return loadCatalogIDs(ctx, s, v, workers, packs, indices, false)
}
func loadCatalogIDs(ctx context.Context, s store.Store, v *vault.Vault, workers int, packs, indices []string, compact bool) (*catalog, error) {
	return loadBoundCatalog(ctx, s, v, workers, packs, indices, compact, nil)
}
func loadBoundCatalog(ctx context.Context, s store.Store, v *vault.Vault, workers int, packs, indices []string, compact bool, dense *denseTree) (*catalog, error) {
	c := &catalog{packs: packs, index: make(map[string]map[string]int64), chunks: make(map[string]location)}
	if compact && len(indices) > 0 && uint64(len(indices)) <= math.MaxUint32 {
		c.compact = &compactIndex{ordinals: make(map[string]uint32, len(indices))}
		if dense != nil && dense.count >= 65536 && dense.count <= 1<<26 && uint64(dense.count)*18 <= parallel.MemoryBudget()/4 {
			if err := c.compact.bindDense(ctx, dense); err != nil {
				return nil, err
			}
		}
	}
	err := parallel.Each(ctx, workers, len(indices), func(ctx context.Context, i int) (map[string]int64, error) {
		id := indices[i]
		if _, ok := slices.BinarySearch(packs, id); !ok {
			return nil, fmt.Errorf("index %s refers to an absent pack", id)
		}
		m, err := engine.ReadIndex(ctx, s, v, id)
		if err != nil {
			return nil, fmt.Errorf("index %s: %w", id, err)
		}
		return m, nil
	}, func(i int, m map[string]int64) error {
		id := indices[i]
		if c.compact != nil {
			if i == 0 && len(c.compact.dense) == 0 {
				// Only use the authenticated first index as a bounded capacity
				// hint. Never allocate in proportion to an unchecked object list.
				capacity := min(len(m), 8192) * min(len(indices), 128)
				capacity = min(capacity, int(min(parallel.MemoryBudget()>>11, 1<<20)))
				c.compact.slots = make(map[chunkID]packSlot, capacity)
			}
			return c.compact.add(id, m)
		}
		c.index[id] = m
		for chunk, size := range m {
			if old, ok := c.chunks[chunk]; ok && old.size != size {
				return fmt.Errorf("conflicting sizes for chunk %s", chunk)
			}
			c.chunks[chunk] = location{id, size}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// readSelectedCatalog uses the local backup cache only to locate candidate
// packs. The remote indexes are authenticated before any location is trusted.
// Callers fall back to readCatalog if a hint is absent or stale.
func readSelectedCatalog(ctx context.Context, s store.Store, v *vault.Vault, cacheDir string, snap model.Snapshot, workers int) (*catalog, error) {
	return hintedCatalog(ctx, s, v, cacheDir, snap.Packs, func(yield func(*model.Entry) bool) {
		for i := range snap.Entries {
			if !yield(&snap.Entries[i]) {
				return
			}
		}
	}, workers)
}

// A current manifest already contains the pack offsets. Reuse the final
// location map to avoid building an extra list and map of all chunk IDs.
// No location becomes usable until its remote index has authenticated.
// The in-memory entries can be iterated again if a duplicate hint is stale.
func hintedCatalog(ctx context.Context, s store.Store, v *vault.Vault, cacheDir string, table []string, entries iter.Seq[*model.Entry], workers int) (*catalog, error) {
	locations := make(map[string]location)
	packs := make(map[string]bool)
	multipleCopies := false
	if len(table) > 0 {
		for entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			for i, id := range entry.Chunks {
				if i >= len(entry.PackRefs) || uint64(entry.PackRefs[i]) >= uint64(len(table)) {
					return nil, errors.New("invalid pack hint")
				}
				pack := table[entry.PackRefs[i]]
				if !packs[pack] {
					if len(pack) != 64 {
						return nil, errors.New("invalid hinted pack")
					}
					if _, err := hex.DecodeString(pack); err != nil {
						return nil, err
					}
					packs[pack] = true
				}
				// Duplicate chunks can have multiple copies after compaction.
				// Choose deterministically even when input is a path map.
				old, ok := locations[id]
				if ok && pack != old.pack {
					multipleCopies = true
				}
				if !ok || pack < old.pack {
					locations[id] = location{pack: pack}
				}
			}
		}
		if multipleCopies {
			clear(packs)
			for _, loc := range locations {
				packs[loc.pack] = true
			}
		}
	} else {
		if cacheDir == "" {
			return nil, errors.New("no local pack hints")
		}
		var chunks []string
		for entry := range entries {
			if entry.Kind == "file" {
				chunks = append(chunks, entry.Chunks...)
			}
		}
		hints, err := engine.CachedChunkPacks(ctx, cacheDir, v, chunks)
		if err != nil {
			return nil, err
		}
		locations = make(map[string]location, len(hints))
		for chunk, pack := range hints {
			locations[chunk] = location{pack: pack}
			packs[pack] = true
		}
	}
	ids := slices.Sorted(maps.Keys(packs))
	c := &catalog{packs: ids, index: make(map[string]map[string]int64, len(ids)), chunks: locations}
	read := func(ctx context.Context, pack string) (map[string]int64, error) {
		index, err := engine.ReadIndex(ctx, s, v, pack)
		if multipleCopies && errors.Is(err, store.ErrNotFound) {
			// Cache a missing index too, so another chunk will not retry it.
			return nil, nil
		}
		return index, err
	}
	if err := parallel.Each(ctx, workers, len(ids), func(ctx context.Context, i int) (map[string]int64, error) {
		return read(ctx, ids[i])
	}, func(i int, index map[string]int64) error { c.index[ids[i]] = index; return nil }); err != nil {
		return nil, err
	}
	var stale map[string][]string
	for chunk, loc := range locations {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		loc.size = c.index[loc.pack][chunk]
		if loc.size <= 0 {
			if !multipleCopies {
				return nil, errors.New("cached chunk location is stale")
			}
			if stale == nil {
				stale = make(map[string][]string)
			}
			stale[chunk] = nil
			continue
		}
		locations[chunk] = loc
	}
	if len(stale) == 0 {
		return c, nil
	}

	// Collect extra hints only for unresolved chunks. The common path keeps
	// one location per chunk, even when many files have identical contents.
	for entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for i, chunk := range entry.Chunks {
			if candidates, ok := stale[chunk]; ok {
				pack := table[entry.PackRefs[i]]
				if pack != locations[chunk].pack && !slices.Contains(candidates, pack) {
					stale[chunk] = append(candidates, pack)
				}
			}
		}
	}
	for chunk, candidates := range stale {
		slices.Sort(candidates)
		for _, pack := range candidates {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			index, loaded := c.index[pack]
			if !loaded {
				var err error
				index, err = read(ctx, pack)
				if err != nil {
					return nil, err
				}
				c.index[pack] = index
			}
			if size := index[chunk]; size > 0 {
				locations[chunk] = location{pack: pack, size: size}
				break
			}
		}
		if locations[chunk].size <= 0 {
			return nil, errors.New("cached chunk location is stale")
		}
	}
	clear(packs)
	for _, loc := range locations {
		packs[loc.pack] = true
	}
	maps.DeleteFunc(c.index, func(pack string, _ map[string]int64) bool { return !packs[pack] })
	c.packs = slices.Sorted(maps.Keys(packs))
	return c, nil
}

func (c *catalog) readPack(ctx context.Context, s store.Store, v *vault.Vault, id string) (map[string][]byte, error) {
	data, err := engine.ReadPack(ctx, s, v, id)
	if err != nil {
		return nil, fmt.Errorf("read pack %s: %w", id, err)
	}
	if c.compact != nil {
		return data, c.compact.check(id, data)
	}
	if idx, ok := c.index[id]; ok {
		if len(data) != len(idx) {
			return nil, fmt.Errorf("pack/index count mismatch for %s", id)
		}
		for chunk, size := range idx {
			if int64(len(data[chunk])) != size {
				return nil, fmt.Errorf("pack/index size mismatch for %s/%s", id, chunk)
			}
		}
	}
	return data, nil
}

func validPath(name string) bool {
	return fs.ValidPath(name) && name != "." && !strings.ContainsRune(name, 0)
}

// validateEntries checks the complete namespace before touching the destination.
// A hardlink always targets its canonical regular file in this same snapshot.
func (c *catalog) validateEntries(snapshot model.Snapshot) (map[string]*model.Entry, error) {
	byPath := make(map[string]*model.Entry, len(snapshot.Entries))
	for i := range snapshot.Entries {
		e := &snapshot.Entries[i]
		if err := validateEntryName(byPath, e); err != nil {
			return nil, err
		}
		byPath[e.Path] = e
		if e.Kind == "file" {
			if err := c.validateSize(e); err != nil {
				return nil, err
			}
		}
	}
	if err := validateParents(byPath); err != nil {
		return nil, err
	}
	return byPath, nil
}

func (c *catalog) validateSize(e *model.Entry) error {
	var size int64
	for _, chunk := range e.Chunks {
		loc, ok := c.find(chunk)
		if !ok {
			return fmt.Errorf("%s: missing chunk %s", e.Path, chunk)
		}
		if loc.size > math.MaxInt64-size {
			return errors.New("invalid reconstructed size")
		}
		size += loc.size
	}
	if size != e.Size {
		return fmt.Errorf("%s: expected %d bytes, index contains %d", e.Path, e.Size, size)
	}

	return nil
}

func validateEntryName(byPath map[string]*model.Entry, e *model.Entry) error {
	if !validPath(e.Path) || byPath[e.Path] != nil {
		return fmt.Errorf("invalid or duplicate archive path %q", e.Path)
	}
	switch e.Kind {
	case "file":
	case "dir", "hardlink", "symlink":
		if len(e.Chunks) != 0 {
			return fmt.Errorf("%s: unexpected chunk references", e.Path)
		}
		if e.Kind == "symlink" && (e.Target == "" || strings.ContainsRune(e.Target, 0)) {
			return fmt.Errorf("%s: invalid symbolic link", e.Path)
		}
	default:
		return fmt.Errorf("unknown entry type %q", e.Kind)
	}

	return nil
}
func validateParents(byPath map[string]*model.Entry) error {
	for name, e := range byPath {
		if parent := path.Dir(name); parent != "." && (byPath[parent] == nil || byPath[parent].Kind != "dir") {
			return fmt.Errorf("%s: missing directory parent", name)
		}
		if e.Kind == "hardlink" && (byPath[e.Target] == nil || byPath[e.Target].Kind != "file") {
			return fmt.Errorf("%s: invalid hard link to %q", name, e.Target)
		}
	}

	return nil
}

func scanSnapshots(ctx context.Context, s store.Store, v *vault.Vault, c *catalog, workers int, visit func(model.Snapshot) error) error {
	ids, err := objectIDs(ctx, s, "commits/")
	if err != nil {
		return err
	}
	return scanSnapshotIDs(ctx, s, v, c, workers, ids, visit)
}

func scanSnapshotIDs(ctx context.Context, s store.Store, v *vault.Vault, c *catalog, workers int, ids []string, visit func(model.Snapshot) error) error {
	// A manifest may be as large as 512 MiB, so cap concurrent manifests
	// separately from the pack and index worker limit.
	return parallel.Each(ctx, min(workers, 2), len(ids), func(ctx context.Context, i int) (model.Snapshot, error) {
		id := ids[i]
		snap, err := engine.ReadSnapshot(ctx, s, v, id)
		if err != nil {
			return snap, fmt.Errorf("snapshot %s: %w", id, err)
		}
		if _, err = c.validateEntries(snap); err != nil {
			return snap, fmt.Errorf("snapshot %s: %w", id, err)
		}
		return snap, nil
	}, func(_ int, snap model.Snapshot) error {
		if visit != nil {
			return visit(snap)
		}
		return nil
	})
}

const healthKey = "health/integrity-failure"

func failIntegrity(ctx context.Context, s store.Store, v *vault.Vault, cause error) error {
	if ctx.Err() != nil || store.Operational(cause) || store.IsReadOnly(s) {
		return cause
	}
	b, err := v.Seal(healthKey, []byte(cause.Error()))
	if err == nil {
		err = s.PutNew(ctx, healthKey, b)
	}
	if err != nil && !errors.Is(err, store.ErrExists) {
		return errors.Join(cause, fmt.Errorf("record integrity failure: %w", err))
	}
	return cause
}

func latched(ctx context.Context, s store.Store) (bool, error) {
	_, err := s.Get(ctx, healthKey)
	if errors.Is(err, store.ErrNotFound) {
		// If power failed between saving a missing-snapshot witness and the
		// general health flag, this witness still blocks deletion.
		keys, err := s.List(ctx, missingPrefix)
		return len(keys) > 0, err
	}
	return err == nil, err
}

func sortedKeys[T any](m map[string]T) []string { return slices.Sorted(maps.Keys(m)) }
