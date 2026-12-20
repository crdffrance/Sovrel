package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	mathrand "math/rand"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type fixture struct {
	store  store.Store
	vault  *vault.Vault
	opt    model.Options
	source string
	job    model.Job
}

func setup(t testing.TB) *fixture {
	t.Helper()
	dir := t.TempDir()
	s, e := store.New(t.Context(), store.Config{LocalPath: filepath.Join(dir, "repo")})
	if e != nil {
		t.Fatal(e)
	}
	if closer, ok := s.(io.Closer); ok {
		t.Cleanup(func() { _ = closer.Close() })
	}
	pub := filepath.Join(dir, "public")
	if e = vault.Keygen(filepath.Join(dir, "private"), pub); e != nil {
		t.Fatal(e)
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	secret := filepath.Join(dir, "control")
	if e = os.WriteFile(secret, key, 0600); e != nil {
		t.Fatal(e)
	}
	if e = privatefile.Restrict(secret, 0600); e != nil {
		t.Fatal(e)
	}
	v, e := vault.Init(t.Context(), s, filepath.Join(dir, "local"), secret, pub, false)
	if e != nil {
		t.Fatal(e)
	}
	source := filepath.Join(dir, "source")
	if e = os.Mkdir(source, 0700); e != nil {
		t.Fatal(e)
	}
	return &fixture{s, v, model.Options{Host: "host", CacheDir: filepath.Join(dir, "cache"), ExcludePaths: []string{secret}}, source, model.Job{Name: "files", Roots: []model.Root{{Name: "root", Path: source}}}}
}
func (f *fixture) backup(t *testing.T) (model.Snapshot, model.Stats) {
	t.Helper()
	sn, st, e := Backup(t.Context(), f.store, f.vault, f.opt, f.job)
	if e != nil {
		t.Fatal(e)
	}
	return sn, st
}
func write(t *testing.T, path string, b []byte) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
}

func TestBackupHandlesLegacySourceSnapshotModes(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.source, "document.txt"), []byte("live source"))
	f.opt.SourceSnapshots = "required"
	if _, _, err := Backup(t.Context(), f.store, f.vault, f.opt, f.job); err == nil || !strings.Contains(err.Error(), "source_snapshots: off") {
		t.Fatalf("expected a required-snapshot backup to stop before using live files, got %v", err)
	}
	snapshots, err := ListSnapshots(t.Context(), f.store, f.vault)
	if err != nil || len(snapshots) != 0 {
		t.Fatalf("the refused backup left a restore point: %v, %v", snapshots, err)
	}
	f.opt.SourceSnapshots = "auto"
	var warning string
	f.opt.Warning = func(message string) { warning = message }
	point, stats := f.backup(t)
	if point.SourceConsistency != "live" || stats.Files != 1 || !strings.Contains(warning, "backing up live files") {
		t.Fatalf("expected a live backup with a warning, got mode=%q files=%d warning=%q", point.SourceConsistency, stats.Files, warning)
	}
}

