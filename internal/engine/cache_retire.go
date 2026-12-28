package engine

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// Limit repeated WAL rewrites for small packs. Large or slow batches
// hit the independent row or time limit first.
const retirementPackLimit = 32 << 10

// Reconcile only the local lookup tables. Keep each pack marker and all
// its chunk references in one transaction. On restart a fresh store listing
// identifies the remaining stale packs, including any interrupted batch.
// This runs before imports, hint writes or source scanning.
func (c *cache) retirePacks(ctx context.Context, stale []string, rebuild bool, report func(int, int)) error {
	if report != nil {
		report(0, len(stale))
	}
	if rebuild {
		// Unqualified deletes let SQLite clear these four B-trees in one
		// transaction. Preserve file hints, change tracking and history.
		if _, err := c.tx.ExecContext(ctx, "DELETE FROM packed; DELETE FROM pack_keys; DELETE FROM chunks; DELETE FROM packs;"); err != nil {
			return fmt.Errorf("reset retired pack lookups: %w", err)
		}
		c.unsavedPacks = len(stale)
		if err := c.checkpoint(ctx); err != nil {
			return err
		}
		if report != nil {
			report(len(stale), len(stale))
		}
		return ctx.Err()
	}
	slices.Sort(stale)
	const maxBatch = 256

	batch := 32
	var args [maxBatch]any
	var pending, rows int
	for done := 0; done < len(stale); {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(batch, len(stale)-done, retirementPackLimit-pending)
		for i, id := range stale[done : done+n] {
			args[i] = id
		}
		changed, err := c.retireBatch(ctx, args[:n])
		if err != nil {
			return fmt.Errorf("update local pack cache: %w", err)
		}
		done += n
		pending += n
		rows += changed
		// Small packs benefit from fewer statements. Reduce the size of the
		// next batch when a single statement touched many random pages.
		if changed > 8192 {
			batch = max(1, batch/2)
		} else if changed < 2048 {
			batch = min(maxBatch, batch*2)
		}
		if done == len(stale) || pending >= retirementPackLimit || rows >= checkpointChunks || time.Since(c.lastCheckpoint) >= 15*time.Second {
			c.unsavedPacks = pending
			if err := c.checkpoint(ctx); err != nil {
				return err
			}
			pending, rows = 0, 0
			if report != nil {
				report(done, len(stale))
			}
		}
	}
	return ctx.Err()
}

func (c *cache) retireBatch(ctx context.Context, ids []any) (int, error) {
	// Only placeholders enter the SQL. Both representations can coexist on
	// an upgraded cache, even for the same pack.
	in := "(" + placeholders(len(ids)) + ")"
	changed := 0
	exec := func(query string) error {
		r, err := c.tx.ExecContext(ctx, query, ids...)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		changed += int(n)
		return err
	}
	if c.packed {
		if err := exec("DELETE FROM packed WHERE n IN (SELECT n FROM pack_keys WHERE pack IN " + in + ")"); err != nil {
			return 0, err
		}
		if err := exec("DELETE FROM pack_keys WHERE pack IN " + in); err != nil {
			return 0, err
		}
	}
	if c.textIndex {
		if err := exec("DELETE FROM chunks WHERE pack IN " + in); err != nil {
			return 0, err
		}
		if err := exec("DELETE FROM packs WHERE id IN " + in); err != nil {
			return 0, err
		}
	}
	return changed, nil
}
