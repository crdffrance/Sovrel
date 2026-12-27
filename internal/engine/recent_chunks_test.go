package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func testIndex(t testing.TB, f *fixture, count int) (map[string]int64, []string) {
	t.Helper()
	index := make(map[string]int64, count)
	ids := make([]string, count)
	for i := range ids {
		ids[i] = f.vault.ID("chunk", []byte(fmt.Sprintf("test-%d", i)))
		index[ids[i]] = 1
	}
	return index, ids
}

// A false positive is expected eventually. It may add a DB query, never
// a pack reference or cache hit. Exercise both hit paths and the transition
// from a small exact set with inserts on both sides of a checkpoint.
func TestChunkFilterChecksAndTransition(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	c.residentLimit = 4096
	first, ids := testIndex(t, f, c.residentLimit)
	pack := strings.Repeat("a", 64)
	if err = c.register(ctx, pack, first); err != nil {
		t.Fatal(err)
	}
	if err = c.checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	if c.small == nil || len(c.filter.words) != 0 {
		t.Fatal("premature filter")
	}
	fresh := f.vault.ID("chunk", []byte("fresh"))
	if err = c.register(ctx, pack, map[string]int64{fresh: 1}); err != nil {
		t.Fatal(err)
	}
	if c.small != nil || len(c.filter.words) != 8192 {
		t.Fatal("missing filter")
	}
	for _, id := range append(ids, fresh) {
		if c.filter.absent(id) {
			t.Fatal("false negative")
		}
	}
	after := f.vault.ID("chunk", []byte("later"))
	if err = c.register(ctx, pack, map[string]int64{after: 1}); err != nil {
		t.Fatal(err)
	}
	if c.filter.absent(after) {
		t.Fatal("later pack not registered")
	}
	missing := f.vault.ID("chunk", []byte("missing"))
	if !c.filter.absent(missing) { // A real false positive is allowed.
		t.Log("test key collides with existing key")
	}
	for i := range c.filter.words {
		c.filter.words[i] = ^uint64(0)
	}
	if c.filter.absent(missing) {
		t.Fatal("test setup did not force a collision")
	}
	if ok, err := c.has(ctx, missing); err != nil || ok {
		t.Fatalf("false hit %v: %v", ok, err)
	}
	if err = c.prefetchChunks(ctx, []smallRead{{chunk: missing}, {chunk: after}, {chunk: ids[3]}}); err != nil {
		t.Fatal(err)
	}
	if c.batchChunks[missing] != "" || c.batchChunks[after] != pack || c.batchChunks[ids[3]] != pack {
		t.Fatal(c.batchChunks)
	}
	c.batchChunks = nil
	c.residentLimit /= 2
	c.updateMembership(nil)
	if len(c.filter.words) != 0 || c.filter.absent(fresh) {
		t.Fatal("filter survived memory budget reduction")
	}
	if ok, err := c.has(ctx, after); err != nil || !ok {
		t.Fatalf("lost DB fallback %v: %v", ok, err)
	}
}

func TestRecentChunksRequireLivePackAndFallback(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	pack := strings.Repeat("a", 64)
	idx, ids := testIndex(t, f, 4)
	if err = c.register(ctx, pack, idx); err != nil {
		t.Fatal(err)
	}
	// An imported index must not evict in-flight pack assignments.
	other := strings.Repeat("b", 64)
	if err = c.registerIndex(ctx, other, map[string]int64{"imported": 1}); err != nil {
		t.Fatal(err)
	}
	if c.recent.find("imported") != "" {
		t.Fatal("import polluted the window")
	}
	if _, err = c.tx.Exec("DELETE FROM chunks WHERE pack=?", pack); err != nil {
		t.Fatal(err)
	}
	check := func() error {
		b := writer{cache: c, ctx: ctx}
		err := b.indexPage([]model.Entry{{Chunks: ids}}, nil)
		if err == nil && (len(b.snap.Packs) != 1 || b.snap.Packs[0] != pack) {
			t.Fatal(b.snap.Packs)
		}
		return err
	}
	if err = check(); err != nil {
		t.Fatalf("verified pack should supply page references: %v", err)
	}
	delete(c.livePacks, pack)
	if err = check(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("used dead pack: %v", err)
	}
	c.livePacks[pack] = true
	for i := range 2 * entriesPerPage {
		c.recent.remember(other, map[string]int64{fmt.Sprint(i): 1})
	}
	if c.recent.find(ids[0]) != "" || len(c.recent.active)+len(c.recent.previous) > 2*entriesPerPage {
		t.Fatal("window not bounded")
	}
	if err = check(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected fallback after eviction: %v", err)
	}
	if err = c.registerIndex(ctx, pack, idx); err != nil {
		t.Fatal(err)
	}
	if err = check(); err != nil {
		t.Fatalf("lost fallback: %v", err)
	}
}

