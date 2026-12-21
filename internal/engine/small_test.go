package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

func TestReaderLimit(t *testing.T) {
	for _, c := range []struct{ workers, cpu, mib, want int }{{1, 8, 8192, 1}, {16, 12, 128, 2}, {16, 1, 4096, 1}, {4, 8, 4096, 4}, {8, 6, 1024, 6}, {4, 8, 1, 1}} {
		if got := readerLimit(c.workers, c.cpu, uint64(c.mib)<<20); got != c.want {
			t.Fatal(c, got)
		}
	}
}

func TestSmallBatchMatchesSingleFileCacheKeys(t *testing.T) {
	f := setup(t)
	f.opt.StreamManifest = true
	f.opt.Host = strings.Repeat("host-", 12)
	// A full page followed by a short batch using individual records.
	// Alternate long and short keys to expose any stale suffix in the buffer.
	const count = smallBatchSize + 9
	for i := range count {
		name := fmt.Sprintf("item-%03d-%s.bin", i, strings.Repeat("x", 64*(i%2)))
		write(t, filepath.Join(f.source, name), []byte(name))
	}
	// Source pacing routes each file through the ordinary single-file writer.
	f.opt.PaceSource = func(context.Context, int) error { return nil }
	first, _ := f.backup(t)
	f.opt.PaceSource = nil
	for range 2 {
		snap, st := f.backup(t)
		if st.CacheHitFiles != count || st.SourceReadFiles != 0 || st.ReadBytes != 0 || len(snap.Entries) != len(first.Entries) {
			t.Fatal(st)
		}
		for i, entry := range first.Entries {
			got := snap.Entries[i]
			if got.Path != entry.Path || !slices.Equal(got.Chunks, entry.Chunks) {
				t.Fatalf("entry %q differs: %+v", entry.Path, got)
			}
		}
	}
	f.opt.Host += "other"
	if _, st := f.backup(t); st.CacheHitFiles != 0 || st.SourceReadFiles != count {
		t.Fatal(st)
	}
}

func TestSmallBatchValidation(t *testing.T) {
	f := setup(t)
	f.opt.Workers = 4
	f.opt.StreamManifest = true
	f.opt.ExtendedMetadata = true
	path := func(i int) string { return filepath.Join(f.source, fmt.Sprintf("test-%03d", i)) }
	for i := range 260 {
		write(t, path(i), []byte("repeated"))
	}
	f.opt.ExcludePaths = append(f.opt.ExcludePaths, path(17))
	changed := false
	f.opt.Progress = func(st model.Stats) {
		if !changed && st.CurrentPath == "root/test-032" {
			changed = true
			write(t, path(32), []byte("changed in flight"))
			if err := os.Remove(path(33)); err != nil {
				t.Fatal(err)
			}
		}
	}
	snap, st := f.backup(t)
	if !changed || st.Files != 258 || st.SkippedSourceEntries != 1 || st.TransientOmissions != 1 || st.NewBytes != int64(len("repeatedchanged in flight")) {
		t.Fatalf("%+v", st)
	}
	check := func(snap model.Snapshot) {
		got, err := ReadSnapshot(t.Context(), f.store, f.vault, snap.ID)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, e := range got.Entries {
			if e.Kind != "file" {
				continue
			}
			count++
			want := "repeated"
			switch e.Path {
			case "root/test-017", "root/test-033":
				t.Fatal("unexpected file", e.Path)
			case "root/test-032":
				want = "changed in flight"
			}
			if len(e.Chunks) != 1 || e.Chunks[0] != f.vault.ID("chunk", []byte(want)) {
				t.Fatal(e.Path)
			}
		}
		if count != 258 {
			t.Fatal(count)
		}
	}
	check(snap)
	snap, st = f.backup(t)
	if st.UploadedBytes != 0 || st.ReusedBytes != st.ProcessedBytes {
		t.Fatal(st)
	}
	check(snap)
	for i := range 260 {
		if i != 17 && i != 33 {
			write(t, path(i), []byte("replacement"))
		}
	}
	snap, st = f.backup(t)
	if st.Files != 258 || st.NewBytes != int64(len("replacement")) || snap.ChangeAlert == "" {
		t.Fatalf("missed mass modification: %+v %q", st, snap.ChangeAlert)
	}
}

type pageBarrier struct {
	store.Store
	hits   atomic.Int32
	second chan struct{}
	fail   bool
}

