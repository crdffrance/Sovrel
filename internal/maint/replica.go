package maint

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// VerifyReplica checks an append-only replica without writing health records or
// taking a lock on the primary. Capture commits first, then indexes, then packs
// so concurrent appends cannot produce a reference to an unlisted object.
func VerifyReplica(ctx context.Context, s store.Store, v *vault.Vault, expected string, workers int) (snapshots, packs int, err error) {
	ids, err := objectIDs(ctx, s, "commits/")
	if err != nil {
		return 0, 0, err
	}
	if expected != "" && !slices.Contains(ids, expected) {
		return 0, 0, fmt.Errorf("expected snapshot %q is missing from the replica", expected)
	}
	if len(ids) == 0 {
		return 0, 0, errors.New("replica has no committed snapshots")
	}
	indexIDs, err := objectIDs(ctx, s, "indexes/")
	if err != nil {
		return 0, 0, err
	}
	packIDs, err := objectIDs(ctx, s, "packs/")
	if err != nil {
		return 0, 0, err
	}
	c, err := catalogFromIDs(ctx, s, v, workers, packIDs, indexIDs)
	if err != nil {
		return 0, 0, err
	}
	if err := scanSnapshotIDs(ctx, s, v, c, workers, ids, nil); err != nil {
		return 0, 0, err
	}
	err = parallel.Each(ctx, workers, len(c.packs), func(ctx context.Context, i int) (struct{}, error) {
		_, err := c.readPack(ctx, s, v, c.packs[i])
		return struct{}{}, err
	}, func(_ int, _ struct{}) error { return nil })
	if err != nil {
		return 0, 0, err
	}
	return len(ids), len(c.packs), nil
}