func TestBackupContinuesWhenAFileDisappears(t *testing.T) {
	f := setup(t)
	vanished := filepath.Join(f.source, "vanished.txt")
	write(t, vanished, []byte("removed while scanning"))
	write(t, filepath.Join(f.source, "working.txt"), []byte("still backed up"))
	var removed bool
	var warning string
	f.opt.Progress = func(stats model.Stats) {
		if stats.CurrentPath == "root/vanished.txt" && !removed {
			removed = true
			if err := os.Remove(vanished); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.opt.Warning = func(message string) { warning = message }
	point, stats := f.backup(t)
	if !removed || stats.TransientOmissions != 1 || stats.Files != 1 || point.SkippedSourceEntries != 1 || !slices.Equal(point.SkippedSourcePaths, []string{"root/vanished.txt"}) {
		t.Fatalf("expected one regular file and one skipped entry: %+v, %+v", point, stats)
	}
	if !strings.Contains(warning, "vanished.txt") {
		t.Fatalf("missing source warning: %q", warning)
	}
}

func TestBackupContinuesWhenAnotherSourceIsUnavailable(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.source, "readable.txt"), []byte("still backed up"))
	missing := model.Root{Name: "missing", Path: filepath.Join(t.TempDir(), "unmounted")}
	f.job.Roots = append([]model.Root{missing}, f.job.Roots...)
	var warnings []string
	f.opt.Warning = func(message string) { warnings = append(warnings, message) }
	point, stats := f.backup(t)
	if stats.TransientOmissions != 0 || stats.Files != 1 || point.SkippedSourceEntries != 1 || !slices.Equal(point.SkippedSourcePaths, []string{"missing"}) ||
		!slices.ContainsFunc(point.Entries, func(e model.Entry) bool { return e.Path == "root/readable.txt" }) {
		t.Fatalf("expected the available source to be saved and the other reported: %+v, %+v", point, stats)
	}
	if !strings.Contains(strings.Join(warnings, "\n"), missing.Path) {
		t.Fatalf("missing source path in warnings: %v", warnings)
	}
	f.job.Roots = []model.Root{missing}
	if _, _, err := Backup(t.Context(), f.store, f.vault, f.opt, f.job); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected a backup error when no source is available: %v", err)
	}
	if points, err := ListSnapshots(t.Context(), f.store, f.vault); err != nil || len(points) != 1 || points[0].ID != point.ID {
		t.Fatalf("an unavailable sole source should not produce an empty point: %v, %v", points, err)
	}
}

func TestDedupFilterRebuildAndLinks(t *testing.T) {
	f := setup(t)
	r := &f.job.Roots[0]
	r.Include = []string{"Docs", "deep/**/keep.txt"}
	r.Exclude = []string{"**/#recycle", "**/*.tmp"}
	payload := bytes.Repeat([]byte("incremental backup\n"), 1000)
	write(t, filepath.Join(f.source, "Docs", "one"), payload)
	write(t, filepath.Join(f.source, "Docs", "#recycle", "lost"), payload)
	write(t, filepath.Join(f.source, "other"), payload)
	write(t, filepath.Join(f.source, "deep", "a", "b", "keep.txt"), payload)
	write(t, filepath.Join(f.source, "deep", "a", "b", "lost.txt"), payload)
	if e := os.Link(f.opt.ExcludePaths[0], filepath.Join(f.source, "Docs", "secret-alias")); e != nil {
		t.Fatal(e)
	}
	if e := os.Link(filepath.Join(f.source, "Docs", "one"), filepath.Join(f.source, "Docs", "two")); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink("/outside", filepath.Join(f.source, "Docs", "link")); e != nil {
		t.Fatal(e)
	}
	var dry bytes.Buffer
	if e := Preview(t.Context(), f.opt, f.job, &dry); e != nil {
		t.Fatal(e)
	}
	sn, st := f.backup(t)
	if st.NewBytes != int64(len(payload)) || st.SavedBytes == 0 || st.VerifiedBytes == 0 {
		t.Fatal(st)
	}
	paths := []string{}
	for _, it := range sn.Entries {
		paths = append(paths, it.Path)
		if !strings.Contains(dry.String(), "include\t"+it.Path+"\n") {
			t.Fatal("preview mismatch", it.Path)
		}
		if it.Path == "root/Docs/two" && (it.Kind != "hardlink" || it.Target != "root/Docs/one") {
			t.Fatalf("invalid link %+v", it)
		}
	}
	want := []string{"root", "root/Docs", "root/Docs/link", "root/Docs/one", "root/Docs/two", "root/deep", "root/deep/a", "root/deep/a/b", "root/deep/a/b/keep.txt"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths:\n%v\nwant:\n%v", paths, want)
	}
	_, warm := f.backup(t)
	if warm.ReadBytes != 0 || warm.UploadedBytes != 0 {
		t.Fatal(warm)
	}
	f.opt.CacheDir = filepath.Join(t.TempDir(), "fresh")
	f.opt.Compression = "off"
	_, cold := f.backup(t)
	if cold.ReadBytes == 0 || cold.UploadedBytes != 0 {
		t.Fatal(cold)
	}
	packKeys, e := f.store.List(t.Context(), "packs/")
	if e != nil || len(packKeys) != 1 {
		t.Fatal(packKeys, e)
	}
	chunks, e := ReadPack(t.Context(), f.store, f.vault, strings.TrimPrefix(packKeys[0], "packs/"))
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(chunks[f.vault.ID("chunk", payload)], payload) {
		t.Fatal("wrong pack data")
	}
	got, e := ReadSnapshot(t.Context(), f.store, f.vault, sn.ID)
	if e != nil || !reflect.DeepEqual(got, sn) {
		t.Fatal("invalid snapshot roundtrip", e)
	}
}

