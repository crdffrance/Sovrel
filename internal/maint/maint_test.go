package maint

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type repository struct {
	s   store.Store
	v   *vault.Vault
	dir string
}

func setup(t *testing.T) repository {
	t.Helper()
	d := t.TempDir()
	s, err := store.New(t.Context(), store.Config{LocalPath: filepath.Join(d, "remote")})
	if err != nil {
		t.Fatal(err)
	}
	if closer, ok := s.(io.Closer); ok {
		t.Cleanup(func() { closer.Close() })
	}
	key := make([]byte, 32)
	rand.Read(key)
	priv, pub, local, secret := filepath.Join(d, "priv"), filepath.Join(d, "pub"), filepath.Join(d, "binding"), filepath.Join(d, "key")
	if err = os.WriteFile(secret, key, 0600); err != nil {
		t.Fatal(err)
	}
	if err = privatefile.Restrict(secret, 0600); err != nil {
		t.Fatal(err)
	}
	if err = vault.Keygen(priv, pub); err != nil {
		t.Fatal(err)
	}
	v, err := vault.Init(t.Context(), s, local, secret, pub, false)
	if err != nil {
		t.Fatal(err)
	}
	return repository{s, v, d}
}

// Seed historical generations in the repository's raw v1 manifest format to
// exercise retention against controlled dates without changing the system clock.
func (r repository) snapshot(t *testing.T, host, job string, age int, entries []model.Entry) string {
	t.Helper()
	return r.commitSnapshot(t, model.Snapshot{Version: 1, Host: host, Job: job, Created: time.Now().UTC().AddDate(0, 0, -age), Entries: entries})
}

