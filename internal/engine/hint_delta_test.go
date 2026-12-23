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
	page, e := c.loadHints(t.Context(), f.vault, key)
	if e != nil || bytes.Equal(page.raw, page.base) {
		t.Fatal("missing overlay", e)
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
