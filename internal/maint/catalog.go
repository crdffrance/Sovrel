// Package maint restores and verifies immutable snapshots and reclaims unused data.
// All operations run under the repository lock acquired by the caller.
package maint

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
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
	packs  []string
	index  map[string]map[string]int64
	chunks map[string]location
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
	return catalogFromIDs(ctx, s, v, workers, packs, indices)
}

func catalogFromIDs(ctx context.Context, s store.Store, v *vault.Vault, workers int, packs, indices []string) (*catalog, error) {
	c := &catalog{packs: packs, index: make(map[string]map[string]int64), chunks: make(map[string]location)}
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
	var chunks []string
	for _, entry := range snap.Entries {
		if entry.Kind == "file" {
			chunks = append(chunks, entry.Chunks...)
		}
	}
	hints := make(map[string]string)
	if len(snap.Packs) > 0 {
		for _, entry := range snap.Entries {
			for i, id := range entry.Chunks {
				if i >= len(entry.PackRefs) || uint64(entry.PackRefs[i]) >= uint64(len(snap.Packs)) {
					return nil, errors.New("invalid pack hint")
				}
				pack := snap.Packs[entry.PackRefs[i]]
				if len(pack) != 64 {
					return nil, errors.New("invalid hinted pack")
				}
				if _, err := hex.DecodeString(pack); err != nil {
					return nil, err
				}
				hints[id] = pack
			}
		}
	} else {
		if cacheDir == "" {
			return nil, errors.New("no local pack hints")
		}
		var err error
		hints, err = engine.CachedChunkPacks(ctx, cacheDir, v, chunks)
		if err != nil {
			return nil, err
		}
	}
	packs := make(map[string]bool)
	for _, pack := range hints {
		packs[pack] = true
	}
	ids := slices.Sorted(maps.Keys(packs))
	c := &catalog{packs: ids, index: make(map[string]map[string]int64, len(ids)), chunks: make(map[string]location, len(hints))}
	if err := parallel.Each(ctx, workers, len(ids), func(ctx context.Context, i int) (map[string]int64, error) {
		return engine.ReadIndex(ctx, s, v, ids[i])
	}, func(i int, index map[string]int64) error {
		c.index[ids[i]] = index
		return nil
	}); err != nil {
		return nil, err
	}
	for chunk, pack := range hints {
		size, ok := c.index[pack][chunk]
		if !ok || size <= 0 {
			return nil, fmt.Errorf("cached chunk location is stale")
		}
		c.chunks[chunk] = location{pack: pack, size: size}
	}
	return c, nil
}

func (c *catalog) readPack(ctx context.Context, s store.Store, v *vault.Vault, id string) (map[string][]byte, error) {
	data, err := engine.ReadPack(ctx, s, v, id)
	if err != nil {
		return nil, fmt.Errorf("read pack %s: %w", id, err)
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
		if !validPath(e.Path) || byPath[e.Path] != nil {
			return nil, fmt.Errorf("invalid or duplicate archive path %q", e.Path)
		}
		byPath[e.Path] = e
		switch e.Kind {
		case "file":
			var size int64
			for _, chunk := range e.Chunks {
				loc, ok := c.chunks[chunk]
				if !ok {
					return nil, fmt.Errorf("%s: missing chunk %s", e.Path, chunk)
				}
				if loc.size > math.MaxInt64-size {
					return nil, errors.New("invalid reconstructed size")
				}
				size += loc.size
			}
			if size != e.Size {
				return nil, fmt.Errorf("%s: expected %d bytes, index contains %d", e.Path, e.Size, size)
			}
		case "dir", "hardlink", "symlink":
			if len(e.Chunks) != 0 {
				return nil, fmt.Errorf("%s: unexpected chunk references", e.Path)
			}
			if e.Kind == "symlink" && (e.Target == "" || strings.ContainsRune(e.Target, 0)) {
				return nil, fmt.Errorf("%s: invalid symbolic link", e.Path)
			}
		default:
			return nil, fmt.Errorf("unknown entry type %q", e.Kind)
		}
	}
	for name, e := range byPath {
		if parent := path.Dir(name); parent != "." && (byPath[parent] == nil || byPath[parent].Kind != "dir") {
			return nil, fmt.Errorf("%s: missing directory parent", name)
		}
		if e.Kind == "hardlink" && (byPath[e.Target] == nil || byPath[e.Target].Kind != "file") {
			return nil, fmt.Errorf("%s: invalid hard link to %q", name, e.Target)
		}
	}
	return byPath, nil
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