func (r repository) commitSnapshot(t *testing.T, snap model.Snapshot) string {
	t.Helper()
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	id := r.v.ID("snapshot", b)
	frame := binary.BigEndian.AppendUint32([]byte{0}, uint32(len(b)))
	frame = append(frame, b...)
	for k, value := range map[string][]byte{"snapshots/" + id: frame, "commits/" + id: []byte(id)} {
		sealed, err := r.v.Seal(k, value)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.s.PutNew(t.Context(), k, sealed); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func TestRetentionPreservesLastCompleteBackup(t *testing.T) {
	r := setup(t)
	r.chunks(t, "expired data", "last complete file", "current data")
	expired := r.snapshot(t, "host", "files", 45, []model.Entry{r.file("expired.txt", "expired data")})
	complete := r.snapshot(t, "host", "files", 40, []model.Entry{r.file("complete.txt", "last complete file")})
	partial := r.commitSnapshot(t, model.Snapshot{
		Version: 1, Host: "host", Job: "files", Created: time.Now().UTC().Add(-time.Hour),
		Entries: []model.Entry{r.file("current.txt", "current data")}, SkippedLockedFiles: 1, SkippedLockedPaths: []string{"complete.txt"},
	})
	var omitted int64
	ctx := WithRestoreWarning(t.Context(), func(n int64) { omitted += n })
	if err := Restore(ctx, r.s, r.v, partial, "", t.TempDir()); err != nil || omitted != 1 {
		t.Fatal("restore by ID", err, omitted)
	}

	retention := map[string]int{"files": 30}
	if err := Prune(t.Context(), r.s, r.v, "host", retention, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ReadSnapshot(t.Context(), r.s, r.v, expired); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("older complete snapshot was not expired: %v", err)
	}
	if _, err := engine.ReadSnapshot(t.Context(), r.s, r.v, partial); err != nil {
		t.Fatalf("partial snapshot is missing: %v", err)
	}
	restored := filepath.Join(r.dir, "restored")
	if err := Restore(t.Context(), r.s, r.v, complete, "", restored); err != nil {
		t.Fatalf("last complete snapshot could not be restored after pruning: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(restored, "complete.txt")); err != nil || string(data) != "last complete file" {
		t.Fatalf("the last complete file did not survive pruning: %q, %v", data, err)
	}
	r.snapshot(t, "host", "files", 0, []model.Entry{r.file("current.txt", "current data")})
	if err := Prune(t.Context(), r.s, r.v, "host", retention, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ReadSnapshot(t.Context(), r.s, r.v, complete); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired snapshot should be removed once a newer complete one exists: %v", err)
	}
}

func (r repository) chunks(t *testing.T, text ...string) string {
	t.Helper()
	chunks := make(map[string][]byte)
	for _, s := range text {
		b := []byte(s)
		chunks[r.v.ID("chunk", b)] = b
	}
	id, err := engine.WritePack(t.Context(), r.s, r.v, chunks)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
func (r repository) file(name, body string) model.Entry {
	return model.Entry{Path: name, Kind: "file", Size: int64(len(body)), Chunks: []string{r.v.ID("chunk", []byte(body))}, Mtime: time.Unix(1600000000, 123456000).UTC(), Mode: 0640, UID: os.Getuid(), GID: os.Getgid()}
}

type countingPackStore struct {
	store.Store
	reads map[string]int
}

type metadataReads struct {
	store.Store
	mu    sync.Mutex
	gets  map[string]int
	lists map[string]int
}

func (s *metadataReads) Get(ctx context.Context, key string) ([]byte, error) {
	s.mu.Lock()
	s.gets[key]++
	s.mu.Unlock()
	return s.Store.Get(ctx, key)
}

func (s *metadataReads) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	s.lists[prefix]++
	s.mu.Unlock()
	return s.Store.List(ctx, prefix)
}

func TestVerifiedMetadataReusedByRetention(t *testing.T) {
	r := setup(t)
	r.chunks(t, "document")
	r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("document", "document")})
	remote := &metadataReads{Store: r.s, gets: make(map[string]int), lists: make(map[string]int)}
	cached := store.NewMetadataCache(remote, 64<<20)
	cacheDir := filepath.Join(r.dir, "verify-cache")
	if err := Verify(t.Context(), cached, r.v, cacheDir, 30, true, 4); err != nil {
		t.Fatal(err)
	}
	remote.mu.Lock()
	beforeGets := maps.Clone(remote.gets)
	beforeLists := maps.Clone(remote.lists)
	remote.mu.Unlock()
	if err := Prune(t.Context(), cached, r.v, "nas", map[string]int{"docs": 30}, true, io.Discard, 4); err != nil {
		t.Fatal(err)
	}
	remote.mu.Lock()
	defer remote.mu.Unlock()
	for key, count := range beforeGets {
		if strings.HasPrefix(key, "indexes/") || strings.HasPrefix(key, "commits/") || strings.HasPrefix(key, "snapshots/") {
			if remote.gets[key] != count {
				t.Fatalf("metadata %s fetched again: %d -> %d", key, count, remote.gets[key])
			}
		}
	}
	for prefix, count := range beforeLists {
		if remote.lists[prefix] != count {
			t.Fatalf("listing %s fetched again: %d -> %d", prefix, count, remote.lists[prefix])
		}
	}
}

func (s countingPackStore) Get(ctx context.Context, key string) ([]byte, error) {
	if id, ok := strings.CutPrefix(key, "packs/"); ok {
		s.reads[id]++
	}
	return s.Store.Get(ctx, key)
}

func TestRestoreReusesAndEvictsVerifiedPacks(t *testing.T) {
	r := setup(t)
	wantReads := map[string]int{}
	for body, reads := range map[string]int{"a": 1, "b": 2, "c": 1, "d": 1, "e": 1} {
		wantReads[r.chunks(t, body)] = reads
	}
	// Touch A before adding E. B is the oldest pack and must be fetched again.
	bodies := []string{"a", "b", "c", "d", "a", "e", "a", "b"}
	var entries []model.Entry
	for i, body := range bodies {
		entries = append(entries, r.file(strconv.Itoa(i), body))
	}
	id := r.snapshot(t, "nas", "docs", 0, entries)
	s := countingPackStore{r.s, make(map[string]int)}
	dest := t.TempDir()
	if err := Restore(t.Context(), s, r.v, id, "", dest, 1); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(s.reads, wantReads) {
		t.Errorf("pack GET counts = %v, want %v", s.reads, wantReads)
	}
	for i, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dest, entry.Path))
		if err != nil || string(data) != bodies[i] {
			t.Fatalf("restore %s: got %q, err %v", entry.Path, data, err)
		}
	}
}

func cachedRestoreFixture(t *testing.T) (repository, string, string, string) {
	t.Helper()
	r := setup(t)
	source := filepath.Join(r.dir, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "wanted.txt"), []byte("selected content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "other.txt"), []byte("other content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(source, "wanted.txt"), filepath.Join(source, "link.txt")); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(r.dir, "backup-cache")
	snap, _, err := engine.Backup(t.Context(), r.s, r.v, model.Options{Host: "nas", CacheDir: cacheDir}, model.Job{Name: "docs", Roots: []model.Root{{Name: "root", Path: source}}})
	if err != nil {
		t.Fatal(err)
	}
	packs, err := r.s.List(t.Context(), "packs/")
	if err != nil || len(packs) != 1 {
		t.Fatalf("expected one backup pack: %v, %v", packs, err)
	}
	return r, cacheDir, snap.ID, strings.TrimPrefix(packs[0], "packs/")
}

