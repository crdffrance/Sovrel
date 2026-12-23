package engine

import (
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

func (c *cache) registerDense(ctx context.Context, id string, index map[string]int64) error {
	if _, err := c.tx.ExecContext(ctx, "INSERT OR IGNORE INTO pack_keys(pack) VALUES(?)", id); err != nil {
		return err
	}
	var num int64
	if err := c.tx.QueryRowContext(ctx, "SELECT n FROM pack_keys WHERE pack=?", id).Scan(&num); err != nil {
		return err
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
	rows, err := c.tx.QueryContext(ctx, "SELECT lower(hex(p.id)),min(k.pack) FROM packed p JOIN pack_keys k ON k.n=p.n WHERE p.id IN ("+names+") GROUP BY p.id", args...)
	if err != nil {
		return err
	}
	if err = scanLocations(rows, result); err != nil {
		return err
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