type corruptRead struct{ store.Store }

type concurrentPacks struct {
	store.Store
	active atomic.Int32
	max    atomic.Int32
	second chan struct{}
}

type concurrentSnapshotReads struct {
	store.Store
	active atomic.Int32
	max    atomic.Int32
	second chan struct{}
	once   sync.Once
}

func (s *concurrentSnapshotReads) Get(ctx context.Context, key string) ([]byte, error) {
	if !strings.HasPrefix(key, "commits/") && !strings.HasPrefix(key, "snapshots/") {
		return s.Store.Get(ctx, key)
	}
	n := s.active.Add(1)
	defer s.active.Add(-1)
	for {
		old := s.max.Load()
		if n <= old || s.max.CompareAndSwap(old, n) {
			break
		}
	}
	if n == 1 {
		select {
		case <-s.second:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	} else if n == 2 {
		s.once.Do(func() { close(s.second) })
	}
	return s.Store.Get(ctx, key)
}

func TestSnapshotPointerAndManifestReadConcurrently(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.source, "document"), []byte("content"))
	snap, _ := f.backup(t)
	tracked := &concurrentSnapshotReads{Store: f.store, second: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	got, err := ReadSnapshot(ctx, tracked, f.vault, snap.ID)
	if err != nil || got.ID != snap.ID || tracked.max.Load() != 2 {
		t.Fatalf("snapshot reads: id=%s max=%d err=%v", got.ID, tracked.max.Load(), err)
	}
}

func (s *concurrentPacks) PutNew(ctx context.Context, key string, data []byte) error {
	if !strings.HasPrefix(key, "packs/") {
		return s.Store.PutNew(ctx, key, data)
	}
	n := s.active.Add(1)
	defer s.active.Add(-1)
	for {
		old := s.max.Load()
		if n <= old || s.max.CompareAndSwap(old, n) {
			break
		}
	}
	if n == 1 {
		select {
		case <-s.second:
		case <-ctx.Done():
			return ctx.Err()
		}
	} else if n == 2 {
		close(s.second)
	}
	return s.Store.PutNew(ctx, key, data)
}