func TestSelectedRestoreUsesOnlyCachedPackIndex(t *testing.T) {
	r, cacheDir, id, selectedPack := cachedRestoreFixture(t)
	unrelatedPack := r.chunks(t, "unrelated content")
	remote := &metadataReads{Store: r.s, gets: make(map[string]int), lists: make(map[string]int)}
	dest := filepath.Join(r.dir, "selected")
	if err := RestoreWithCache(t.Context(), remote, r.v, id, "root/link.txt", dest, cacheDir, 4); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "root", "link.txt"))
	if err != nil || string(data) != "selected content" {
		t.Fatalf("selected hardlink restored as %q: %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "root", "other.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unselected file was restored: %v", err)
	}
	remote.mu.Lock()
	defer remote.mu.Unlock()
	if remote.gets["indexes/"+selectedPack] != 1 || remote.gets["indexes/"+unrelatedPack] != 0 || remote.lists["indexes/"] != 0 {
		t.Fatalf("selected restore scanned unrelated indexes: gets=%v lists=%v", remote.gets, remote.lists)
	}
}

func TestSelectedRestoreFallsBackWithoutCache(t *testing.T) {
	r, cacheDir, id, _ := cachedRestoreFixture(t)
	remote := &metadataReads{Store: r.s, gets: make(map[string]int), lists: make(map[string]int)}
	dest := filepath.Join(r.dir, "fallback")
	if err := RestoreWithCache(t.Context(), remote, r.v, id, "root/wanted.txt", dest, filepath.Join(cacheDir, "missing"), 4); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "root", "wanted.txt"))
	if err != nil || string(data) != "selected content" {
		t.Fatalf("fallback restored as %q: %v", data, err)
	}
	remote.mu.Lock()
	defer remote.mu.Unlock()
	if remote.lists["indexes/"] == 0 {
		t.Fatal("missing cache did not fall back to a complete remote scan")
	}
}

func TestSelectedRestoreFallsBackFromStaleCacheHint(t *testing.T) {
	r, cacheDir, id, _ := cachedRestoreFixture(t)
	unrelatedPack := r.chunks(t, "unrelated content")
	file := filepath.Join(cacheDir, "repo-"+r.v.ID("cache-dir", []byte(r.v.Fingerprint())), "index.db")
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	chunk := r.v.ID("chunk", []byte("selected content"))
	if _, err := db.Exec("UPDATE chunks SET pack=? WHERE id=?", unrelatedPack, chunk); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	remote := &metadataReads{Store: r.s, gets: make(map[string]int), lists: make(map[string]int)}
	dest := filepath.Join(r.dir, "stale")
	if err := RestoreWithCache(t.Context(), remote, r.v, id, "root/wanted.txt", dest, cacheDir, 4); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "root", "wanted.txt"))
	if err != nil || string(data) != "selected content" {
		t.Fatalf("stale hint restored as %q: %v", data, err)
	}
	remote.mu.Lock()
	defer remote.mu.Unlock()
	if remote.lists["indexes/"] == 0 {
		t.Fatal("stale cache hint did not trigger a complete remote scan")
	}
}

func TestSelectedRestoreRejectsCorruptPackWithCache(t *testing.T) {
	r, cacheDir, id, pack := cachedRestoreFixture(t)
	key := "packs/" + pack
	data, err := r.s.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err := r.s.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if err := r.s.PutNew(t.Context(), key, data); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(r.dir, "corrupt")
	if err := RestoreWithCache(t.Context(), r.s, r.v, id, "root/wanted.txt", dest, cacheDir, 4); err == nil {
		t.Fatal("corrupted remote pack was restored through a cache hint")
	}
	if _, err := os.Stat(filepath.Join(dest, "root", "wanted.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupted file was published: %v", err)
	}
	bad, err := latched(t.Context(), r.s)
	if err != nil || !bad {
		t.Fatalf("integrity failure was not recorded: %t, %v", bad, err)
	}
}