func TestSmallBatchPrefetchRequiresLiveRecentPack(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	c.small = nil // Exercise the nonresident path even with only two IDs.
	idx, ids := testIndex(t, f, 2)
	pack := strings.Repeat("a", 64)
	if err := c.register(ctx, pack, idx); err != nil {
		t.Fatal(err)
	}
	// Force a miss for any unnecessary SQL lookup. The live window
	// contains both a fresh read and an unchanged file's chunk.
	if _, err := c.tx.Exec("DELETE FROM chunks WHERE pack=?", pack); err != nil {
		t.Fatal(err)
	}
	c.prefetched = map[string]*cachedFile{"old": {Chunks: ids[1:]}}
	reads := []smallRead{{chunk: ids[0]}, {key: "old", serial: true}, {chunk: ids[0]}}
	check := func(first, second string) {
		t.Helper()
		c.batchChunks = nil
		if err := c.prefetchChunks(ctx, reads); err != nil {
			t.Fatal(err)
		}
		if len(c.batchChunks) != 2 || c.batchChunks[ids[0]] != first || c.batchChunks[ids[1]] != second {
			t.Fatalf("unexpected chunk locations: %v", c.batchChunks)
		}
	}
	check(pack, pack)
	delete(c.livePacks, pack)
	check("", "")
	other := strings.Repeat("b", 64)
	if err := c.registerIndex(ctx, other, map[string]int64{ids[1]: 1}); err != nil {
		t.Fatal(err)
	}
	check("", other)
}

func TestColdHintBatchesDoNotSearchPriorPages(t *testing.T) {
	f := setup(t)
	c := &cache{cold: true}
	b := &writer{ctx: t.Context(), opt: f.opt, v: f.vault, snap: model.Snapshot{Job: f.job.Name}}
	items := make([]sourceItem, smallBatchSize)
	items[0].Abs = filepath.Join(f.source, "first")
	var prior string
	for range 2 {
		if err := c.beginHints(b, items, nil); err != nil {
			t.Fatal(err)
		}
		if c.group == nil || c.group.unchanged || c.group.key == prior || c.prefetched == nil || c.batchChunks == nil {
			t.Fatal("cold batch is not ready to record a distinct hint page")
		}
		if c.cursor.prev[0] != nil || c.cursor.next[0] != nil {
			t.Fatal("empty cache should not retain lookaround pages")
		}
		prior = c.group.key
	}
}

func TestLegacyHintFallbackAndMigration(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.opt.Workers, f.opt.StreamManifest = 2, true
	const count = smallBatchSize
	for i := range count {
		write(t, filepath.Join(f.source, fmt.Sprintf("file%03d", i)), []byte(fmt.Sprintf("item%d", i)))
	}
	f.backup(t)
	open := func() *cache {
		c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.close)
		return c
	}
	c := open()
	if !c.noLegacyHints {
		t.Fatal("expected page-only cache")
	}
	var key string
	if err := c.tx.QueryRow("SELECT id FROM files WHERE id LIKE 'g1:%'").Scan(&key); err != nil {
		t.Fatal(err)
	}
	page, err := c.loadHints(ctx, f.vault, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.tx.Exec("DELETE FROM files"); err != nil {
		t.Fatal(err)
	}
	for i, row := range page.rows {
		id := fmt.Sprintf("%x", page.raw[i*hintRecordBytes:][:32])
		if err = c.saveFile(ctx, f.vault, id, row.file); err != nil {
			t.Fatal(err)
		}
	}
	if c.noLegacyHints {
		t.Fatal("local legacy write not visible")
	}
	if err = c.tx.Commit(); err != nil {
		t.Fatal(err)
	}
	c.close()
	c = open()
	if c.noLegacyHints {
		t.Fatal("missed v0.4 file hints")
	}
	c.close()
	_, stats := f.backup(t)
	if stats.CacheHitFiles != count || stats.ReadBytes != 0 {
		t.Fatal(stats)
	}
	c = open()
	if err = c.tx.QueryRow("SELECT id FROM files WHERE id LIKE 'g1:%'").Scan(&key); err != nil {
		t.Fatal("legacy hints not migrated", err)
	}
	page, err = c.loadHints(ctx, f.vault, key)
	if err != nil || len(page.rows) != count {
		t.Fatal(err)
	}
	for _, r := range page.rows {
		if !c.livePacks[r.pack] {
			t.Fatal("unresolved after migration")
		}
	}
	c.close()
}