func (s *pageBarrier) PutNew(ctx context.Context, key string, data []byte) error {
	if strings.HasPrefix(key, "pages/") {
		switch s.hits.Add(1) {
		case 1:
			select {
			case <-s.second:
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Second):
				return errors.New("second page never queued")
			}
			if s.fail {
				return errors.New("rejected page")
			}
		case 2:
			close(s.second)
		}
	}
	return s.Store.PutNew(ctx, key, data)
}
func TestPagePipelineOrderedAndAtomic(t *testing.T) {
	for _, fail := range []bool{false, true} {
		f := setup(t)
		barrier := &pageBarrier{Store: f.store, second: make(chan struct{}), fail: fail}
		b := writer{ctx: t.Context(), s: barrier, v: f.vault, opt: f.opt, snap: model.Snapshot{Host: "host", Job: "docs", Created: time.Now().UTC()}}
		b.startPacks(2)
		defer b.stopPacks()
		for i := range 3 {
			b.snap.Entries = []model.Entry{{Kind: "file", Path: fmt.Sprint(i), Mtime: b.snap.Created, Mode: 0600}}
			if err := b.writePage(); err != nil {
				t.Fatal(err)
			}
		}
		err := b.finishPages()
		if barrier.hits.Load() < 2 {
			t.Fatal("missing overlap")
		}
		if fail {
			if err == nil || !strings.Contains(err.Error(), "rejected page") {
				t.Fatal(err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := loadPages(t.Context(), f.store, f.vault, &b.snap); err != nil {
			t.Fatal(err)
		}
		if len(b.snap.Entries) != 3 {
			t.Fatal(len(b.snap.Entries))
		}
		for i, e := range b.snap.Entries {
			if e.Path != fmt.Sprint(i) {
				t.Fatal(e.Path)
			}
		}
	}
}

type corruptPageStore struct{ store.Store }

func (s corruptPageStore) Get(ctx context.Context, key string) ([]byte, error) {
	data, err := s.Store.Get(ctx, key)
	if strings.HasPrefix(key, "pages/") && len(data) > 0 {
		data[len(data)-1] ^= 1
	}
	return data, err
}

func TestPageVerificationBeforeCommit(t *testing.T) {
	f := setup(t)
	for i := range entriesPerPage {
		write(t, filepath.Join(f.source, fmt.Sprint(i)), []byte("item"))
	}
	f.opt.StreamManifest = true
	f.opt.BeforeCommit = func() { t.Fatal("commit before readback") }
	_, _, err := Backup(t.Context(), corruptPageStore{f.store}, f.vault, f.opt, f.job)
	if err == nil || !strings.Contains(err.Error(), "publish manifest page") {
		t.Fatal(err)
	}
	if snaps, err := ListSnapshots(t.Context(), f.store, f.vault); err != nil || len(snaps) > 0 {
		t.Fatal(err, len(snaps))
	}
	f.opt.BeforeCommit = nil
	f.opt.Workers = 1
	snap, st := f.backup(t)
	if snap.Version != 2 || st.Files != entriesPerPage {
		t.Fatal(snap.Version, st)
	}
}

func TestBatchedFileAuthentication(t *testing.T) {
	f := setup(t)
	for i := range 128 {
		write(t, filepath.Join(f.source, fmt.Sprint(i)), []byte("checked"))
	}
	f.backup(t)
	c, err := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.tx.Exec("UPDATE files SET entry=x'00'"); err != nil {
		t.Fatal(err)
	}
	if err = c.tx.Commit(); err != nil {
		t.Fatal(err)
	}
	c.close()
	_, _, err = Backup(t.Context(), f.store, f.vault, f.opt, f.job)
	if err == nil || !strings.Contains(err.Error(), "unauthenticated local cache") {
		t.Fatal(err)
	}
}

func TestChangePages(t *testing.T) {
	f := setup(t)
	b := writer{ctx: t.Context(), v: f.vault, opt: f.opt, snap: model.Snapshot{Host: "host", Job: "docs"}}
	open := func() {
		c, err := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
		if err != nil {
			t.Fatal(err)
		}
		b.cache = c
	}
	open()
	if err := b.beginChanges(t.Context()); err != nil {
		t.Fatal(err)
	}
	x := b.changes
	const count = changePageSize/24 + 3
	for i := range count {
		x.add(model.Entry{Kind: "file", Path: fmt.Sprint(i)})
	}
	if len(x.pages) != 1 || len(x.rows) != 72 {
		t.Fatal(len(x.pages), len(x.rows))
	}
	if err := b.cache.tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := b.saveChanges(); err != nil {
		t.Fatal(err)
	}
	b.cache.close()
	open()
	if err := b.beginChanges(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b.changes.count != count || len(b.changes.previous) != count {
		t.Fatal("partial baseline")
	}
	if _, err := b.cache.tx.Exec("DELETE FROM change_pages WHERE part=1"); err != nil {
		t.Fatal(err)
	}
	if err := b.beginChanges(t.Context()); err == nil {
		t.Fatal("missing page accepted")
	}
	b.cache.close()
}

// Exercise the single-value SQLite limit without creating millions of files.
// Reuse the same input buffer to isolate the persistence and reload costs.
func TestLargeChangeIndex(t *testing.T) {
	if os.Getenv("SOVREL_CHANGE_VOLUME") != "1" {
		t.Skip("requires 3 GiB of temporary disk space")
	}
	const count = 44374741
	f := setup(t)
	b := writer{ctx: t.Context(), v: f.vault, opt: f.opt, snap: model.Snapshot{Host: "host", Job: "docs"}}
	open := func() {
		c, err := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
		if err != nil {
			t.Fatal(err)
		}
		b.cache = c
		if err := b.beginChanges(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	open()
	block := make([]byte, changePageSize)
	for range count * 24 / changePageSize {
		b.changes.pages = append(b.changes.pages, block)
	}
	b.changes.rows = block[:count*24%changePageSize]
	if err := b.cache.tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := b.saveChanges(); err != nil {
		t.Fatal(err)
	}
	b.cache.close()
	open()
	defer b.cache.close()
	if got := b.changes.count; got != count || b.changes.extensions[0] != -count {
		t.Fatal(got)
	}
	t.Logf("Round-tripped %d records (%d bytes)", count, count*24)
}

func TestSmallBatchRejectsProtectedReplacement(t *testing.T) {
	f := setup(t)
	f.opt.Workers = 4
	for i := range smallBatchSize {
		write(t, filepath.Join(f.source, fmt.Sprintf("file-%03d", i)), []byte("ok"))
	}
	secret := f.opt.ExcludePaths[0]
	replaced := false
	f.opt.Progress = func(st model.Stats) {
		if replaced || st.CurrentPath != "root/file-005" {
			return
		}
		replaced = true
		name := filepath.Join(f.source, "file-005")
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(secret, name); err != nil {
			t.Fatal(err)
		}
	}
	point, st := f.backup(t)
	if !replaced || point.OmittedEntries() != 1 || st.ReadBytes != 2*(smallBatchSize-1) || st.Files != smallBatchSize-1 {
		t.Fatalf("unexpected batch result: %+v", st)
	}
	for _, entry := range point.Entries {
		if entry.Path == "root/file-005" {
			t.Fatal("protected file accepted")
		}
	}
}

func TestSmallBatchCancellation(t *testing.T) {
	f := setup(t)
	for i := range smallBatchSize {
		write(t, filepath.Join(f.source, fmt.Sprintf("file-%03d", i)), []byte("ok"))
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.opt.Progress = func(st model.Stats) {
		if st.CurrentPath == "root/file-010" {
			cancel()
		}
	}
	if _, _, err := Backup(ctx, f.store, f.vault, f.opt, f.job); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if snaps, err := ListSnapshots(t.Context(), f.store, f.vault); err != nil || len(snaps) > 0 {
		t.Fatal(err, len(snaps))
	}
	point, st := f.backup(t)
	if point.OmittedEntries() != 0 || st.Files != smallBatchSize {
		t.Fatal(st)
	}
}

func TestBatchReads(t *testing.T) {
	f := setup(t)
	root, err := os.OpenRoot(f.source)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	items := make([]sourceItem, smallBatchSize)
	var miss []int
	for j := range items {
		// Leave the cached slots without a readable source. Visiting one
		// would turn an authenticated cache hit into a failed read.
		if j%3 == 0 {
			continue
		}
		name := fmt.Sprintf("item-%03d", j)
		abs := filepath.Join(f.source, name)
		write(t, abs, []byte(name))
		info, err := root.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
		e := sourceEntry("root/"+name, info)
		e.Kind, e.Size = "file", info.Size()
		items[j] = sourceItem{Root: root, Rel: name, Abs: abs, Entry: e, Info: info}
		miss = append(miss, j)
	}
	if err := os.Remove(items[7].Abs); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(miss)
	w := &writer{ctx: t.Context(), v: f.vault, opt: f.opt}
	for _, workers := range []int{1, 2, 4, 16} {
		reads := make([]smallRead, len(items))
		if err := w.readMisses(items, reads, miss, workers); err != nil {
			t.Fatal(err)
		}
		for j, r := range reads {
			switch {
			case j%3 == 0:
				if r.err != nil || r.chunk != "" || r.data != nil {
					t.Fatalf("visited cached slot %d", j)
				}
			case j == 7:
				if !errors.Is(r.err, os.ErrNotExist) || r.chunk != "" {
					t.Fatalf("missing file: %+v", r)
				}
			default:
				name := items[j].Rel
				if r.err != nil || string(r.data) != name || r.chunk != f.vault.ID("chunk", []byte(name)) {
					t.Fatalf("workers=%d slot=%d: %v", workers, j, r.err)
				}
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w.ctx = ctx
	if err := w.readMisses(items, make([]smallRead, len(items)), miss, 4); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
