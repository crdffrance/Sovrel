package maint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type replacementReadError struct{ error }

// Prune expires snapshots only for configured jobs on this host. Content is
// traced across every host and job in the repository under the same lock.
func Prune(ctx context.Context, s store.Store, v *vault.Vault, host string, retention map[string]int, apply bool, w io.Writer, workerLimit ...int) error {
	return PruneWithPolicy(ctx, s, v, host, RetentionPolicy{Days: retention}, apply, w, workerLimit...)
}

// PruneWithPolicy plans snapshot retention and reclaims packs under the caller's lock.
func PruneWithPolicy(ctx context.Context, s store.Store, v *vault.Vault, host string, policy RetentionPolicy, apply bool, w io.Writer, workerLimit ...int) error {
	workers := parallel.DefaultWorkers
	if len(workerLimit) > 0 {
		workers = workerLimit[0]
	}
	if host == "" {
		return errors.New("retention requires a host identity")
	}
	selection, err := newRetentionSelection(policy, time.Now())
	if err != nil {
		return err
	}
	bad, err := latched(ctx, s)
	if err != nil {
		return err
	}
	if bad {
		return errors.New("purge suspended after integrity failure; repair and run verify --full")
	}
	c, err := readCatalog(ctx, s, v, workers)
	if err != nil {
		return failIntegrity(ctx, s, v, err)
	}
	var hold string
	commits := make(map[string]bool)
	live := make(map[string]bool)
	livePages := make(map[string]bool)
	markLive := func(snap model.Snapshot) {
		for _, id := range snap.Pages {
			livePages[id] = true
		}
		for _, entry := range snap.Entries {
			for _, id := range entry.Chunks {
				live[id] = true
			}
		}
	}
	err = scanSnapshots(ctx, s, v, c, workers, func(snap model.Snapshot) error {
		if snap.Host == host && snap.ChangeAlert != "" && !slices.Contains(policy.Reviewed, snap.ID) {
			hold = snap.ID
		}
		commits[snap.ID] = true
		if selection.observe(host, snap) {
			markLive(snap)
		}
		return nil
	})
	if err != nil {
		return failIntegrity(ctx, s, v, err)
	}
	if hold != "" {
		msg := fmt.Sprintf("Cleanup paused for unusual changes in snapshot %s. Inspect the changes before running sovrel retention acknowledge %s", hold, hold)
		if apply {
			return errors.New(msg)
		}
		_, err := fmt.Fprintln(w, msg)
		return err
	}
	retained, expires, err := selection.decide(w, apply)
	if err != nil {
		return err
	}
	// Load only the retained candidates a second time to count their chunks.
	err = parallel.Each(ctx, min(workers, 2), len(retained), func(ctx context.Context, i int) (model.Snapshot, error) {
		return engine.ReadSnapshot(ctx, s, v, retained[i])
	}, func(_ int, snap model.Snapshot) error {
		markLive(snap)
		return nil
	})
	if err != nil {
		return failIntegrity(ctx, s, v, err)
	}
	// Detached manifests with no durable expiration intent may belong to a lost
	// commit. Protect their blocks even when no cached history is available.
	pending, retiring, err := detached(ctx, s, v, c, commits, workers, func(snap model.Snapshot) {
		for _, id := range snap.Pages {
			livePages[id] = true
		}
		for _, entry := range snap.Entries {
			for _, id := range entry.Chunks {
				live[id] = true
			}
		}
	})
	if err != nil {
		return failIntegrity(ctx, s, v, err)
	}
	for _, id := range sortedKeys(pending) {
		if _, err := fmt.Fprintf(w, "preserve unpublished manifest %s\n", id); err != nil {
			return err
		}
	}
	// Keep every entirely live pack. A mixed pack can be dropped only after
	// all of its still-needed chunks are available in verified replacement packs.
	healthy := make(map[string]bool)
	alternate := make(map[string]string)
	checked := make(map[string]bool)
	retire := make(map[string]bool)
	for _, id := range c.packs {
		idx := c.index[id]
		allLive := len(idx) > 0
		for chunk := range idx {
			if !live[chunk] {
				allLive = false
				break
			}
		}
		if allLive {
			for chunk := range idx {
				healthy[chunk] = true
				alternate[chunk] = id
			}
		} else {
			retire[id] = true
		}
	}
	type replacement struct {
		id     string
		needed []string
	}
	var replacements []replacement
	reserved := make(map[string]bool)
	for _, id := range sortedKeys(retire) {
		var needed []string
		for chunk := range c.index[id] {
			if !live[chunk] {
				continue
			}
			if !healthy[chunk] && !reserved[chunk] {
				needed = append(needed, chunk)
				reserved[chunk] = true
				continue
			}
			// When dropping a redundant live copy, confirm that the alternative
			// pack is readable now; index metadata alone cannot detect bit rot.
			if other := alternate[chunk]; apply && other != "" {
				checked[other] = true
			}
		}
		if _, err := fmt.Fprintf(w, "retire pack %s, preserve %d unique live chunks\n", id, len(needed)); err != nil {
			return err
		}
		if len(needed) > 0 {
			replacements = append(replacements, replacement{id: id, needed: needed})
		}
	}
	if apply {
		alternatives := sortedKeys(checked)
		if err := parallel.Each(ctx, workers, len(alternatives), func(ctx context.Context, i int) (string, error) {
			id := alternatives[i]
			_, err := c.readPack(ctx, s, v, id)
			return id, err
		}, func(_ int, _ string) error { return nil }); err != nil {
			return failIntegrity(ctx, s, v, err)
		}
		err := parallel.Each(ctx, workers, len(replacements), func(ctx context.Context, i int) (string, error) {
			plan := replacements[i]
			data, err := c.readPack(ctx, s, v, plan.id)
			if err != nil {
				return "", replacementReadError{err}
			}
			keep := make(map[string][]byte, len(plan.needed))
			for _, chunk := range plan.needed {
				keep[chunk] = data[chunk]
			}
			id, err := engine.WritePack(ctx, s, v, keep)
			if err != nil {
				return "", fmt.Errorf("verify replacement for %s: %w", plan.id, err)
			}
			return id, nil
		}, func(_ int, id string) error {
			// The same immutable pack may already exist as a previous orphan.
			delete(retire, id)
			return nil
		})
		if err != nil {
			var readErr replacementReadError
			if errors.As(err, &readErr) {
				return failIntegrity(ctx, s, v, err)
			}
			return err
		}
	}
	for chunk := range reserved {
		healthy[chunk] = true
	}
	for chunk := range live {
		if !healthy[chunk] {
			return failIntegrity(ctx, s, v, fmt.Errorf("cannot preserve chunk %s", chunk))
		}
	}
	if _, err := fmt.Fprintf(w, "expired_snapshots=%d unpublished_manifests=%d retired_packs=%d apply=%t\n", len(expires), len(pending), len(retire), apply); err != nil {
		return err
	}
	if !apply {
		return nil
	}
	// Remove visibility first. If interrupted after any deletion, all remaining
	// visible snapshots have complete data and an index for every referenced pack.
	for _, id := range expires {
		if !retiring[id] {
			if err := markID(ctx, s, v, "retiring/", id); err != nil {
				return err
			}
		}
		retiring[id] = true
		if err := s.Delete(ctx, "commits/"+id); err != nil {
			return err
		}
		delete(commits, id)
	}
	for _, id := range sortedKeys(retiring) {
		// If policy changed after an interruption, a still-committed snapshot
		// is retained and its now-obsolete intent is simply cancelled.
		if !commits[id] {
			// Publish and read back a durable receipt before removing the
			// temporary intent. Other verifiers may return months later.
			if err := markID(ctx, s, v, "expired/", id); err != nil {
				return err
			}
			if err := s.Delete(ctx, "snapshots/"+id); err != nil {
				return err
			}
		}
		if err := s.Delete(ctx, "retiring/"+id); err != nil {
			return err
		}
	}
	// Only after expired headers are gone can we reclaim pages, including
	// unpublished ones left by interrupted backups.
	pages, err := objectIDs(ctx, s, "pages/")
	if err != nil {
		return err
	}
	for _, id := range pages {
		if !livePages[id] {
			if err := s.Delete(ctx, "pages/"+id); err != nil {
				return err
			}
		}
	}
	ids := sortedKeys(retire)
	return parallel.Each(ctx, workers, len(ids), func(ctx context.Context, i int) (string, error) {
		id := ids[i]
		if _, indexed := c.index[id]; indexed {
			if err := s.Delete(ctx, "indexes/"+id); err != nil {
				return id, err
			}
		}
		return id, s.Delete(ctx, "packs/"+id)
	}, func(_ int, _ string) error { return nil })
}