func TestConcurrentPacksPreserveDedupAndSnapshot(t *testing.T) {
	f := setup(t)
	f.opt.Workers = 2
	f.opt.Compression = "off"
	var first []byte
	rng := mathrand.New(mathrand.NewSource(42))
	for i := range 12 {
		data := make([]byte, 1<<20)
		if _, err := rng.Read(data); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = data
		}
		write(t, filepath.Join(f.source, fmt.Sprintf("%02d", i)), data)
	}
	write(t, filepath.Join(f.source, "zz-duplicate"), first)
	tracked := &concurrentPacks{Store: f.store, second: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	snap, stats, err := Backup(ctx, tracked, f.vault, f.opt, f.job)
	if err != nil {
		t.Fatal(err)
	}
	if tracked.max.Load() != 2 {
		t.Fatalf("expected two concurrent pack uploads, got %d", tracked.max.Load())
	}
	if stats.NewBytes != 12<<20 || stats.ReusedBytes < 1<<20 {
		t.Fatalf("duplicate was uploaded again: %+v", stats)
	}
	got, err := ReadSnapshot(ctx, f.store, f.vault, snap.ID)
	if err != nil || !reflect.DeepEqual(got, snap) {
		t.Fatal("snapshot roundtrip failed", err)
	}
	var original, duplicate []string
	for _, entry := range snap.Entries {
		switch entry.Path {
		case "root/00":
			original = entry.Chunks
		case "root/zz-duplicate":
			duplicate = entry.Chunks
		}
	}
	if len(original) == 0 || !slices.Equal(original, duplicate) {
		t.Fatal("duplicate file has different chunk IDs")
	}
}

func (c corruptRead) Get(ctx context.Context, key string) ([]byte, error) {
	data, e := c.Store.Get(ctx, key)
	if strings.HasPrefix(key, "packs/") && e == nil {
		data[len(data)-1] ^= 1
	}
	return data, e
}
func TestRejectBrokenReadbackAndReplayOrphan(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.source, "x"), []byte("body"))
	if _, _, e := Backup(t.Context(), corruptRead{f.store}, f.vault, f.opt, f.job); e == nil {
		t.Fatal("bad readback accepted")
	}
	keys, e := f.store.List(t.Context(), "commits/")
	if e != nil || len(keys) != 0 {
		t.Fatal(keys, e)
	}
	keys, e = f.store.List(t.Context(), "packs/")
	if e != nil || len(keys) != 1 {
		t.Fatal(keys, e)
	}
	_, resumed := f.backup(t)
	if resumed.UploadedBytes != 0 {
		t.Fatal("orphan content uploaded again", resumed)
	}
}

func TestConcurrentPackFailureDoesNotPublish(t *testing.T) {
	f := setup(t)
	f.opt.Workers = 2
	f.opt.Compression = "off"
	data := make([]byte, 20<<20)
	if _, err := mathrand.New(mathrand.NewSource(9)).Read(data); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(f.source, "large"), data)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, _, err := Backup(ctx, corruptRead{f.store}, f.vault, f.opt, f.job); err == nil {
		t.Fatal("corrupted concurrent pack readback was accepted")
	}
	keys, err := f.store.List(ctx, "commits/")
	if err != nil || len(keys) != 0 {
		t.Fatal("failed backup published a snapshot", keys, err)
	}
	if _, _, err := Backup(ctx, f.store, f.vault, f.opt, f.job); err != nil {
		t.Fatal("failed backup could not be retried", err)
	}
}

func TestEstimateAcrossMultipleRoots(t *testing.T) {
	f := setup(t)
	f.opt.Workers = 2
	other := filepath.Join(t.TempDir(), "other")
	write(t, filepath.Join(f.source, "first"), []byte("one"))
	write(t, filepath.Join(other, "second"), []byte("two two"))
	f.job.Roots = append(f.job.Roots, model.Root{Name: "other", Path: other})
	files, size, err := Estimate(t.Context(), f.opt, f.job)
	if err != nil || files != 2 || size != 10 {
		t.Fatalf("parallel estimate: files=%d bytes=%d err=%v", files, size, err)
	}
}
func TestBestEffortSQLBackupRecordsConsistency(t *testing.T) {
	f := setup(t)
	f.job.Roots = nil
	f.job.Database = &model.Database{Name: "db", Consistency: model.SQLBestEffort}
	f.opt.Dump = func(_ context.Context, _ model.Job, consume func(io.Reader, time.Time) error) error {
		return consume(strings.NewReader("SELECT 1;"), time.Time{})
	}
	point, _ := f.backup(t)
	points, err := ListSnapshots(t.Context(), f.store, f.vault)
	if err != nil || len(points) != 1 || points[0].ID != point.ID || points[0].SourceConsistency != model.SQLBestEffort {
		t.Fatalf("best-effort snapshot metadata: %v, %v", points, err)
	}
}

