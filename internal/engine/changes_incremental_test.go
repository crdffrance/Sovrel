package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"strconv"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func changePartData(t testing.TB, w *writer, part int) []byte {
	t.Helper()
	var value []byte
	if err := w.cache.db.QueryRow("SELECT data FROM change_pages WHERE job=? AND part=?", w.changes.key, part).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func changeHeaderData(t testing.TB, w *writer) []byte {
	t.Helper()
	var value []byte
	if err := w.cache.db.QueryRow("SELECT data FROM change_index WHERE id=?", w.changes.key).Scan(&value); err != nil {
		t.Fatal(err)
	}
	header, err := w.v.Open("changes/"+w.changes.key, value)
	if err != nil {
		t.Fatal(err)
	}
	return header
}

func changeSave(t testing.TB, w *writer) {
	t.Helper()
	if err := w.saveChanges(); err != nil {
		t.Fatal(err)
	}
}

func changeReload(t testing.TB, w *writer, valid bool) {
	t.Helper()
	if err := w.cache.begin(t.Context()); err != nil {
		t.Fatal(err)
	}
	err := w.beginChanges(t.Context())
	if (err == nil) != valid {
		t.Fatalf("load baseline, expected valid=%t, got error %v", valid, err)
	}
	if err := w.cache.tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestChangeIncrementalLegacyAndSparseUpdates(t *testing.T) {
	const n = changePageSize/24 + 300
	w := newChangeWriter(t)
	scanChangeRows(t, w, n, "")
	changeSave(t, w)
	header := changeHeaderData(t, w)
	if !bytes.HasPrefix(header, []byte(changeHeader)) || len(header) != 49 {
		t.Fatal("initial baseline should retain legacy paged layout")
	}
	first, last := changePartData(t, w, 0), changePartData(t, w, 1)
	scanChangeRows(t, w, n, "new")
	if w.changes.changed != 1 {
		t.Fatal("failed to read the v1 baseline")
	}
	changeSave(t, w)
	header = changeHeaderData(t, w)
	if !bytes.HasPrefix(header, []byte(changeHeaderV2)) || len(header)%24 == 0 {
		t.Fatal("an old reader could misinterpret a patched baseline")
	}
	for pages := 2; pages < 200; pages++ {
		if (len(changeHeaderV2)+8+pages*changeRefBytes)%24 == 0 {
			t.Fatal("ambiguous v2 length")
		}
	}
	checkBase := func() {
		t.Helper()
		if !bytes.Equal(first, changePartData(t, w, 0)) || !bytes.Equal(last, changePartData(t, w, 1)) {
			t.Fatal("sparse edit rewrote base pages")
		}
	}
	checkBase()
	delta := changePartData(t, w, -2)
	if len(delta) > 256 {
		t.Fatalf("one modified row stored %d bytes", len(delta))
	}
	scanChangeRows(t, w, n, "new")
	if w.changes.changed != 0 || w.changes.added != 0 || len(w.changes.previous) != 0 || w.changes.warning() != "" {
		t.Fatal("lost patched comparison")
	}
	changeSave(t, w)
	if !bytes.Equal(delta, changePartData(t, w, -2)) || !bytes.Equal(header, changeHeaderData(t, w)) {
		t.Fatal("identical patched baseline was rewritten")
	}
	scanChangeRows(t, w, n, "")
	if w.changes.changed != 1 {
		t.Fatal("reversion not detected")
	}
	changeSave(t, w)
	checkBase()
	var count int
	if err := w.cache.db.QueryRow("SELECT count(*) FROM change_pages WHERE part<0").Scan(&count); err != nil || count != 0 {
		t.Fatalf("obsolete patch retained: %d %v", count, err)
	}
	changeReload(t, w, true)
	if w.changes.previous[shortHash(strconv.Itoa(n-1))] != shortHash("") {
		t.Fatal("old patch still applied")
	}
}

func TestChangeIncrementalTamperRollback(t *testing.T) {
	const n = changePageSize/24 + 300
	w := newChangeWriter(t)
	for _, s := range []string{"", "first", "second"} {
		scanChangeRows(t, w, n, s)
		changeSave(t, w)
		if s == "first" {
			if _, err := w.cache.db.Exec("CREATE TEMP TABLE stale AS SELECT data FROM change_pages WHERE part=-2"); err != nil {
				t.Fatal(err)
			}
		}
	}
	mutate := func(q string, args ...any) {
		t.Helper()
		if _, err := w.cache.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	delta := changePartData(t, w, -2)
	header := changeHeaderData(t, w)
	for _, sql := range []string{
		"UPDATE change_pages SET data=(SELECT data FROM stale) WHERE part=-2",
		"UPDATE change_pages SET data=x'00' WHERE part=-2",
		"UPDATE change_pages SET part=-3 WHERE part=-2",
		"DELETE FROM change_pages WHERE part=-2",
	} {
		mutate(sql)
		changeReload(t, w, false)
		mutate("DELETE FROM change_pages WHERE part<0")
		mutate("INSERT INTO change_pages(job,part,data) VALUES(?,-2,?)", w.changes.key, delta)
	}
	scanChangeRows(t, w, n, "third")
	mutate("CREATE TEMP TRIGGER fail_baseline BEFORE INSERT ON change_index BEGIN SELECT RAISE(ABORT,'fail'); END")
	if err := w.saveChanges(); err == nil {
		t.Fatal("ignored header failure")
	}
	mutate("DROP TRIGGER fail_baseline")
	if !bytes.Equal(header, changeHeaderData(t, w)) || !bytes.Equal(delta, changePartData(t, w, -2)) {
		t.Fatal("header failure left a partially written baseline")
	}
	ctx, cancel := context.WithCancel(w.ctx)
	cancel()
	w.ctx = ctx
	if err := w.saveChanges(); err == nil {
		t.Fatal("cancelled save succeeded")
	}
	w.ctx = t.Context()
	scanChangeRows(t, w, n, "second")
	if w.changes.changed != 0 {
		t.Fatal("cancellation advanced the baseline")
	}
	// Staging part 0 before detecting a missing or invalid part 1 must not
	// leave any stale patch behind when the complete baseline is rebuilt.
	w.changes.pages[0][8] ^= 1
	mutate("UPDATE change_pages SET data=x'00' WHERE part=-2")
	changeSave(t, w)
	changeReload(t, w, true)
	if !bytes.HasPrefix(w.changes.pageHeader, []byte(changeHeader)) || w.changes.previous[shortHash("0")] != shortHash("")^1 || w.changes.previous[shortHash(strconv.Itoa(n-1))] != shortHash("second") {
		t.Fatal("repaired baseline differs")
	}
}

func TestChangePatchBounds(t *testing.T) {
	base := make([]byte, 24*128)
	edit := bytes.Clone(base)
	edit[0] = 1
	edit[len(edit)-1] = 4
	data, ok := changePatch(base, edit)
	p := changePage{base: base, patch: data}
	if !ok || !p.valid() {
		t.Fatal("invalid sparse row encoding")
	}
	p.apply()
	if !bytes.Equal(p.base, edit) {
		t.Fatal("incorrect patch")
	}
	for _, off := range []uint32{0, 1, uint32(len(edit)), ^uint32(0)} {
		binary.LittleEndian.PutUint32(p.patch[changePatchRow:], off)
		if p.valid() {
			t.Fatal("invalid offset accepted", off)
		}
	}
	p.patch = p.patch[1:]
	if p.valid() {
		t.Fatal("partial row accepted")
	}
	if _, ok := changePatch(base, bytes.Repeat([]byte{7}, len(base))); ok {
		t.Fatal("dense patch should compact")
	}
}

func TestChangeIncrementalDenseCompactionAndHold(t *testing.T) {
	const n = changePageSize/24 + 300
	w := newChangeWriter(t)
	for _, s := range []string{"", "new"} {
		scanChangeRows(t, w, n, s)
		changeSave(t, w)
	}
	first := changePartData(t, w, 0)
	changeReload(t, w, true)
	for i := range n {
		w.changes.add(model.Entry{Kind: "file", Path: strconv.Itoa(i), Chunks: []string{"all"}})
	}
	if w.changes.warning() == "" {
		t.Fatal("patched baseline failed to detect mass changes")
	}
	changeSave(t, w)
	if bytes.Equal(first, changePartData(t, w, 0)) {
		t.Fatal("dense rewrite kept old page")
	}
	changeReload(t, w, true)
	if len(w.changes.previous) != n || w.changes.previous[shortHash(strconv.Itoa(n-1))] != shortHash("all") {
		t.Fatal("compacted baseline was not loaded")
	}
}

// Force one changed row in every hundred and time only final persistence.
// The rewrite variant follows the original v1 full replacement path.
func BenchmarkSparseChangePages(b *testing.B) {
	const n = 1 << 20
	for _, rewrite := range []bool{false, true} {
		b.Run("rewrite="+strconv.FormatBool(rewrite), func(b *testing.B) {
			w := newChangeWriter(b)
			scanChangeRows(b, w, n, "")
			changeSave(b, w)
			b.SetBytes(n * 24)
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				b.StopTimer()
				scanChangeRows(b, w, n, "")
				for _, page := range append(w.changes.pages, w.changes.rows) {
					for j := 8; j < len(page); j += 24 * 100 {
						page[j] ^= byte(1 + i%100)
					}
				}
				if rewrite {
					w.changes.pageHeader = nil
				}
				b.StartTimer()
				changeSave(b, w)
			}
		})
	}
}

func TestChangeIncrementalGrowthAcrossMultiplePages(t *testing.T) {
	const before, after = changePageRows + 1, 4*changePageRows + 1
	w := newChangeWriter(t)
	scanChangeRows(t, w, before, "")
	changeSave(t, w)
	first := changePartData(t, w, 0)
	scanChangeRows(t, w, after, "last")
	if w.changes.added != after-before || w.changes.missingFiles() != 0 || w.changes.warning() != "" {
		t.Fatal("unexpected warning or counts during growth")
	}
	changeSave(t, w)
	header := changeHeaderData(t, w)
	if !bytes.HasPrefix(header, []byte(changeHeaderV2)) || len(header) != len(changeHeaderV2)+8+5*changeRefBytes {
		t.Fatalf("expected five authenticated pages, got %d header bytes", len(header))
	}
	if !bytes.Equal(first, changePartData(t, w, 0)) {
		t.Fatal("unchanged first page was rewritten")
	}
	scanChangeRows(t, w, after, "last")
	x := w.changes
	if x.count != after || x.changed != 0 || x.added != 0 || x.missingFiles() != 0 || x.warning() != "" {
		t.Fatal("incomplete or inconsistent baseline after growth")
	}
	changeSave(t, w)
	if !bytes.Equal(header, changeHeaderData(t, w)) {
		t.Fatal("repeated scan rewrote the grown baseline")
	}
	scanChangeRows(t, w, before, "")
	if w.changes.missingFiles() != after-before || w.changes.warning() == "" {
		t.Fatal("loss of recently added pages did not trigger a cleanup hold")
	}
}
