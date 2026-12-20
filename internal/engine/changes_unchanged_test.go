package engine

import (
	"bytes"
	"strconv"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func newChangeWriter(t testing.TB) *writer {
	t.Helper()
	f := setup(t)
	c, err := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.close)
	if err := c.tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return &writer{ctx: t.Context(), cache: c, v: f.vault, snap: model.Snapshot{Host: "host", Job: "docs"}}
}

func scanChangeRows(t testing.TB, b *writer, count int, lastChunk string) {
	t.Helper()
	if err := b.cache.begin(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := b.beginChanges(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i := range count {
		entry := model.Entry{Kind: "file", Path: strconv.Itoa(i)}
		if i == count-1 && lastChunk != "" {
			entry.Chunks = []string{lastChunk}
		}
		b.changes.add(entry)
	}
	if err := b.cache.tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestChangePagesUnchanged(t *testing.T) {
	const n = changePageSize/24 + 2
	b := newChangeWriter(t)
	var previous []byte
	for _, step := range []struct {
		name                string
		count               int
		last                string
		skipWrite, wantHold bool
	}{
		{"initial", n, "", false, false},
		{"identical", n, "", true, false},
		{"modified", n, "updated", false, false},
		{"repeated", n, "updated", true, false},
		{"removed", n - 1, "", false, false},
		{"added", n, "", false, false},
		{"mass deletion", 60, "", false, true},
		{"legacy", 60, "", false, false},
		{"paged again", n, "", false, false},
	} {
		scanChangeRows(t, b, step.count, step.last)
		if got := b.changes.warning(); (got != "") != step.wantHold {
			t.Fatalf("%s: unexpected warning %q", step.name, got)
		}
		if err := b.saveChanges(); err != nil {
			t.Fatal(step.name, err)
		}
		var current []byte
		if err := b.cache.db.QueryRow("SELECT data FROM change_index WHERE id=?", b.changes.key).Scan(&current); err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(previous, current) != step.skipWrite {
			t.Fatalf("%s: unexpected baseline reuse", step.name)
		}
		previous = current
	}
}

func TestChangePagesRecheckBeforeReuse(t *testing.T) {
	const n = changePageSize/24 + 1
	b := newChangeWriter(t)
	scanChangeRows(t, b, n, "")
	if err := b.saveChanges(); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"DELETE FROM change_pages WHERE part=1",
		"UPDATE change_pages SET data=x'00' WHERE part=0",
		"INSERT INTO change_pages SELECT job,2,data FROM change_pages WHERE part=1",
		"UPDATE change_index SET data=x'00'",
	} {
		scanChangeRows(t, b, n, "")
		if _, err := b.cache.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
		if err := b.saveChanges(); err != nil {
			t.Fatal(err)
		}
	}
	scanChangeRows(t, b, n, "")
	if b.changes.count != n || b.changes.changed != 0 || b.changes.added != 0 {
		t.Fatal("baseline was not repaired")
	}
}

func TestChangePagesReorderedAndPartial(t *testing.T) {
	const n = changePageSize/24 + 2
	b := newChangeWriter(t)
	scanChangeRows(t, b, n, "")
	if err := b.saveChanges(); err != nil {
		t.Fatal(err)
	}
	scanChangeRows(t, b, n, "")
	initial := b.changes.pageHeader
	// All counters match, but the last page is in a different order.
	rows := b.changes.rows
	copy(rows, append(bytes.Clone(rows[24:]), rows[:24]...))
	if err := b.saveChanges(); err != nil {
		t.Fatal(err)
	}
	scanChangeRows(t, b, n, "partial")
	reordered := b.changes.pageHeader
	if bytes.Equal(initial, reordered) {
		t.Fatal("reused a baseline despite a different row order")
	}
	b.snap.SkippedSourceEntries = 1
	if err := b.saveChanges(); err != nil {
		t.Fatal(err)
	}
	scanChangeRows(t, b, n, "")
	if !bytes.Equal(b.changes.pageHeader, reordered) || b.changes.changed != 0 {
		t.Fatal("partial backup replaced a complete baseline")
	}
}

// Measure only the final persistence step with the same rows already scanned.
func BenchmarkSaveRepeatedChangePages(b *testing.B) {
	const n = 1 << 20
	for _, name := range []string{"rewrite", "reuse"} {
		b.Run(name, func(b *testing.B) {
			w := newChangeWriter(b)
			scanChangeRows(b, w, n, "")
			if err := w.saveChanges(); err != nil {
				b.Fatal(err)
			}
			scanChangeRows(b, w, n, "")
			if name == "rewrite" {
				w.changes.pageHeader = nil
			}
			b.SetBytes(n * 24)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if err := w.saveChanges(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
