package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func TestHintPagesAndDisplacement(t *testing.T) {
	f := setup(t)
	f.opt.Workers, f.opt.StreamManifest = 4, true
	const n = smallBatchSize*3 + 32
	for i := range n {
		write(t, filepath.Join(f.source, fmt.Sprintf("item-%04d", i)), bytes.Repeat([]byte{byte(i), byte(i >> 8)}, i%17))
	}
	_, st := f.backup(t)
	if st.Files != n || st.SourceReadFiles != n || st.CacheHitFiles != 0 {
		t.Fatal(st)
	}
	check := func(expected int64) {
		t.Helper()
		snap, st := f.backup(t)
		if st.SourceReadFiles != expected || st.CacheHitFiles != n-expected || st.Files != n || expected == 0 && st.ReadBytes != 0 {
			t.Fatal(st)
		}
		snap, err := ReadSnapshot(t.Context(), f.store, f.vault, snap.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range snap.Entries {
			if e.Kind != "file" {
				continue
			}
			data, err := os.ReadFile(filepath.Join(f.source, filepath.Base(e.Path)))
			if err != nil || int64(len(data)) != e.Size || (len(data) > 0 && (len(e.Chunks) != 1 || e.Chunks[0] != f.vault.ID("chunk", data))) {
				t.Fatalf("%v %v", e, err)
			}
		}
	}
	check(0)
	page := func() []byte {
		t.Helper()
		c, err := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
		if err != nil {
			t.Fatal(err)
		}
		defer c.close()
		var count int
		if err = c.tx.QueryRow("SELECT count(*) FROM files WHERE id LIKE 'g1:%'").Scan(&count); err != nil || count != 4 {
			t.Fatal(err, count)
		}
		var data []byte
		if err = c.tx.QueryRow("SELECT entry FROM files ORDER BY id LIMIT 1").Scan(&data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	saved := page()
	check(0)
	if !bytes.Equal(saved, page()) {
		t.Fatal("unchanged page rewritten")
	}
	if err := os.Remove(filepath.Join(f.source, "item-0415")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(f.source, "00-first"), []byte("new"))
	check(1)
	write(t, filepath.Join(f.source, "item-0142"), []byte("modified in place"))
	check(1)
	check(0)
}

func TestHintPressureAndLimits(t *testing.T) {
	if cacheKiB(0) != 1024 || cacheKiB(32<<30) != 512*1024 || cacheKiB(1<<30) != 32768 {
		t.Fatal("memory budget")
	}
	if adjustReaders(8, 3, false, false) != 3 || adjustReaders(8, 8, false, true) != 1 || adjustReaders(8, 8, true, false) != 4 || adjustReaders(2, 8, false, false) != 3 {
		t.Fatal("ramp")
	}
	var r resourceSample
	now := time.Now()
	if r.activity(now, 150) != 0 || r.activity(now.Add(time.Second), 600) != 45 || r.activity(now.Add(2*time.Second), 1) != 0 || r.activity(now.Add(3*time.Second), 5000) != 100 {
		t.Fatal("disk counters")
	}
}

func TestPipelineDrainsOnCancellation(t *testing.T) {
	dir := t.TempDir()
	for j := range 2*smallBatchSize + 2 {
		write(t, filepath.Join(dir, fmt.Sprint(j)), nil)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var drained bool
	fail := errors.New("worker failed")
	w := walker{pipeline: true, emit: func(sourceItem) error { return nil },
		batch: func(items []sourceItem, _ func(sourceItem, error) error) error {
			cancel()
			time.Sleep(time.Millisecond)
			_, err := items[0].Root.Stat(".")
			drained = err == nil
			return fail
		}}
	err := w.walk(ctx, model.Root{Path: dir, Name: "test"})
	if !errors.Is(err, fail) || !drained {
		t.Fatal(err, drained)
	}
}

func TestBackgroundEstimateYieldsAndCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p := inventoryPacer{slow: true, next: time.Now().Add(time.Second)}
	if !errors.Is(p.yield(ctx, ""), context.Canceled) {
		t.Fatal("interrupted inventory did not stop")
	}
}

// A freshly committed page should already know the verified pack. A
// subsequently pruned pack cannot be resurrected by an authenticated hint.
func TestPackHintCannotSurviveMissingPack(t *testing.T) {
	f := setup(t)
	f.opt.Workers, f.opt.StreamManifest = 2, true
	for i := range smallBatchSize {
		write(t, filepath.Join(f.source, fmt.Sprint(i)), []byte(fmt.Sprintf("payload-%d", i)))
	}
	s, _ := f.backup(t)
	if len(s.Packs) != 1 {
		t.Fatal(s.Packs)
	}
	c, err := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	var key string
	if err = c.tx.QueryRow("SELECT id FROM files WHERE id LIKE 'g1:%' LIMIT 1").Scan(&key); err != nil {
		t.Fatal(err)
	}
	page, err := c.loadHints(t.Context(), f.vault, key)
	if err != nil || len(page.rows) != smallBatchSize {
		t.Fatal(err)
	}
	for _, r := range page.rows {
		if r.pack != s.Packs[0] {
			t.Fatalf("unresolved or incorrect pack %q", r.pack)
		}
	}
	c.close()
	for _, prefix := range []string{"indexes/", "packs/"} {
		if err := f.store.Delete(t.Context(), prefix+s.Packs[0]); err != nil {
			t.Fatal(err)
		}
	}
	_, st := f.backup(t)
	if st.ReadBytes == 0 || st.CacheHitFiles != 0 || st.SourceReadFiles != smallBatchSize || st.UploadedBytes == 0 {
		t.Fatal(st)
	}
}

func TestMixedBatchByteLimit(t *testing.T) {
	dir := t.TempDir()
	const count = 99
	for i := range count {
		n := minChunk
		if i%7 == 0 {
			n = 1
		}
		write(t, filepath.Join(dir, fmt.Sprintf("f%03d", i)), make([]byte, n))
	}
	for _, pipeline := range []bool{false, true} {
		seen, groups := 0, 0
		w := walker{pipeline: pipeline, emit: func(i sourceItem) error {
			if i.Entry.Kind == "file" {
				return fmt.Errorf("unbatched %s", i.Rel)
			}
			return nil
		}, batch: func(items []sourceItem, _ func(sourceItem, error) error) error {
			groups++
			var n int64
			for _, item := range items {
				if item.Rel != fmt.Sprintf("f%03d", seen) {
					return fmt.Errorf("out of order at %d: %s", seen, item.Rel)
				}
				seen++
				n += item.Entry.Size
			}
			if n > smallBatchBytes || len(items) > smallBatchSize || len(items) == 0 {
				return fmt.Errorf("batch of %d files with %d bytes", len(items), n)
			}
			return nil
		}}
		if err := w.walk(t.Context(), model.Root{Path: dir, Name: "test"}); err != nil || seen != count || groups != 3 {
			t.Fatalf("pipeline=%t: %d files, %d groups, %v", pipeline, seen, groups, err)
		}
	}
}

func TestMixedBatchCache(t *testing.T) {
	f := setup(t)
	f.opt.Workers, f.opt.StreamManifest = 2, true
	const count = smallBatchSize
	name := func(i int) string { return filepath.Join(f.source, fmt.Sprintf("mixed-%03d", i)) }
	for i := range count {
		n := 32
		if i%16 == 7 {
			n = minChunk
		}
		write(t, name(i), bytes.Repeat([]byte{byte(i)}, n))
	}
	f.backup(t)
	check := func(expected int64) {
		t.Helper()
		snap, st := f.backup(t)
		if st.Files != count || st.SourceReadFiles != expected || st.CacheHitFiles != count-expected || expected == 0 && (st.ReadBytes != 0 || st.UploadedBytes != 0) {
			t.Fatal(st)
		}
		point, err := ReadSnapshot(t.Context(), f.store, f.vault, snap.ID)
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, e := range point.Entries {
			if e.Kind != "file" {
				continue
			}
			b, err := os.ReadFile(filepath.Join(f.source, filepath.Base(e.Path)))
			if err != nil || e.Size != int64(len(b)) || len(e.Chunks) != 1 || e.Chunks[0] != f.vault.ID("chunk", b) {
				t.Fatal(e.Path, err)
			}
			seen++
		}
		if seen != count {
			t.Fatal(seen)
		}
	}
	check(0)
	write(t, name(7), bytes.Repeat([]byte("X"), 96<<10))
	check(1)
	check(0)
	c, err := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	var key string
	if err := c.tx.QueryRow("SELECT id FROM files WHERE id LIKE 'g2:%'").Scan(&key); err != nil {
		t.Fatal(err)
	}
	page, err := c.loadHints(t.Context(), f.vault, key)
	if err != nil || len(page.rows) != count {
		t.Fatal(err)
	}
	legacy := "g1:" + key[3:]
	// Even a properly sealed legacy page must reject an oversized record.
	if err := c.writeHint(t.Context(), stagedHint{key: legacy, v: f.vault, raw: page.raw}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.loadHints(t.Context(), f.vault, legacy); err == nil {
		t.Fatal("legacy size checks were relaxed")
	}
	if _, err := c.tx.Exec("UPDATE files SET entry=zeroblob(128) WHERE id=?", key); err != nil {
		t.Fatal(err)
	}
	if _, err := c.loadHints(t.Context(), f.vault, key); err == nil {
		t.Fatal("accepted altered cache data")
	}
}

func TestLegacyPagePromotionAndRollback(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	f.opt.StreamManifest = true
	for i := range 2 * smallBatchSize {
		write(t, filepath.Join(f.source, fmt.Sprintf("tiny-%04d", i)), []byte(fmt.Sprint(i)))
	}
	_, _ = f.backup(t)
	open := func() *cache {
		c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.close)
		return c
	}
	c := open()
	if c.separatePages {
		t.Fatal("new cache uses wide keys")
	}
	_, err := c.tx.ExecContext(ctx, "ALTER TABLE files RENAME TO fresh; CREATE TABLE files(id TEXT PRIMARY KEY, entry BLOB NOT NULL, saved INTEGER NOT NULL DEFAULT 0) WITHOUT ROWID;INSERT INTO files SELECT id,entry,saved FROM fresh;DROP TABLE fresh")
	if err != nil {
		t.Fatal(err)
	}
	if err = c.tx.Commit(); err != nil {
		t.Fatal(err)
	}
	c.close()
	c = open()
	var key string
	if err = c.tx.QueryRow("SELECT id FROM files WHERE id LIKE 'g1:%' LIMIT 1").Scan(&key); err != nil {
		t.Fatal(err)
	}
	check := func(c *cache, old, fresh int) {
		t.Helper()
		var a, b int
		if err := c.tx.QueryRow("SELECT (SELECT count(*) FROM files WHERE id>= 'g1:'),(SELECT count(*) FROM file_pages)").Scan(&a, &b); err != nil || a != old || b != fresh {
			t.Fatal(a, b, err)
		}
	}
	read := func(c *cache, left int) {
		t.Helper()
		c.promotion.next = time.Now().Add(time.Hour)
		c.promotion.left = left
		page, err := c.loadHints(ctx, f.vault, key)
		if err != nil || len(page.rows) != smallBatchSize {
			t.Fatal(err, page)
		}
	}
	if !c.oldPages || !c.separatePages || c.cold {
		t.Fatal("legacy hints missing")
	}
	read(c, 0)
	check(c, 2, 0)
	read(c, 1)
	check(c, 1, 1)
	c.close() // cancellation before commit must leave the original intact
	c = open()
	check(c, 2, 0)
	read(c, 1)
	if err = c.tx.Commit(); err != nil {
		t.Fatal(err)
	}
	c.close()
	c = open()
	check(c, 1, 1)
	if _, err = c.tx.Exec("UPDATE files SET entry=zeroblob(128)"); err != nil {
		t.Fatal(err)
	}
	var corrupt string
	if err = c.tx.QueryRow("SELECT id FROM files LIMIT 1").Scan(&corrupt); err != nil {
		t.Fatal(err)
	}
	c.promotion.next = time.Now().Add(time.Hour)
	c.promotion.left = 1
	if _, err = c.loadHints(ctx, f.vault, corrupt); err == nil {
		t.Fatal("moved unauthenticated data")
	}
	check(c, 1, 1)
	c.close()
	_, st := f.backup(t)
	if st.CacheHitFiles != 2*smallBatchSize || st.ReadBytes != 0 || st.UploadedBytes != 0 {
		t.Fatal(st)
	}
	write(t, filepath.Join(f.source, "tiny-0000"), []byte("changed"))
	_, st = f.backup(t)
	if st.SourceReadFiles != 1 || st.ReadBytes != 7 {
		t.Fatal(st)
	}
	_, st = f.backup(t)
	if st.SourceReadFiles != 0 || st.CacheHitFiles != 2*smallBatchSize {
		t.Fatal(st)
	}
}

func TestHintLookupOnlyIndexesDisplacedRows(t *testing.T) {
	p := &hintPage{raw: make([]byte, 2*hintRecordBytes), rows: []hintRow{{}, {index: 1}}}
	p.raw[hintRecordBytes+31] = 1
	a, b := fmt.Sprintf("%064x", 0), fmt.Sprintf("%064x", 1)
	if p.lookup(0, a) != &p.rows[0] || p.lookup(1, b) != &p.rows[1] || p.byID != nil {
		t.Fatal("aligned page built an index")
	}
	if p.lookup(0, b) != &p.rows[1] || p.lookup(1, a) != &p.rows[0] || p.byID == nil {
		t.Fatal("displaced rows not found")
	}
	if p.lookup(2, fmt.Sprintf("%064x", 2)) != nil || p.lookup(0, "bad") != nil {
		t.Fatal("matched incorrect ID")
	}
}

func TestHintAcrossManifestAndCheckpoint(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	c.cold = false
	const key = "g1:split"
	c.group = &hintPage{key: key}
	c.prefetched = make(map[string]*cachedFile)
	reads := make([]smallRead, 2)
	var chunks, packs [2]string
	for i := range reads {
		reads[i].key = fmt.Sprintf("%064x", 10+i)
		chunks[i] = fmt.Sprintf("%064x", 20+i)
		packs[i] = fmt.Sprintf("%064x", 30+i)
		c.prefetched[reads[i].key] = &cachedFile{Stat: fileStamp{Size: 1, Inode: uint64(i + 1)}, Chunks: []string{chunks[i]}}
	}
	if err = c.saveHints(ctx, f.vault, reads); err != nil {
		t.Fatal(err)
	}
	c.livePacks = map[string]bool{packs[0]: true}
	if err = c.flushHints(ctx, map[string]string{chunks[0]: packs[0]}); err != nil {
		t.Fatal(err)
	}
	if err = c.checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(expected string) {
		t.Helper()
		p, e := c.loadHints(ctx, f.vault, key)
		if e != nil || len(p.rows) != 2 || p.rows[0].pack != packs[0] || p.rows[1].pack != expected {
			t.Fatalf("incorrect cached locations: %+v %v", p, e)
		}
	}
	check("")
	if c.stagedRows != 2 || len(c.staged) != 1 {
		t.Fatal("dropped half-resolved group")
	}
	c.livePacks[packs[1]] = true
	if err = c.flushHints(ctx, map[string]string{chunks[1]: packs[1]}); err != nil {
		t.Fatal(err)
	}
	check(packs[1])
	if c.stagedRows != 0 || len(c.staged) != 0 {
		t.Fatal("retained resolved group")
	}
}

// A large, slow upload may span several cache commits. Each commit should
// retain the last durable hints without rewriting the same encrypted rows.
func TestHintRepeatedCheckpoint(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	c.cold = false
	c.timing = &cacheTiming{}
	c.group = &hintPage{key: "g1:repeat"}
	c.prefetched = make(map[string]*cachedFile)
	reads := make([]smallRead, smallBatchSize)
	const pending = 2
	for i := range reads {
		key := fmt.Sprintf("%064x", i+1)
		reads[i].key = key
		f := &cachedFile{Stat: fileStamp{Inode: uint64(i + 1)}}
		if i < pending {
			f.Stat.Size = 1
			f.Chunks = []string{key}
		}
		c.prefetched[key] = f
	}
	if err = c.saveHints(ctx, f.vault, reads); err != nil {
		t.Fatal(err)
	}
	commit := func() {
		t.Helper()
		c.unsavedPacks++
		if err := c.checkpoint(ctx); err != nil {
			t.Fatal(err)
		}
	}
	commit()
	written := c.timing.hintBytes
	if written == 0 {
		t.Fatal("missing initial checkpoint")
	}
	commit()
	pack := fmt.Sprintf("%064x", 256)
	c.livePacks = map[string]bool{pack: true}
	for i := range pending {
		if err := c.flushHints(ctx, map[string]string{reads[i].key: pack}); err != nil {
			t.Fatal(err)
		}
		commit()
		commit()
		page, err := c.loadHints(ctx, f.vault, c.group.key)
		if err != nil {
			t.Fatal(err)
		}
		for j := range pending {
			if (page.rows[j].pack == pack) != (j <= i) {
				t.Fatalf("step %d row %d has incorrect pack", i, j)
			}
		}
		if c.timing.hintBytes != written || c.timing.deltas != int64(i+1) {
			t.Fatalf("unexpected cache rewrites: base %d, deltas %d", c.timing.hintBytes, c.timing.deltas)
		}
	}
	if len(c.staged) != 0 || c.stagedRows != 0 {
		t.Fatal("resolved page retained")
	}
}