type concurrentPackReads struct {
	store.Store
	active   atomic.Int32
	max      atomic.Int32
	second   chan struct{}
	arrivals atomic.Int32
	gate     int32
	once     sync.Once
}

func (s *concurrentPackReads) Get(ctx context.Context, key string) ([]byte, error) {
	if !strings.HasPrefix(key, "packs/") {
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
	gate := max(2, s.gate)
	if s.arrivals.Add(1) == gate {
		s.once.Do(func() { close(s.second) })
	}
	select {
	case <-s.second:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return s.Store.Get(ctx, key)
}

func TestRestoreReadsIndependentPacksConcurrently(t *testing.T) {
	r := setup(t)
	r.chunks(t, "first")
	r.chunks(t, "second")
	id := r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("a", "first"), r.file("b", "second")})
	s := &concurrentPackReads{Store: r.s, second: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dest := t.TempDir()
	if err := Restore(ctx, s, r.v, id, "", dest, 2); err != nil {
		t.Fatal(err)
	}
	if s.max.Load() != 2 {
		t.Fatalf("pack reads did not overlap: %d", s.max.Load())
	}
	for name, want := range map[string]string{"a": "first", "b": "second"} {
		got, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil || string(got) != want {
			t.Fatalf("restored %s as %q: %v", name, got, err)
		}
	}
}

func TestRestoreAndVerificationReportAuthenticatedProgress(t *testing.T) {
	r := setup(t)
	r.chunks(t, "first")
	r.chunks(t, "second")
	id := r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("a", "first"), r.file("b", "second")})
	var restored []RestoreProgress
	var verified [][2]int
	totalBytes := int64(len("firstsecond"))
	if err := RestoreWithProgress(t.Context(), r.s, r.v, id, "", t.TempDir(), "", func(p RestoreProgress) {
		restored = append(restored, p)
	}, 2); err != nil {
		t.Fatal(err)
	}
	if len(restored) < 3 || restored[0] != (RestoreProgress{FilesTotal: 2, BytesTotal: totalBytes}) ||
		restored[len(restored)-1] != (RestoreProgress{FilesDone: 2, FilesTotal: 2, BytesDone: totalBytes, BytesTotal: totalBytes}) {
		t.Fatalf("restore progress: %v", restored)
	}
	if err := VerifyWithProgress(t.Context(), r.s, r.v, filepath.Join(r.dir, "verify-progress"), 30, true, func(done, total int) {
		verified = append(verified, [2]int{done, total})
	}, 2); err != nil {
		t.Fatal(err)
	}
	if len(verified) != 2 || verified[0] != [2]int{1, 2} || verified[1] != [2]int{2, 2} {
		t.Fatalf("verification progress: %v", verified)
	}
}

func TestRestorePrefetchesPacksOfOneFile(t *testing.T) {
	r := setup(t)
	r.chunks(t, "first")
	r.chunks(t, "second")
	entry := r.file("combined", "first")
	entry.Size = int64(len("firstsecond"))
	entry.Chunks = append(entry.Chunks, r.v.ID("chunk", []byte("second")))
	id := r.snapshot(t, "nas", "docs", 0, []model.Entry{entry})
	s := &concurrentPackReads{Store: r.s, second: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dest := t.TempDir()
	var sawPartialFile bool
	if err := RestoreWithProgress(ctx, s, r.v, id, entry.Path, dest, "", func(p RestoreProgress) {
		if p.FilesDone == 0 && p.FilesTotal == 1 && p.BytesDone == int64(len("first")) && p.BytesTotal == entry.Size {
			sawPartialFile = true
		}
	}, 2); err != nil {
		t.Fatal(err)
	}
	if !sawPartialFile {
		t.Fatal("restore progress did not advance inside the selected file")
	}
	got, err := os.ReadFile(filepath.Join(dest, "combined"))
	if err != nil || string(got) != "firstsecond" || s.max.Load() != 2 {
		t.Fatalf("single file prefetch: data=%q, max=%d, err=%v", got, s.max.Load(), err)
	}
}

func TestLargeRestorePrefetchesUpToWorkerBudgetWithoutCache(t *testing.T) {
	r := setup(t)
	entry := model.Entry{Path: "large.sql", Kind: "file", Mode: 0600, Mtime: time.Now().UTC()}
	var expected strings.Builder
	for i := range 12 {
		chunk := "fixture row " + strconv.Itoa(i) + "\n"
		r.chunks(t, chunk)
		entry.Chunks = append(entry.Chunks, r.v.ID("chunk", []byte(chunk)))
		entry.Size += int64(len(chunk))
		expected.WriteString(chunk)
	}
	snapshot := r.snapshot(t, "nas", "sql", 0, []model.Entry{entry})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dest := t.TempDir()
	reader := &concurrentPackReads{Store: r.s, second: make(chan struct{}), gate: 4}
	if err := Restore(ctx, reader, r.v, snapshot, "", dest, 4); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dest, entry.Path))
	if err != nil || string(got) != expected.String() || reader.max.Load() != 4 {
		t.Fatalf("restore bytes match=%t, maximum readers=%d, error=%v", string(got) == expected.String(), reader.max.Load(), err)
	}
}