func TestDatabaseFailureAndMissingMount(t *testing.T) {
	f := setup(t)
	f.job.Roots = nil
	f.job.Database = &model.Database{Name: "db"}
	f.opt.Dump = func(ctx context.Context, j model.Job, consume func(io.Reader, time.Time) error) error {
		if e := consume(strings.NewReader("half a dump"), time.Time{}); e != nil {
			return e
		}
		return errors.New("db process failed")
	}
	if _, _, e := Backup(t.Context(), f.store, f.vault, f.opt, f.job); e == nil {
		t.Fatal("failed dump accepted")
	}
	f.job.Database = nil
	f.job.Roots = []model.Root{{Name: "mounted", Path: f.source, Marker: "mounted.txt"}}
	if _, _, e := Backup(t.Context(), f.store, f.vault, f.opt, f.job); e == nil {
		t.Fatal("unmounted source accepted")
	}
	keys, e := f.store.List(t.Context(), "commits/")
	if e != nil || len(keys) != 0 {
		t.Fatal(keys, e)
	}
}

func TestBoundedCDCInsertion(t *testing.T) {
	f := setup(t)
	data := make([]byte, 32<<20)
	if _, e := mathrand.New(mathrand.NewSource(42)).Read(data); e != nil {
		t.Fatal(e)
	}
	name := filepath.Join(f.source, "large")
	write(t, name, data)
	a, first := f.backup(t)
	if first.SavedBytes != 0 {
		t.Fatal("unexpected random data compression", first)
	}
	write(t, name, append([]byte("changed prefix"), data...))
	b, second := f.backup(t)
	find := func(s model.Snapshot) []string { return s.Entries[len(s.Entries)-1].Chunks }
	one, two := find(a), find(b)
	if len(one) < 4 || len(two) < 4 || second.NewBytes >= 8<<20 || slices.Equal(one, two) {
		t.Fatal(first, second, len(one), len(two))
	}
}

func TestSourceReplacedBetweenScanAndOpen(t *testing.T) {
	dir := t.TempDir()
	name := "document"
	p := filepath.Join(dir, name)
	write(t, p, []byte("original"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the old inode alive while replacing the pathname with a new one
	// of the same size, so size alone is insufficient to identify the change.
	if err = os.Rename(p, p+".previous"); err != nil {
		t.Fatal(err)
	}
	write(t, p, []byte("modified"))
	f := setup(t)
	b := writer{ctx: t.Context(), v: f.vault, opt: f.opt}
	_, err = b.regular(sourceItem{Entry: model.Entry{Path: name, Kind: "file", Size: info.Size()}, Info: info, Root: root, Rel: name, Abs: p, Cautious: true})
	if err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("expected source replacement error, got %v", err)
	}
}

func TestSnapshotRootKeepsLogicalPathsAndExclusions(t *testing.T) {
	f := setup(t)
	frozen := filepath.Join(t.TempDir(), "frozen")
	write(t, filepath.Join(f.source, "document.txt"), []byte("new live contents"))
	write(t, filepath.Join(frozen, "document.txt"), []byte("frozen contents"))
	write(t, filepath.Join(frozen, "private.txt"), []byte("must not be included"))
	f.opt.ExcludePaths = append(f.opt.ExcludePaths, filepath.Join(f.source, "private.txt"))
	f.job.Roots[0].OriginalPath = f.source
	f.job.Roots[0].Path = frozen
	snap, _ := f.backup(t)
	if len(snap.Entries) != 2 || snap.Entries[1].Path != "root/document.txt" {
		t.Fatalf("snapshot root did not preserve logical archive paths: %+v", snap.Entries)
	}
	var restored bytes.Buffer
	packKeys, err := f.store.List(t.Context(), "packs/")
	if err != nil || len(packKeys) != 1 {
		t.Fatalf("expected one source pack: %v, %v", packKeys, err)
	}
	chunks, err := ReadPack(t.Context(), f.store, f.vault, strings.TrimPrefix(packKeys[0], "packs/"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range snap.Entries[1].Chunks {
		restored.Write(chunks[id])
	}
	if restored.String() != "frozen contents" {
		t.Fatalf("backup read live data: %q", restored.String())
	}
}

func TestReportBeforeWaitingForRepository(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	b := writer{ctx: ctx, lastReport: time.Now(), stats: model.Stats{ProcessedBytes: 42}}
	var seen int64
	b.opt.Progress = func(st model.Stats) { seen = st.ProcessedBytes; cancel() }
	if !errors.Is(b.collectPack(), context.Canceled) || seen != 42 {
		t.Fatalf("missing source progress before repository wait: %d", seen)
	}
}

func TestFileHintExpiryAfterPublish(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.source, "stable"), []byte("body"))
	f.backup(t)
	c, e := openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = c.tx.Exec("INSERT INTO files(id,entry,saved) VALUES('obsolete',x'00',1)"); e != nil {
		t.Fatal(e)
	}
	if e = c.tx.Commit(); e != nil {
		t.Fatal(e)
	}
	c.close()
	f.backup(t)
	c, e = openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{})
	if e != nil {
		t.Fatal(e)
	}
	defer c.close()
	var n int
	if e = c.tx.QueryRow("SELECT count(*) FROM files WHERE id='obsolete'").Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
}

