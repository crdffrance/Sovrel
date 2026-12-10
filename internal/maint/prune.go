package maint

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	workers := parallel.DefaultWorkers
	if len(workerLimit) > 0 {
		workers = workerLimit[0]
	}
	if host == "" {
		return errors.New("retention requires a host identity")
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
	now := time.Now().UTC()
	latest := make(map[string]model.Snapshot)
	latestComplete := make(map[string]model.Snapshot)
	var expires []string
	commits := make(map[string]bool)
	live := make(map[string]bool)
	// First determine which generation to retain for every configured job.
	// Retain only chunk references in memory, never all full manifests.
	type candidate struct{ id, job string }
	var candidates []candidate
	rememberLatest := func(points map[string]model.Snapshot, snap model.Snapshot) {
		old := points[snap.Job]
		if snap.Created.After(old.Created) || (snap.Created.Equal(old.Created) && snap.ID > old.ID) {
			snap.Entries = nil
			points[snap.Job] = snap
		}
	}
	err = scanSnapshots(ctx, s, v, c, workers, func(snap model.Snapshot) error {
		commits[snap.ID] = true
		days := retention[snap.Job]
		if days < 0 || days > 36500 {
			return fmt.Errorf("invalid retention for %s", snap.Job)
		}
		configured := snap.Host == host && days > 0
		if configured {
			rememberLatest(latest, snap)
			if snap.OmittedEntries() == 0 {
				rememberLatest(latestComplete, snap)
			}
		}
		if configured && snap.Created.Before(now.AddDate(0, 0, -days)) {
			// Load its chunk references again only if this point is retained.
			candidates = append(candidates, candidate{id: snap.ID, job: snap.Job})
			return nil
		}
		for _, entry := range snap.Entries {
			for _, id := range entry.Chunks {
				live[id] = true
			}
		}
		return nil
	})
	if err != nil {
		return failIntegrity(ctx, s, v, err)
	}
	for _, job := range sortedKeys(latest) {
		snapshot := latest[job]
		cutoff := now.AddDate(0, 0, -retention[job])
		if snapshot.Created.Before(cutoff) {
			if _, err := fmt.Fprintf(w, "stale source %s/%s: retaining its last successful snapshot %s from %s\n", host, job, snapshot.ID, snapshot.Created.UTC().Format(time.RFC3339)); err != nil {
				return err
			}
		}
		if complete := latestComplete[job]; complete.ID != "" && complete.ID != snapshot.ID && complete.Created.Before(cutoff) {
			if _, err := fmt.Fprintf(w, "partial source %s/%s: retaining its last complete snapshot %s from %s\n", host, job, complete.ID, complete.Created.UTC().Format(time.RFC3339)); err != nil {
				return err
			}
		}
	}
	var retained []candidate
	for _, candidate := range candidates {
		if latest[candidate.job].ID != candidate.id && latestComplete[candidate.job].ID != candidate.id {
			expires = append(expires, candidate.id)
			continue
		}
		retained = append(retained, candidate)
	}
	err = parallel.Each(ctx, min(workers, 2), len(retained), func(ctx context.Context, i int) (model.Snapshot, error) {
		return engine.ReadSnapshot(ctx, s, v, retained[i].id)
	}, func(_ int, snap model.Snapshot) error {
		for _, entry := range snap.Entries {
			for _, id := range entry.Chunks {
				live[id] = true
			}
		}
		return nil
	})
	if err != nil {
		return failIntegrity(ctx, s, v, err)
	}
	// Detached manifests with no durable expiration intent may belong to a lost
	// commit. Protect their blocks even when no cached history is available.
	pending, retiring, err := detached(ctx, s, v, c, commits, workers, func(snap model.Snapshot) {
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
	for _, id := range expires {
		if _, err := fmt.Fprintf(w, "expire snapshot %s\n", id); err != nil {
			return err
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