func TestRestoreCorruptionDoesNotPublishFile(t *testing.T) {
	r := setup(t)
	pack := r.chunks(t, "content")
	id := r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("document", "content")})
	key := "packs/" + pack
	data, err := r.s.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err := r.s.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if err := r.s.PutNew(t.Context(), key, data); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := Restore(t.Context(), r.s, r.v, id, "", dest, 2); err == nil {
		t.Fatal("corrupted pack restored")
	}
	if _, err := os.Stat(filepath.Join(dest, "document")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupted file was published: %v", err)
	}
	bad, err := latched(t.Context(), r.s)
	if err != nil || !bad {
		t.Fatalf("integrity failure was not recorded: %t, %v", bad, err)
	}
}

func TestFullVerificationReadsPacksConcurrently(t *testing.T) {
	r := setup(t)
	r.chunks(t, "first")
	r.chunks(t, "second")
	s := &concurrentPackReads{Store: r.s, second: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := Verify(ctx, s, r.v, filepath.Join(r.dir, "verify-parallel"), 30, true, 2); err != nil {
		t.Fatal(err)
	}
	if s.max.Load() != 2 {
		t.Fatalf("verification reads did not overlap: %d", s.max.Load())
	}
}

func TestPruneReplacesIndependentPacksConcurrently(t *testing.T) {
	r := setup(t)
	r.chunks(t, "obsolete one", "keep one")
	r.chunks(t, "obsolete two", "keep two")
	r.snapshot(t, "nas", "docs", 30, []model.Entry{r.file("old-one", "obsolete one"), r.file("old-two", "obsolete two")})
	keep := r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("one", "keep one"), r.file("two", "keep two")})
	s := &concurrentPackReads{Store: r.s, second: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := Prune(ctx, s, r.v, "nas", map[string]int{"docs": 7}, true, io.Discard, 2); err != nil {
		t.Fatal(err)
	}
	if s.max.Load() != 2 {
		t.Fatalf("replacement pack reads did not overlap: %d", s.max.Load())
	}
	dest := t.TempDir()
	if err := Restore(ctx, r.s, r.v, keep, "", dest, 2); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"one": "keep one", "two": "keep two"} {
		got, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil || string(got) != want {
			t.Fatalf("retained %s: %q, %v", name, got, err)
		}
	}
}

func TestCorruptionBlocksPurgeUntilFullRecheck(t *testing.T) {
	r := setup(t)
	pid := r.chunks(t, "hello")
	r.snapshot(t, "nas", "photos", 0, []model.Entry{r.file("photo", "hello")})
	cache := filepath.Join(r.dir, "cache")
	if err := Verify(t.Context(), r.s, r.v, cache, 30, true); err != nil {
		t.Fatal(err)
	}
	key := "packs/" + pid
	good, err := r.s.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	bad := bytes.Clone(good)
	bad[len(bad)-1] ^= 1
	if err := r.s.PutNew(t.Context(), key, bad); err != nil {
		t.Fatal(err)
	}
	if err := Verify(t.Context(), r.s, r.v, cache, 30, true); err == nil {
		t.Fatal("corrupted pack passed")
	}
	if err := Prune(t.Context(), r.s, r.v, "nas", map[string]int{"photos": 1}, true, io.Discard); err == nil {
		t.Fatal("purged unhealthy repository")
	}
	if err := r.s.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if err := r.s.PutNew(t.Context(), key, good); err != nil {
		t.Fatal(err)
	}
	if err := Verify(t.Context(), r.s, r.v, cache, 30, false); err == nil {
		t.Fatal("normal scan cleared latch")
	}
	if err := Verify(t.Context(), r.s, r.v, cache, 30, true); err != nil {
		t.Fatal(err)
	}
	if err := Prune(t.Context(), r.s, r.v, "nas", map[string]int{"photos": 1}, true, io.Discard); err != nil {
		t.Fatal(err)
	}
}