func BenchmarkVerifiedPackLocations(b *testing.B) {
	f := setup(b)
	ctx := b.Context()
	c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		b.Fatal(err)
	}
	defer c.close()
	idx, ids := testIndex(b, f, entriesPerPage)
	if err = c.register(ctx, strings.Repeat("a", 64), idx); err != nil {
		b.Fatal(err)
	}
	saved := c.recent
	for _, reuse := range []bool{false, true} {
		c.recent = recentChunks{}
		if reuse {
			c.recent = saved
		}
		b.Run(fmt.Sprintf("reuse=%t", reuse), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				w := writer{cache: c, ctx: ctx}
				if err := w.indexPage([]model.Entry{{Chunks: ids}}, nil); err != nil || len(w.snap.Packs) != 1 {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkBatchChunkMisses(b *testing.B) {
	f := setup(b)
	ctx := context.Background()
	c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		b.Fatal(err)
	}
	defer c.close()
	c.residentLimit = 4096
	idx, ids := testIndex(b, f, 8192)
	if err = c.register(ctx, strings.Repeat("a", 64), idx); err != nil {
		b.Fatal(err)
	}
	var reads []smallRead
	for i := range smallBatchSize {
		chunk := f.vault.ID("chunk", []byte(fmt.Sprintf("new-%d", i)))
		if i%10 == 0 {
			chunk = ids[i]
		}
		reads = append(reads, smallRead{chunk: chunk})
	}
	saved := c.filter
	for _, use := range []bool{false, true} {
		c.filter = chunkFilter{}
		if use {
			c.filter = saved
		}
		b.Run(fmt.Sprintf("filtered=%t", use), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				c.batchChunks = nil
				if err := c.prefetchChunks(ctx, reads); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Compare the same duplicate batch with the window evicted and still live.
func BenchmarkRecentBatchPrefetch(b *testing.B) {
	f := setup(b)
	ctx := context.Background()
	c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		b.Fatal(err)
	}
	defer c.close()
	c.small = nil
	idx, ids := testIndex(b, f, smallBatchSize)
	if err := c.register(ctx, strings.Repeat("a", 64), idx); err != nil {
		b.Fatal(err)
	}
	reads := make([]smallRead, len(ids))
	for i, id := range ids {
		reads[i].chunk = id
	}
	live := c.recent
	for _, recent := range []bool{false, true} {
		c.recent = recentChunks{}
		if recent {
			c.recent = live
		}
		b.Run(fmt.Sprintf("recent=%t", recent), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				c.batchChunks = nil
				if err := c.prefetchChunks(ctx, reads); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// A shifting date partition must not require rereading every later file
// when several full batches of names are inserted or removed at the front.
func TestMultiPageHintDisplacement(t *testing.T) {
	f := setup(t)
	f.opt.Workers, f.opt.StreamManifest = 2, true
	const original = 12 * smallBatchSize
	const shift = 5*smallBatchSize + 41
	item := func(i int) string { return filepath.Join(f.source, fmt.Sprintf("file-%05d", i)) }
	for i := range original {
		write(t, item(i+shift), []byte(fmt.Sprint(i)))
	}
	f.backup(t)
	for i := range shift {
		write(t, item(i), []byte(fmt.Sprint(i+original)))
	}
	_, st := f.backup(t)
	if st.SourceReadFiles != shift || st.CacheHitFiles != original {
		t.Fatal(st)
	}
	for i := range shift {
		if err := os.Remove(item(i)); err != nil {
			t.Fatal(err)
		}
	}
	write(t, item(shift+78), []byte("updated while deleting"))
	point, st := f.backup(t)
	if st.SourceReadFiles != 1 || st.CacheHitFiles != original-1 {
		t.Fatal(st)
	}
	snap, err := ReadSnapshot(t.Context(), f.store, f.vault, point.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range snap.Entries {
		if entry.Kind != "file" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(f.source, filepath.Base(entry.Path)))
		if err != nil || len(entry.Chunks) != 1 || entry.Chunks[0] != f.vault.ID("chunk", data) {
			t.Fatalf("file %q: %v", entry.Path, err)
		}
	}
}

func TestGrowingIndexSwitchBoundedAndExact(t *testing.T) {
	const n = 1 << 18
	c := cache{residentLimit: 1 << 20, small: make(map[[32]byte]struct{}, n)}
	for i := range n {
		k := sha256.Sum256([]byte(fmt.Sprint(i)))
		c.small[k] = struct{}{}
	}
	extra := strings.Repeat("a", 64)
	c.updateMembership(map[string]int64{extra: 1})
	if c.small != nil || len(c.filter.words) != 2*n || c.filter.absent(extra) {
		t.Fatal("unbounded or incomplete transition")
	}
	for _, i := range []int{0, 255, 65536, n - 1} {
		k := sha256.Sum256([]byte(fmt.Sprint(i)))
		if c.filter.absent(fmt.Sprintf("%x", k)) {
			t.Fatal("lost known key", i)
		}
	}
}
