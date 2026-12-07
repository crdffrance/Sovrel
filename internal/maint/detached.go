package maint

import (
	"context"
	"errors"
	"fmt"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// A missing commit can mean either an interrupted publication or a lost
// commit object. Never destroy the underlying archive based on that absence.
// A purge persists a small authenticated intent before its own deletions; this
// distinguishes those resumable deletions from accidental disappearance.
func detached(ctx context.Context, s store.Store, v *vault.Vault, c *catalog, committed map[string]bool, visit func(model.Snapshot)) (pending, retiring map[string]bool, err error) {
	retiring = make(map[string]bool)
	ids, err := objectIDs(ctx, s, "retiring/")
	if err != nil {
		return nil, nil, err
	}
	for _, id := range ids {
		if err := readIDRecord(ctx, s, v, "retiring/", id); err != nil {
			return nil, nil, err
		}
		retiring[id] = true
	}
	ids, err = objectIDs(ctx, s, "snapshots/")
	if err != nil {
		return nil, nil, err
	}
	pending = make(map[string]bool)
	for _, id := range ids {
		if committed[id] || retiring[id] {
			continue
		}
		snap, err := engine.ReadManifest(ctx, s, v, id)
		if err != nil {
			return nil, nil, err
		}
		if _, err := c.validateEntries(snap); err != nil {
			return nil, nil, err
		}
		pending[id] = true
		if visit != nil {
			visit(snap)
		}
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
func checkHistory(ctx context.Context, s store.Store, v *vault.Vault, previous, current, retiring map[string]bool, full bool) ([]string, error) {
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
		for _, id := range witnesses {
			if err := readIDRecord(ctx, s, v, missingPrefix, id); err != nil {
				return nil, err
			}
			wanted[id] = true
		}
	}
	var lost []string
	for _, id := range sortedKeys(wanted) {
		if current[id] || retiring[id] {
			continue
		}
		err := readIDRecord(ctx, s, v, "expired/", id)
		if err == nil {
			continue
		}
		if e := markID(ctx, s, v, missingPrefix, id); e != nil {
			return nil, errors.Join(err, e)
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		lost = append(lost, id)
	}
	if len(lost) > 0 {
		return nil, fmt.Errorf("%d previously verified snapshot(s) disappeared without an authenticated expiration, including %s", len(lost), lost[0])
	}
	return witnesses, nil
}