type interruptedDelete struct {
	store.Store
	prefix string
}

func (s interruptedDelete) Delete(ctx context.Context, key string) error {
	if strings.HasPrefix(key, s.prefix) {
		return errors.New("injected interruption")
	}
	return s.Store.Delete(ctx, key)
}
func TestPruneMixedPackAndInterruptedDeletion(t *testing.T) {
	r := setup(t)
	oldPack := r.chunks(t, "obsolete", "survives")
	expired := r.snapshot(t, "nas", "docs", 20, []model.Entry{r.file("old", "obsolete")})
	keep := r.snapshot(t, "nas", "docs", 15, []model.Entry{r.file("keep", "survives")})
	other := r.snapshot(t, "server", "docs", 20, []model.Entry{r.file("other", "survives")})
	policy := map[string]int{"docs": 7}
	if err := Prune(t.Context(), r.s, r.v, "nas", policy, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ReadSnapshot(t.Context(), r.s, r.v, expired); err != nil {
		t.Fatal(err)
	}
	fault := interruptedDelete{r.s, "packs/"}
	if err := Prune(t.Context(), fault, r.v, "nas", policy, true, io.Discard); err == nil {
		t.Fatal("fault ignored")
	}
	if _, err := engine.ReadSnapshot(t.Context(), r.s, r.v, expired); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired snapshot retained: %v", err)
	}
	if err := Prune(t.Context(), r.s, r.v, "nas", policy, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Get(t.Context(), "packs/"+oldPack); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old mixed pack not removed: %v", err)
	}
	for _, id := range []string{keep, other} {
		if err := Restore(t.Context(), r.s, r.v, id, "", t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	if err := Verify(t.Context(), r.s, r.v, t.TempDir(), 30, true); err != nil {
		t.Fatal(err)
	}
}

func TestSubsetHardlinkAndDestinationSafety(t *testing.T) {
	r := setup(t)
	r.chunks(t, "content")
	directory := model.Entry{Path: "source", Kind: "dir", Mode: uint32(os.ModeDir | 0750), Mtime: time.Now(), UID: os.Getuid(), GID: os.Getgid()}
	data := r.file("source/one", "content")
	link := data
	link.Kind = "hardlink"
	link.Path = "source/two"
	link.Target = data.Path
	link.Chunks = nil
	sym := model.Entry{Path: "source/three", Kind: "symlink", Target: "../../external", UID: os.Getuid(), GID: os.Getgid(), Mtime: data.Mtime}
	id := r.snapshot(t, "nas", "docs", 0, []model.Entry{directory, data, link, sym})
	dest := t.TempDir()
	if err := Restore(t.Context(), r.s, r.v, id, link.Path, dest); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dest, link.Path))
	if err != nil || string(got) != "content" {
		t.Fatalf("restore selected hardlink %q: %v", got, err)
	}
	if _, err = os.Stat(filepath.Join(dest, data.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unselected canonical path written")
	}
	if err = Restore(t.Context(), r.s, r.v, id, link.Path, dest); err == nil {
		t.Fatal("overwrote existing file")
	}
	dest = t.TempDir()
	if err = Restore(t.Context(), r.s, r.v, id, "", dest); err != nil {
		t.Fatal(err)
	}
	a, err := os.Stat(filepath.Join(dest, data.Path))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(filepath.Join(dest, link.Path))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(a, b) || (runtime.GOOS != "windows" && a.Mode().Perm() != 0640) || (runtime.GOOS == "windows" && a.Mode().Perm()&0200 == 0) || !a.ModTime().Equal(data.Mtime) {
		t.Fatalf("metadata mismatch: %v", a)
	}
	target, err := os.Readlink(filepath.Join(dest, sym.Path))
	if err != nil || filepath.ToSlash(target) != sym.Target {
		t.Fatalf("symlink %q: %v", target, err)
	}
	dest = t.TempDir()
	external := t.TempDir()
	if err := os.Symlink(external, filepath.Join(dest, "source")); err != nil {
		t.Fatal(err)
	}
	if err := Restore(t.Context(), r.s, r.v, id, data.Path, dest); err == nil {
		t.Fatal("followed symlink parent")
	}
	if _, err := os.Stat(filepath.Join(external, "one")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("wrote outside destination")
	}
}

func TestScheduledCheckResumesAcrossDays(t *testing.T) {
	r := setup(t)
	r.chunks(t, "one")
	r.chunks(t, "two")
	r.chunks(t, "three")
	cache := filepath.Join(r.dir, "cache")
	ctx := t.Context()
	if err := Verify(ctx, r.s, r.v, cache, 3, false); err != nil {
		t.Fatal(err)
	}
	state, err := loadCycle(cache, r.v)
	if err != nil || len(state.Checked) != 1 {
		t.Fatalf("wrong first quota: %v %v", state, err)
	}
	if err := Verify(ctx, r.s, r.v, cache, 3, false); err != nil {
		t.Fatal(err)
	}
	state, err = loadCycle(cache, r.v)
	if err != nil || len(state.Checked) != 1 {
		t.Fatal("repeated quota on same day")
	}
	state.Start = state.Start.AddDate(0, 0, -2)
	state.LastRun = "previous"
	if err := saveCycle(cache, r.v, state); err != nil {
		t.Fatal(err)
	}
	if err := Verify(ctx, r.s, r.v, cache, 3, false); err != nil {
		t.Fatal(err)
	}
	state, err = loadCycle(cache, r.v)
	if err != nil || state.LastComplete.IsZero() {
		t.Fatal("cycle failed to complete")
	}
}

func TestVerificationLedgerRejectsSymlinkAndOversizeFile(t *testing.T) {
	r := setup(t)
	cache := t.TempDir()
	path := ledgerFile(cache, r.v)
	if err := os.Symlink("/dev/zero", path); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCycle(cache, r.v); err == nil {
		t.Fatal("followed a verification ledger symlink")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("ledger"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxCycleLedgerSize+1); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCycle(cache, r.v); err == nil {
		t.Fatal("read an oversized verification ledger")
	}
}

func TestDetachedManifestPreserved(t *testing.T) {
	r := setup(t)
	pid := r.chunks(t, "unique")
	id := r.snapshot(t, "nas", "docs", 5, []model.Entry{r.file("only", "unique")})
	cache := t.TempDir()
	if err := Verify(t.Context(), r.s, r.v, cache, 30, true); err != nil {
		t.Fatal(err)
	}
	key := "commits/" + id
	commit, err := r.s.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	// Even a different maintenance host with no previous local history
	// protects the manifest and all of its referenced data.
	if err := Prune(t.Context(), r.s, r.v, "nas", map[string]int{"docs": 1}, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Get(t.Context(), "packs/"+pid); err != nil {
		t.Fatal(err)
	}
	if err := Verify(t.Context(), r.s, r.v, cache, 30, true); err == nil {
		t.Fatal("missing known commit unnoticed")
	}
	if err := r.s.PutNew(t.Context(), key, commit); err != nil {
		t.Fatal(err)
	}
	if err := Verify(t.Context(), r.s, r.v, cache, 30, true); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedBetweenMarkerAndManifestDeletes(t *testing.T) {
	r := setup(t)
	r.chunks(t, "old", "new")
	old := r.snapshot(t, "nas", "docs", 8, []model.Entry{r.file("old", "old")})
	r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("new", "new")})
	cache := t.TempDir()
	if err := Verify(t.Context(), r.s, r.v, cache, 30, true); err != nil {
		t.Fatal(err)
	}
	policy := map[string]int{"docs": 1}
	if err := Prune(t.Context(), interruptedDelete{r.s, "snapshots/"}, r.v, "nas", policy, true, io.Discard); err == nil {
		t.Fatal("delete fault ignored")
	}
	if err := Verify(t.Context(), r.s, r.v, cache, 30, true); err != nil {
		t.Fatal("legitimate interrupted prune misclassified", err)
	}
	if err := Prune(t.Context(), r.s, r.v, "nas", policy, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Get(t.Context(), "snapshots/"+old); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old manifest retained: %v", err)
	}
	if _, err := r.s.Get(t.Context(), "retiring/"+old); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("intent retained: %v", err)
	}
}

func TestSimultaneousLossOfCommitAndManifestLatchesAcrossVerifiers(t *testing.T) {
	r := setup(t)
	r.chunks(t, "first", "last")
	r.snapshot(t, "nas", "docs", 5, []model.Entry{r.file("first", "first")})
	ctx := t.Context()
	cache := t.TempDir()
	if err := Verify(ctx, r.s, r.v, cache, 30, true); err != nil {
		t.Fatal(err)
	}
	// A second pass on the same UTC day must remember the new commit even
	// when no further payload scrubbing is due.
	lost := r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("last", "last")})
	if err := Verify(ctx, r.s, r.v, cache, 30, false); err != nil {
		t.Fatal(err)
	}
	original := make(map[string][]byte)
	for _, key := range []string{"commits/" + lost, "snapshots/" + lost} {
		b, err := r.s.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		original[key] = b
		if err := r.s.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	if err := Verify(ctx, r.s, r.v, cache, 30, false); err == nil {
		t.Fatal("missing commit and manifest passed")
	}
	if err := Prune(ctx, r.s, r.v, "nas", map[string]int{"docs": 1}, true, io.Discard); err == nil {
		t.Fatal("deleted data despite known loss")
	}
	cold := t.TempDir()
	if err := Verify(ctx, r.s, r.v, cold, 30, true); err == nil {
		t.Fatal("fresh verifier dismissed an unresolved known loss")
	}
	for key, b := range original {
		if err := r.s.PutNew(ctx, key, b); err != nil {
			t.Fatal(err)
		}
	}
	if err := Verify(ctx, r.s, r.v, cold, 30, true); err != nil {
		t.Fatal(err)
	}
	latched, err := latched(ctx, r.s)
	if err != nil || latched {
		t.Fatalf("failure remained after repair: %v", err)
	}
}