func TestCacheWriterContention(t *testing.T) {
	f := setup(t)
	f.opt.CacheDir = filepath.Join(f.opt.CacheDir, "space # %")
	write(t, filepath.Join(f.source, "note"), []byte("original"))
	open := func() (*cache, error) { return openCache(t.Context(), f.store, f.vault, f.opt, &model.Stats{}) }
	first, e := open()
	if e != nil {
		t.Fatal(e)
	}
	defer first.close()
	if next, err := open(); !errors.Is(err, ErrCacheBusy) {
		if next != nil {
			next.close()
		}
		t.Fatalf("expected cache contention: %v", err)
	}
	done := make(chan struct{})
	go func() { time.Sleep(150 * time.Millisecond); first.close(); close(done) }()
	next, err := open()
	<-done
	if err != nil {
		t.Fatal(err)
	}
	next.close()
	f.backup(t)
	if points, e := ListSnapshots(t.Context(), f.store, f.vault); e != nil || len(points) != 1 {
		t.Fatal(e, len(points))
	}
}

func TestCacheProgressCountsOnlyAuthenticatedIndexes(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.source, "first"), []byte("first"))
	f.backup(t)
	write(t, filepath.Join(f.source, "second"), []byte("second"))
	f.backup(t)
	indexes, err := f.store.List(t.Context(), "indexes/")
	if err != nil || len(indexes) != 2 {
		t.Fatal(err, len(indexes))
	}
	f.opt.CacheDir = t.TempDir()
	var got [][2]int
	f.opt.CacheProgress = func(done, total int) { got = append(got, [2]int{done, total}) }
	_, stats := f.backup(t)
	if !slices.Equal(got, [][2]int{{0, 2}, {1, 2}, {2, 2}}) || stats.UploadedBytes != 0 {
		t.Fatal(got, stats)
	}
	got = nil
	f.backup(t)
	if !slices.Equal(got, [][2]int{{0, 0}}) {
		t.Fatal(got)
	}
	f.opt.CacheDir = t.TempDir()
	got = nil
	if err := f.store.Delete(t.Context(), indexes[0]); err != nil {
		t.Fatal(err)
	}
	// Recover an interrupted upload from its verified pack.
	f.backup(t)
	if !slices.Equal(got, [][2]int{{0, 2}, {1, 2}, {2, 2}}) {
		t.Fatal(got)
	}
}
