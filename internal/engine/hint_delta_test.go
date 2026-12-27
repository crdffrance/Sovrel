package engine

import (
	"bytes"
	"fmt"
	"path/filepath"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestHintDeltaSparseAndCompaction(t *testing.T) {
	f := setup(t)
	f.opt.Workers, f.opt.StreamManifest = 4, true
	name := func(i int) string { return filepath.Join(f.source, fmt.Sprintf("f%04d", i)) }
	for i := range smallBatchSize {
		write(t, name(i), []byte("original"))
	}
	f.backup(t)
	inspect := func(expected int) []byte {
		t.Helper()
		c, e := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
		if e != nil {
			t.Fatal(e)
		}
		defer c.close()
		var count int
		if e = c.tx.QueryRow("SELECT count(*) FROM hint_deltas").Scan(&count); e != nil || count != expected {
			t.Fatal(e, count, expected)
		}
		var cipher []byte
		if e = c.tx.QueryRow("SELECT entry FROM files WHERE id LIKE 'g1:%'").Scan(&cipher); e != nil {
			t.Fatal(e)
		}
		return cipher
	}
	base := inspect(0)
	for i := range 3 {
		write(t, name(i), []byte(fmt.Sprintf("changed-%d", i)))
		_, st := f.backup(t)
		if st.SourceReadFiles != 1 {
			t.Fatal(st)
		}
		if !bytes.Equal(base, inspect(1)) {
			t.Fatal("base rewritten")
		}
		_, st = f.backup(t)
		if st.SourceReadFiles != 0 {
			t.Fatal(st)
		}
	}
	c, e := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
	if e != nil {
		t.Fatal(e)
	}
	var key string
	if e = c.tx.QueryRow("SELECT id FROM hint_deltas").Scan(&key); e != nil {
		t.Fatal(e)
	}
	c.deltaProbes = 127
	page, e := c.loadHints(t.Context(), f.vault, key)
	if e != nil || bytes.Equal(page.raw, page.base) {
		t.Fatal("missing overlay", e)
	}
	if c.deltaKeys == nil || !c.mayHaveDelta(key) || c.mayHaveDelta("missing") {
		t.Fatal("incomplete sparse index")
	}
	// Exercise dense lookup with and without a matching overlay.
	c.deltaKeys = nil
	joined, err := c.loadHints(t.Context(), f.vault, key)
	if err != nil || !bytes.Equal(joined.raw, page.raw) {
		t.Fatal("joined overlay", err)
	}
	replaced := bytes.Clone(page.base)
	replaced[0] ^= 1
	if raw, e := c.overlay(t.Context(), f.vault, key, replaced); e != nil || !bytes.Equal(raw, replaced) {
		t.Fatal("old patch applied after downgrade changed the base", e)
	}
	if _, e = c.tx.Exec("UPDATE hint_deltas SET entry=zeroblob(90)"); e != nil {
		t.Fatal(e)
	}
	if _, e = c.loadHints(t.Context(), f.vault, key); e == nil {
		t.Fatal("accepted corrupt delta")
	}
	if _, e = c.tx.Exec("UPDATE hint_deltas SET entry=zeroblob(65536)"); e != nil {
		t.Fatal(e)
	}
	if _, e = c.loadHints(t.Context(), f.vault, key); e == nil {
		t.Fatal("oversized delta silently ignored")
	}
	if _, e = c.tx.Exec("DELETE FROM hint_deltas"); e != nil {
		t.Fatal(e)
	}
	joined, err = c.loadHints(t.Context(), f.vault, key)
	if err != nil || !bytes.Equal(joined.raw, page.base) {
		t.Fatal("missing overlay", err)
	}
	c.close() // Roll back the injected corruption.
	for i := range 50 {
		write(t, name(i), []byte("dense changes"))
	}
	f.backup(t)
	if bytes.Equal(base, inspect(0)) {
		t.Fatal("dense update not consolidated")
	}
	_, st := f.backup(t)
	if st.SourceReadFiles != 0 {
		t.Fatal(st)
	}
}

func TestSparseDeltaIndexOverflowFallsBack(t *testing.T) {
	f := setup(t)
	c, err := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	// This table contains intentionally invalid ciphertext. An incomplete
	// negative lookup must never suppress the authentication error.
	if _, err = c.tx.Exec("WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i<?) INSERT INTO hint_deltas SELECT printf('k%d', i),zeroblob(90),0 FROM n", maxDeltaKeys); err != nil {
		t.Fatal(err)
	}
	c.hasDeltas = true
	c.deltaProbes = 127
	if _, err = c.overlay(t.Context(), f.vault, fmt.Sprintf("k%d", maxDeltaKeys), nil); err == nil || c.deltaKeys != nil {
		t.Fatal("overflow did not fall back to authenticated lookup", err)
	}
}
