package maint

import (
	"context"
	"errors"
	"fmt"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// A missing commit can mean either an interrupted publication or a lost
// commit object. Never destroy the underlying archive based on that absence.
// A purge persists a small authenticated intent before its own deletions; this
// distinguishes those resumable deletions from accidental disappearance.
func detached(ctx context.Context, s store.Store, v *vault.Vault, c *catalog, committed map[string]bool, workers int, visit func(model.Snapshot)) (pending, retiring map[string]bool, err error) {
	retiring = make(map[string]bool)
	ids, err := objectIDs(ctx, s, "retiring/")
	if err != nil {
		return nil, nil, err
	}
	if err = parallel.Each(ctx, workers, len(ids), func(ctx context.Context, i int) (string, error) {
		id := ids[i]
		return id, readIDRecord(ctx, s, v, "retiring/", id)
	}, func(_ int, id string) error { retiring[id] = true; return nil }); err != nil {
		return nil, nil, err
	}
	ids, err = objectIDs(ctx, s, "snapshots/")
	if err != nil {
		return nil, nil, err
	}
	pending = make(map[string]bool)
	var missing []string
	for _, id := range ids {
		if !committed[id] && !retiring[id] {
			missing = append(missing, id)
		}
	}
	err = parallel.Each(ctx, min(workers, 2), len(missing), func(ctx context.Context, i int) (model.Snapshot, error) {
		id := missing[i]
		snap, err := engine.ReadManifest(ctx, s, v, id)
		if err != nil {
			return snap, err
		}
		if _, err := c.validateEntries(snap); err != nil {
			return snap, err
		}
		return snap, nil
	}, func(i int, snap model.Snapshot) error {
		id := missing[i]
		pending[id] = true
		if visit != nil {
			visit(snap)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return pending, retiring, nil
}

const missingPrefix = "health/missing-commits/"

// Bind both the object name and its payload; copying another snapshot's
// authenticated receipt cannot authorize the disappearance of this one.
func readIDRecord(ctx context.Context, s store.Store, v *vault.Vault, prefix, id string) error {
	key := prefix + id
	b, err := s.Get(ctx, key)
	if err != nil {
		return err
	}
	data, err := v.Open(key, b)
	if err != nil {
		return fmt.Errorf("invalid %s record for %s: %w", prefix, id, err)
	}
	if string(data) != id {
		return fmt.Errorf("wrong snapshot in record %s", key)
	}
	return nil
}

func markID(ctx context.Context, s store.Store, v *vault.Vault, prefix, id string) error {
	key := prefix + id
	sealed, err := v.Seal(key, []byte(id))
	if err != nil {
		return err
	}
	err = s.PutNew(ctx, key, sealed)
	if err != nil && !errors.Is(err, store.ErrExists) {
		return err
	}
	return readIDRecord(ctx, s, v, prefix, id)
}

// Local verifiers remember snapshots they have observed. On disappearance,
// consult just that ID's permanent expiration receipt. Retain the identity of
// an unresolved failure remotely until a full scan confirms its resolution,
// so a fresh verifier cannot dismiss another machine's known data loss.
func checkHistory(ctx context.Context, s store.Store, v *vault.Vault, previous, current, retiring map[string]bool, full bool, workers int, review *review) ([]string, error) {
	wanted := make(map[string]bool)
	for id := range previous {
		if !current[id] {
			wanted[id] = true
		}
	}
	var witnesses []string
	if full {
		var err error
		witnesses, err = objectIDs(ctx, s, missingPrefix)
		if err != nil {
			return nil, err
		}
		if err = parallel.Each(ctx, workers, len(witnesses), func(ctx context.Context, i int) (string, error) {
			id := witnesses[i]
			return id, readIDRecord(ctx, s, v, missingPrefix, id)
		}, func(_ int, id string) error { wanted[id] = true; return nil }); err != nil {
			return nil, err
		}
	}
	var lost []string
	var check []string
	for _, id := range sortedKeys(wanted) {
		if current[id] || retiring[id] {
			continue
		}
		check = append(check, id)
	}
	err := parallel.Each(ctx, workers, len(check), func(ctx context.Context, i int) (error, error) {
		return readIDRecord(ctx, s, v, "expired/", check[i]), nil
	}, func(i int, receiptErr error) error {
		if receiptErr == nil {
			return nil
		}
		id := check[i]
		if review == nil {
			if e := markID(ctx, s, v, missingPrefix, id); e != nil {
				return errors.Join(receiptErr, e)
			}
		}
		if !errors.Is(receiptErr, store.ErrNotFound) {
			return receiptErr
		}
		lost = append(lost, id)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if review != nil {
		return witnesses, review.prepare(v, lost, current)
	}
	if len(lost) > 0 {
		return nil, fmt.Errorf("%d previously verified snapshot(s) disappeared without an authenticated expiration, including %s", len(lost), lost[0])
	}
	return witnesses, nil
}
