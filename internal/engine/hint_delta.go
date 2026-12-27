package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"

	"sovrel.local/sovrel/internal/vault"
)

// One bounded overlay per encrypted base. Keep the v1 base untouched so an
// older reader merely falls back to its normal file-stamp checks. A writer
// running an older binary can replace the base without updating the overlay.
const deltaRow = 1 + hintRecordBytes
const deltaMax = smallBatchSize * hintRecordBytes / 8

func hintDelta(base, raw []byte) []byte {
	if len(base) != len(raw) || len(base)%hintRecordBytes != 0 || len(base) > hintRecordBytes*smallBatchSize {
		return nil
	}
	var d []byte
	for i := 0; i < len(raw); i += hintRecordBytes {
		if bytes.Equal(base[i:i+hintRecordBytes], raw[i:i+hintRecordBytes]) {
			continue
		}
		if len(d)+deltaRow > len(base)/8 {
			return nil
		}
		d = append(d, byte(i/hintRecordBytes))
		d = append(d, raw[i:i+hintRecordBytes]...)
	}
	return d
}

func (c *cache) overlay(ctx context.Context, v *vault.Vault, key string, base []byte) ([]byte, error) {
	if c.hasDeltas && c.deltaProbes < 128 {
		c.deltaProbes++
		if c.deltaProbes == 128 {
			if err := c.indexSparseDeltas(ctx); err != nil {
				return nil, err
			}
		}
	}
	if !c.mayHaveDelta(key) {
		return base, nil
	}
	var cipher []byte
	err := c.deltaLookup.QueryRowContext(ctx, deltaMax+512, key).Scan(&cipher)
	if errors.Is(err, sql.ErrNoRows) {
		return base, nil
	}
	if err != nil {
		return nil, err
	}
	return applyOverlay(v, key, base, cipher)
}

func applyOverlay(v *vault.Vault, key string, base, cipher []byte) ([]byte, error) {
	if len(cipher) == 0 {
		return nil, errors.New("invalid hint delta size")
	}
	data, err := v.Open("cache-hint-delta-v1/"+key, cipher)
	if err != nil {
		return nil, fmt.Errorf("unauthenticated hint delta: %w", err)
	}
	if len(data) <= sha256.Size || (len(data)-sha256.Size)%deltaRow != 0 || len(data) > deltaMax+sha256.Size {
		return nil, errors.New("invalid hint delta size")
	}
	h := sha256.Sum256(base)
	if !bytes.Equal(h[:], data[:sha256.Size]) {
		return base, nil
	}
	data = data[sha256.Size:]
	raw := bytes.Clone(base)
	last := -1
	for len(data) > 0 {
		i := int(data[0])
		if i <= last || (i+1)*hintRecordBytes > len(raw) {
			return nil, errors.New("invalid hint delta offset")
		}
		copy(raw[i*hintRecordBytes:], data[1:deltaRow])
		last = i
		data = data[deltaRow:]
	}
	return raw, nil
}

func (c *cache) persistDelta(ctx context.Context, page stagedHint, d []byte) error {
	h := sha256.Sum256(page.base)
	cipher, err := page.v.Seal("cache-hint-delta-v1/"+page.key, append(h[:], d...))
	if err != nil {
		return err
	}
	if _, err = c.deltaSave.ExecContext(ctx, page.key, cipher); err != nil {
		return err
	}
	c.hasDeltas = true
	if c.deltaKeys != nil {
		if len(c.deltaKeys) >= maxDeltaKeys {
			c.deltaKeys = nil
		} else {
			c.deltaKeys[page.key] = true
		}
	}
	if p := c.timing; p != nil {
		p.deltaBytes += int64(len(cipher))
		p.deltas++
	}
	return nil
}

// Only cache negative lookups after a *complete* bounded index scan.
// The writer owns SQLite across checkpoints. A positive lookup always
// authenticates the overlay and verifies the digest of its base as before.
const maxDeltaKeys = 4096

func (c *cache) mayHaveDelta(key string) bool {
	return c.hasDeltas && (c.deltaKeys == nil || c.deltaKeys[key])
}
func (c *cache) indexSparseDeltas(ctx context.Context) error {
	rows, err := c.tx.QueryContext(ctx, "SELECT CASE WHEN length(CAST(id AS BLOB)) <= 80 THEN id END FROM hint_deltas LIMIT ?", maxDeltaKeys+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	keys := make(map[string]bool)
	for rows.Next() {
		var key sql.NullString
		if err := rows.Scan(&key); err != nil {
			return err
		}
		if !key.Valid || len(keys) >= maxDeltaKeys {
			return nil
		}
		keys[key.String] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	c.deltaKeys = keys
	return nil
}
