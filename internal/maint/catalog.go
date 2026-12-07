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

func readCatalog(ctx context.Context, s store.Store, v *vault.Vault) (*catalog, error) {
	packs, err := objectIDs(ctx, s, "packs/")
	if err != nil {
		return nil, err
	}
	indices, err := objectIDs(ctx, s, "indexes/")
	if err != nil {
		return nil, err
	}
	c := &catalog{packs: packs, index: make(map[string]map[string]int64), chunks: make(map[string]location)}
	for _, id := range indices {
		if _, ok := slices.BinarySearch(packs, id); !ok {
			return nil, fmt.Errorf("index %s refers to an absent pack", id)
		}
		m, err := engine.ReadIndex(ctx, s, v, id)
		if err != nil {
			return nil, fmt.Errorf("index %s: %w", id, err)
		}
		c.index[id] = m
		for chunk, size := range m {
			if old, ok := c.chunks[chunk]; ok && old.size != size {
				return nil, fmt.Errorf("conflicting sizes for chunk %s", chunk)
			}
			c.chunks[chunk] = location{id, size}
		}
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

func scanSnapshots(ctx context.Context, s store.Store, v *vault.Vault, c *catalog, visit func(model.Snapshot) error) error {
	ids, err := objectIDs(ctx, s, "commits/")
	if err != nil {
		return err
	}
	for _, id := range ids {
		snap, err := engine.ReadSnapshot(ctx, s, v, id)
		if err != nil {
			return fmt.Errorf("snapshot %s: %w", id, err)
		}
		if _, err = c.validateEntries(snap); err != nil {
			return fmt.Errorf("snapshot %s: %w", id, err)
		}
		if visit != nil {
			if err := visit(snap); err != nil {
				return err
			}
		}
	}
	return nil
}

const healthKey = "health/integrity-failure"

func failIntegrity(ctx context.Context, s store.Store, v *vault.Vault, cause error) error {
	if ctx.Err() != nil {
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
