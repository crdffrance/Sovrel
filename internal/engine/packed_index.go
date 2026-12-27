package engine

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Dense packs share one local ordinal. All 256 bits of each chunk key
// survive encoding. Keep legacy rows intact and never advertise a compact
// pack in the old packs table. On downgrade it can be imported from the
// authenticated repository without trusting an unknown local format.
const packedSchema = `
 CREATE TABLE IF NOT EXISTS pack_keys(n INTEGER PRIMARY KEY, pack TEXT NOT NULL UNIQUE);
 CREATE TABLE IF NOT EXISTS packed(id BLOB NOT NULL CHECK(length(id)=32), n INTEGER NOT NULL, PRIMARY KEY(id,n)) WITHOUT ROWID;
 CREATE INDEX IF NOT EXISTS packed_by_pack ON packed(n);`

func packedValues(n int) string {
	return "INSERT OR IGNORE INTO packed(n,id) VALUES " + strings.TrimSuffix(strings.Repeat("(?1,unhex(?)),", n), ",")
}

// Keep verified pending locations visible to both lookup paths until the
// checkpoint. The rows use the same full keys and integer pack numbers as
// main.packed. Sorting on the writer avoids building another SQLite B-tree
// and rebinding the hex strings. Both indexes remain in one SQL transaction.
type denseRow struct {
	key [32]byte
	n   int64
}
type denseStage struct {
	rows     []denseRow
	location map[[32]byte]string
}

func (d *denseStage) find(id string) string {
	k, ok := compactID(id)
	if !ok {
		return ""
	}
	return d.location[k]
}

func (c *cache) stageDense(ctx context.Context, pack string, n int64, index map[string]int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d := &c.denseStage
	// Do not let a caller importing a very long pack list grow this stage
	// beyond one checkpoint, even if it defers the actual transaction commit.
	if len(index) > maxItems {
		return fmt.Errorf("invalid dense pack length")
	}
	if len(d.rows)+len(index) > checkpointChunks {
		if err := c.flushDense(ctx); err != nil {
			return err
		}
	}
	if d.location == nil {
		d.location = make(map[[32]byte]string, len(index))
		d.rows = make([]denseRow, 0, len(index))
	}
	for id := range index {
		k, ok := compactID(id)
		if !ok {
			return fmt.Errorf("invalid chunk in dense index")
		}
		d.rows = append(d.rows, denseRow{k, n})
		if old := d.location[k]; old == "" || pack < old {
			d.location[k] = pack
		}
	}
	c.sortedPending = true
	c.packed = true
	return nil
}

func denseValues(n int) string {
	return "INSERT OR IGNORE INTO packed(id,n) VALUES " + strings.TrimSuffix(strings.Repeat("(?,?),", n), ",")
}

func (c *cache) flushDense(ctx context.Context) error {
	if !c.sortedPending {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	d := &c.denseStage
	slices.SortFunc(d.rows, func(a, b denseRow) int {
		if x := bytes.Compare(a.key[:], b.key[:]); x != 0 {
			return x
		}
		return cmp.Compare(a.n, b.n)
	})
	if c.sortedInsert == nil {
		stmt, err := c.tx.PrepareContext(ctx, denseValues(chunkBatch))
		if err != nil {
			return err
		}
		c.sortedInsert = stmt
	}
	args := make([]any, 0, chunkBatch*2)
	for batch := range slices.Chunk(d.rows, chunkBatch) {
		for i := range batch {
			args = append(args, batch[i].key[:], batch[i].n)
		}
		var err error
		if len(batch) == chunkBatch {
			_, err = c.sortedInsert.ExecContext(ctx, args...)
		} else {
			_, err = c.tx.ExecContext(ctx, denseValues(len(batch)), args...)
		}
		if err != nil {
			return err
		}
		args = args[:0]
	}
	if c.residentLimit < 1<<19 {
		*d = denseStage{}
	} else {
		d.rows = d.rows[:0]
		clear(d.location)
	}
	c.sortedPending = false
	return nil
}

func (c *cache) registerDense(ctx context.Context, id string, index map[string]int64) error {
	if _, err := c.tx.ExecContext(ctx, "INSERT OR IGNORE INTO pack_keys(pack) VALUES(?)", id); err != nil {
		return err
	}
	var num int64
	if err := c.tx.QueryRowContext(ctx, "SELECT n FROM pack_keys WHERE pack=?", id).Scan(&num); err != nil {
		return err
	}
	if c.streamFiles && (len(c.livePacks) >= 256 || c.cold && len(c.livePacks) >= 64) && c.residentLimit >= 1<<18 {
		return c.stageDense(ctx, id, num, index)
	}
	args := make([]any, 1, chunkBatch+1)
	args[0] = num
	for _, key := range slices.Sorted(maps.Keys(index)) {
		if !validID(key) {
			return fmt.Errorf("invalid chunk in dense index")
		}
		args = append(args, key)
		if len(args) == cap(args) {
			if _, err := c.denseInsert.ExecContext(ctx, args...); err != nil {
				return err
			}
			args = args[:1]
		}
	}
	if len(args) > 1 {
		if _, err := c.tx.ExecContext(ctx, packedValues(len(args)-1), args...); err != nil {
			return err
		}
	}
	c.packed = true
	return nil
}

func (c *cache) forgetDense(ctx context.Context, id string) error {
	if err := c.flushDense(ctx); err != nil {
		return err
	}
	if _, err := c.tx.ExecContext(ctx, "DELETE FROM packed WHERE n=(SELECT n FROM pack_keys WHERE pack=?)", id); err != nil {
		return err
	}
	_, err := c.tx.ExecContext(ctx, "DELETE FROM pack_keys WHERE pack=?", id)
	return err
}

func (c *cache) lookupPacks(ctx context.Context, args []any, result map[string]string) error {
	if !c.packed {
		return loadChunkPacks(ctx, c.tx, args, result)
	}
	names := strings.TrimSuffix(strings.Repeat("unhex(?),", len(args)), ",")
	query := "SELECT lower(hex(p.id)),min(k.pack) FROM packed p JOIN pack_keys k ON k.n=p.n WHERE p.id IN (" + names + ") GROUP BY p.id"
	rows, err := c.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if err = scanLocations(rows, result); err != nil {
		return err
	}
	if c.sortedPending {
		for _, a := range args {
			id := a.(string)
			if pack := c.denseStage.find(id); pack != "" && (result[id] == "" || pack < result[id]) {
				result[id] = pack
			}
		}
	}
	if !c.textIndex {
		return nil
	}
	missing := args[:0]
	for _, a := range args {
		if result[a.(string)] == "" {
			missing = append(missing, a)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return loadChunkPacks(ctx, c.tx, missing, result)
}

func scanLocations(rows *sql.Rows, result map[string]string) error {
	defer rows.Close()
	for rows.Next() {
		var id, pack string
		if err := rows.Scan(&id, &pack); err != nil {
			return err
		}
		if !validID(pack) {
			return fmt.Errorf("invalid cached pack ID")
		}
		result[id] = pack
	}
	return rows.Err()
}