type rejectHistoricalListing struct{ store.Store }

func (s rejectHistoricalListing) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == "expired/" {
		return nil, errors.New("historical receipts must be queried individually")
	}
	return s.Store.List(ctx, prefix)
}

func TestExpirationReceiptAcceptedByOfflineVerifier(t *testing.T) {
	r := setup(t)
	s := rejectHistoricalListing{r.s}
	r.chunks(t, "old", "new")
	old := r.snapshot(t, "nas", "docs", 10, []model.Entry{r.file("old", "old")})
	r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("new", "new")})
	ctx := t.Context()
	second, third := t.TempDir(), t.TempDir()
	for _, cache := range []string{second, third} {
		if err := Verify(ctx, s, r.v, cache, 30, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := Prune(ctx, s, r.v, "nas", map[string]int{"docs": 2}, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := readIDRecord(ctx, s, r.v, "expired/", old); err != nil {
		t.Fatalf("missing durable authenticated receipt: %v", err)
	}
	if err := Verify(ctx, s, r.v, second, 30, false); err != nil {
		t.Fatalf("offline verifier rejected normal expiry: %v", err)
	}
	key := "expired/" + old
	if err := s.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := s.PutNew(ctx, key, []byte(old)); err != nil {
		t.Fatal(err)
	}
	if err := Verify(ctx, s, r.v, third, 30, true); err == nil {
		t.Fatal("plaintext expiration receipt passed")
	}
}

func TestFullVerificationSharesOnlyCurrentSampleReads(t *testing.T) {
	r := setup(t)
	a := r.chunks(t, "alpha")
	b := r.chunks(t, "bravo")
	r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("a", "alpha"), r.file("b", "bravo")})
	remote := &metadataReads{Store: r.s, gets: map[string]int{}, lists: map[string]int{}}
	cache := t.TempDir()
	count := 0
	check := func() error {
		return VerifyAtInterval(t.Context(), remote, r.v, cache, 30, 0, true, nil, func(result RestoreTestResult) {
			if result.Skipped || result.Bytes != 5 {
				t.Fatalf("invalid sample %+v", result)
			}
			count++
		}, 4)
	}
	for pass := 1; pass <= 2; pass++ {
		if e := check(); e != nil {
			t.Fatal(e)
		}
		if count != pass || remote.gets["packs/"+a] != pass || remote.gets["packs/"+b] != pass {
			t.Fatalf("pass %d samples %d, pack reads %d / %d", pass, count, remote.gets["packs/"+a], remote.gets["packs/"+b])
		}
	}
	// No previous sample or successful full run can hide later corruption.
	if e := r.s.Delete(t.Context(), "packs/"+a); e != nil {
		t.Fatal(e)
	}
	if e := r.s.PutNew(t.Context(), "packs/"+a, []byte("corrupt")); e != nil {
		t.Fatal(e)
	}
	if e := check(); e == nil {
		t.Fatal("corrupt pack accepted")
	}
	if bad, e := latched(t.Context(), r.s); e != nil || !bad {
		t.Fatal("corruption did not block cleanup", e)
	}
}
