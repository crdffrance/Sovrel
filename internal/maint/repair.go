package maint

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// Keep digests, not pack contents, between validation and conditional writes.
type replacement struct {
	missing       bool
	before, after [32]byte
}

type repairView struct {
	store.Store
	source  store.Store
	vault   *vault.Vault
	mu      sync.Mutex
	changes map[string]replacement
}

func (r *repairView) Get(ctx context.Context, key string) ([]byte, error) {
	raw, err := r.Store.Get(ctx, key)
	kind, _, _ := strings.Cut(key, "/")
	switch kind {
	case "packs", "indexes", "pages", "snapshots", "commits":
	default:
		return raw, err
	}
	missing := errors.Is(err, store.ErrNotFound)
	if !missing {
		if err != nil {
			return nil, err
		}
		if _, err = r.vault.Open(key, raw); err == nil {
			return raw, nil
		}
	}
	good, err := r.source.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("read second copy of %s: %w", key, err)
	}
	if _, err = r.vault.Open(key, good); err != nil {
		return nil, fmt.Errorf("second copy failed authentication for %s: %w", key, err)
	}
	rec := replacement{missing, sha256.Sum256(raw), sha256.Sum256(good)}
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.changes[key]; ok && old != rec {
		return nil, fmt.Errorf("%s changed during repair scan", key)
	}
	r.changes[key] = rec
	return good, nil
}

// Never import the replica's commit list. It retains expired snapshots and
// may contain a commit which was never successfully published on the primary.
func repairCommits(ctx context.Context, s store.Store, v *vault.Vault, dir string) ([]string, error) {
	ids, err := objectIDs(ctx, s, "commits/")
	if err != nil {
		return nil, err
	}
	state, err := loadCycle(dir, v)
	if err != nil {
		return nil, err
	}
	lost, err := objectIDs(ctx, s, missingPrefix)
	if err != nil {
		return nil, err
	}
	if state.Committed == nil {
		state.Committed = map[string]bool{}
	}
	for _, id := range lost {
		if err := readIDRecord(ctx, s, v, missingPrefix, id); err != nil {
			return nil, err
		}
		state.Committed[id] = true
	}
	live := map[string]bool{}
	for _, id := range ids {
		live[id] = true
	}
next:
	for id := range state.Committed {
		if live[id] {
			continue
		}
		for _, prefix := range []string{"expired/", "retiring/"} {
			err := readIDRecord(ctx, s, v, prefix, id)
			if err == nil {
				continue next
			}
			if !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
		}
		live[id] = true
	}
	if len(live) == 0 {
		return nil, errors.New("no committed history on primary; restore from the second copy instead")
	}
	return sortedKeys(live), nil
}

func (r *repairView) inspect(ctx context.Context, dir string, workers int, progress func(int, int)) error {
	ids, err := repairCommits(ctx, r.Store, r.vault, dir)
	if err != nil {
		return err
	}
	packs, err := objectIDs(ctx, r.Store, "packs/")
	if err != nil {
		return err
	}
	indexes, err := objectIDs(ctx, r.Store, "indexes/")
	if err != nil {
		return err
	}
	// A primary index is evidence for its pack, even if the pack disappeared.
	packs = slices.Concat(packs, indexes)
	slices.Sort(packs)
	c, err := catalogFromIDs(ctx, r, r.vault, workers, slices.Compact(packs), indexes)
	if err != nil {
		return err
	}
	// If an index and pack both disappeared, only reintroduce locations
	// needed by a retained, authenticated snapshot (including legacy manifests).
	var available []string
	for _, id := range ids {
		snap, err := engine.ReadSnapshot(ctx, r, r.vault, id)
		if err != nil {
			return err
		}
		missing := map[string]bool{}
		for _, e := range snap.Entries {
			for _, chunk := range e.Chunks {
				if _, ok := c.chunks[chunk]; !ok {
					missing[chunk] = true
				}
			}
		}
		if len(missing) > 0 {
			if available == nil {
				available, err = objectIDs(ctx, r.source, "indexes/")
				if err != nil {
					return err
				}
			}
			for _, pack := range available {
				if len(missing) == 0 {
					break
				}
				if c.index[pack] != nil {
					continue
				}
				entries, err := engine.ReadIndex(ctx, r.source, r.vault, pack)
				if err != nil {
					return err
				}
				needed := false
				for chunk := range entries {
					if missing[chunk] {
						needed = true
						break
					}
				}
				if !needed {
					continue
				}
				idx, err := engine.ReadIndex(ctx, r, r.vault, pack)
				if err != nil {
					return err
				}
				c.index[pack] = idx
				c.packs = append(c.packs, pack)
				for chunk, size := range idx {
					if old, ok := c.chunks[chunk]; ok && old.size != size {
						return fmt.Errorf("conflicting sizes for chunk %s", chunk)
					}
					c.chunks[chunk] = location{pack, size}
					delete(missing, chunk)
				}
			}
		}
		if _, err := c.validateEntries(snap); err != nil {
			return fmt.Errorf("cannot reconstruct snapshot %s: %w", id, err)
		}
	}
	slices.Sort(c.packs)
	c.packs = slices.Compact(c.packs)
	return parallel.Each(ctx, workers, len(c.packs), func(ctx context.Context, i int) (struct{}, error) {
		_, err := c.readPack(ctx, r, r.vault, c.packs[i])
		return struct{}{}, err
	}, func(i int, _ struct{}) error {
		if progress != nil {
			progress(i+1, len(c.packs))
		}
		return nil
	})
}

// Repair expects an exclusive primary lock and a read-only secondary.
// A complete verify on the primary must follow application to clear the latch.
func Repair(ctx context.Context, primary store.CASStore, source store.Store, v *vault.Vault, dir string, workers int, apply bool, guard func() error, progress func(int, int)) (int, error) {
	if err := vault.Validate(ctx, primary, v); err != nil {
		return 0, err
	}
	if err := vault.Validate(ctx, source, v); err != nil {
		return 0, err
	}
	r := &repairView{Store: primary, source: source, vault: v, changes: make(map[string]replacement)}
	if err := r.inspect(ctx, dir, workers, progress); err != nil {
		return 0, err
	}
	if !apply {
		return len(r.changes), nil
	}
	if guard == nil {
		return 0, errors.New("repair requires a repository lock check")
	}
	count := 0
	keys := sortedKeys(r.changes)
	for _, prefix := range []string{"packs/", "indexes/", "pages/", "snapshots/", "commits/"} {
		for _, key := range keys {
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			change := r.changes[key]
			data, err := source.Get(ctx, key)
			if err != nil {
				return count, err
			}
			if sha256.Sum256(data) != change.after {
				return count, fmt.Errorf("second copy changed during repair: %s", key)
			}
			if err := guard(); err != nil {
				return count, err
			}
			if change.missing {
				err = primary.PutNew(ctx, key, data)
			} else {
				var old []byte
				old, err = primary.Get(ctx, key)
				if err == nil {
					if sha256.Sum256(old) != change.before {
						return count, fmt.Errorf("primary changed during repair: %s", key)
					}
					err = primary.Replace(ctx, key, old, data)
				}
			}
			if err != nil {
				return count, fmt.Errorf("repair %s: %w", key, err)
			}
			actual, err := primary.Get(ctx, key)
			if err != nil {
				return count, err
			}
			if !bytes.Equal(actual, data) {
				return count, fmt.Errorf("read-back mismatch for %s", key)
			}
			count++
		}
	}
	return count, nil
}
