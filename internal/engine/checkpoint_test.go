package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/space"
)

// Each source file has its own existing, encrypted pack. A successful retry
// should read only the uncommitted tail and never upload the content again.
func TestCacheCheckpointResumeIndexImport(t *testing.T) {
	const tail = 8
	const count = checkpointPacks + tail
	for _, scenario := range []string{"cancel", "bad-last-index", "interrupted-after-import"} {
		t.Run(scenario, func(t *testing.T) {
			f := setup(t)
			s := &indexBenchStore{objects: map[string][]byte{}}
			f.store = s
			f.opt.Workers = 1 // Visit every good index before testing the bad last one.
			f.opt.StreamManifest = true
			var totalBytes int64
			for i := range count {
				data := []byte(fmt.Sprintf("existing payload %d", i))
				write(t, filepath.Join(f.source, fmt.Sprintf("file%d", i)), data)
				totalBytes += int64(len(data))
				if _, err := WritePack(t.Context(), s, f.vault, map[string][]byte{f.vault.ID("chunk", data): data}); err != nil {
					t.Fatal(err)
				}
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			opt := f.opt
			var seen int
			opt.CacheProgress = func(done, total int) {
				seen = done
				if scenario == "cancel" && done == checkpointPacks+3 {
					cancel()
				}
			}
			var damaged []byte
			if scenario == "bad-last-index" {
				keys, err := s.List(ctx, "indexes/")
				if err != nil || len(keys) != count {
					t.Fatal(len(keys), err)
				}
				damaged = s.objects[keys[len(keys)-1]]
				damaged[len(damaged)-1] ^= 1
			}
			c, err := openCache(ctx, s, f.vault, opt, &model.Stats{})
			if c != nil {
				c.close() // Roll back any unfinished transaction, as on interruption.
			}
			wantReads := int64(tail)
			switch scenario {
			case "cancel":
				if !errors.Is(err, context.Canceled) || seen != checkpointPacks+3 {
					t.Fatalf("interrupted import: seen=%d err=%v", seen, err)
				}
			case "bad-last-index":
				if err == nil || seen != count-1 {
					t.Fatalf("corrupted index: seen=%d err=%v", seen, err)
				}
				damaged[len(damaged)-1] ^= 1
			case "interrupted-after-import":
				if err != nil || seen != count {
					t.Fatalf("completed import: seen=%d err=%v", seen, err)
				}
				wantReads = 0 // The last incomplete batch was committed at the end of the import.
			}
			if points, err := ListSnapshots(t.Context(), s, f.vault); err != nil || len(points) != 0 {
				t.Fatal(len(points), err)
			}
			before := s.indexGets
			point, stats := f.backup(t)
			if got := s.indexGets - before; got != wantReads {
				t.Fatalf("retry fetched %d indexes, want %d", got, wantReads)
			}
			if stats.Files != count || stats.UploadedBytes != 0 || stats.ReusedBytes != totalBytes || point.OmittedEntries() != 0 {
				t.Fatalf("unexpected resumed backup: %+v", stats)
			}
			snap, err := ReadSnapshot(t.Context(), s, f.vault, point.ID)
			if err != nil || len(snap.Packs) != count {
				t.Fatalf("resumed restore point references %d packs: %v", len(snap.Packs), err)
			}
		})
	}
}

func TestCacheCheckpointInterruptedUpload(t *testing.T) {
	f := setup(t)
	s := &indexBenchStore{objects: map[string][]byte{}}
	stamp := fileStamp{Inode: 1, Size: 1, Mtime: 1}
	missing := f.vault.ID("chunk", []byte("not uploaded"))
	const tail = 3
	var ids []string
	func() {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c, err := openCache(ctx, s, f.vault, f.opt, &model.Stats{})
		if err != nil {
			t.Fatal(err)
		}
		defer c.close()
		b := writer{ctx: ctx, s: s, v: f.vault, cache: c, opt: f.opt, pending: map[string][]byte{}}
		b.startPacks(2)
		defer b.stopPacks()
		// A hint can reach SQLite while the referenced data is still queued.
		if err := b.saveFileHint("incomplete", stamp, []string{missing}); err != nil {
			t.Fatal(err)
		}
		for i := range checkpointPacks + tail {
			id, err := b.chunk([]byte{byte(i)}, true)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
			if i == 0 {
				if err := b.saveFileHint("complete", stamp, []string{id}); err != nil {
					t.Fatal(err)
				}
			}
			// Force short packs through the normal upload and readback path.
			if err := b.flush(); err != nil {
				t.Fatal(err)
			}
			if err := b.collectPack(); err != nil {
				t.Fatal(err)
			}
		}
		cancel() // No final transaction commit or snapshot publication.
	}()
	if points, err := ListSnapshots(t.Context(), s, f.vault); err != nil || len(points) != 0 {
		t.Fatal(len(points), err)
	}
	before := s.indexGets
	c, err := openCache(t.Context(), s, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	if got := s.indexGets - before; got != tail {
		t.Fatalf("retry fetched %d indexes, want %d", got, tail)
	}
	for _, id := range ids {
		if ok, err := c.has(t.Context(), id); !ok || err != nil {
			t.Fatalf("lost verified chunk %s: %v", id, err)
		}
	}
	if hint, err := c.getFile(t.Context(), f.vault, "complete", stamp); err != nil || hint == nil || len(hint.Chunks) != 1 || hint.Chunks[0] != ids[0] {
		t.Fatalf("lost complete file hint: %v, %v", hint, err)
	}
	if hint, err := c.getFile(t.Context(), f.vault, "incomplete", stamp); hint != nil || err != nil {
		t.Fatalf("hint for missing content: hint=%v, err=%v", hint, err)
	}
}

func TestCacheDenseBatchBindingsAndTimedCheckpoint(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	// No sleeping in this test. Simulate a slow transfer of the first pack.
	c.lastCheckpoint = c.lastCheckpoint.Add(-checkpointInterval)
	var all []string
	for i, n := range []int{chunkBatch, chunkBatch + 1, 2*chunkBatch + 7} {
		data := make(map[string][]byte, n)
		for j := range n {
			payload := []byte(fmt.Sprintf("payload-%d-%d", i, j))
			data[f.vault.ID("chunk", payload)] = payload
		}
		id, index, err := writePack(ctx, f.store, f.vault, data, "auto", &model.Stats{})
		if err != nil {
			t.Fatal(err)
		}
		if err = c.register(ctx, id, index); err != nil {
			t.Fatal(err)
		}
		if c.unsavedPacks != i {
			t.Fatalf("expected timed checkpoint after the first pack, have %d pending", c.unsavedPacks)
		}
		for chunk := range data {
			var got string
			if err = c.tx.QueryRowContext(ctx, "SELECT pack FROM chunks WHERE id=?", chunk).Scan(&got); err != nil || got != id {
				t.Fatal(chunk, got, id, err)
			}
		}
		all = append(all, id)
	}
	// The first pack survived rollback, both later indexes must be reread.
	c.close()
	remaining := -1
	f.opt.CacheProgress = func(_, total int) { remaining = total }
	reopened, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	if remaining != len(all)-1 {
		t.Fatal(remaining)
	}
}

// A canceled run can commit file hints but must not advance the last
// published change baseline. Reusing the hints must preserve the cleanup
// hold that a fresh read of the same files would have triggered.
func TestCacheCheckpointKeepsChangeWarning(t *testing.T) {
	f := setup(t)
	f.store = &indexBenchStore{objects: map[string][]byte{}}
	name := func(i int) string { return filepath.Join(f.source, fmt.Sprintf("document-%02d", i)) }
	for i := range 40 {
		write(t, name(i), []byte("original"))
	}
	f.backup(t)
	rnd := rand.New(rand.NewSource(42))
	for i := range 12 {
		payload := make([]byte, smallFileLimit+(i%2)*4096)
		_, _ = rnd.Read(payload)
		write(t, name(i), payload)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opt := f.opt
	opt.BeforeCommit = cancel
	if _, _, err := Backup(ctx, f.store, f.vault, opt, f.job); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected interruption, got %v", err)
	}
	if points, err := ListSnapshots(t.Context(), f.store, f.vault); err != nil || len(points) != 1 {
		t.Fatal(len(points), err)
	}
	snap, st := f.backup(t)
	if !strings.Contains(snap.ChangeAlert, "12 modified files have high entropy") || st.UploadedBytes != 0 {
		t.Fatalf("lost warning after resume: %q, read %d, reused %d", snap.ChangeAlert, st.ReadBytes, st.ReusedBytes)
	}
}

func TestCacheCheckpointReusedFileHints(t *testing.T) {
	for _, batch := range []bool{false, true} {
		t.Run(fmt.Sprintf("batch=%t", batch), func(t *testing.T) {
			f := setup(t)
			ctx := t.Context()
			payload := []byte("existing")
			chunk := f.vault.ID("chunk", payload)
			if _, err := WritePack(ctx, f.store, f.vault, map[string][]byte{chunk: payload}); err != nil {
				t.Fatal(err)
			}
			c, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
			if err != nil {
				t.Fatal(err)
			}
			defer c.close()
			if batch {
				c.fileWrites = []any{}
			}
			c.lastCheckpoint = c.lastCheckpoint.Add(-checkpointInterval)
			hint := cachedFile{Stat: fileStamp{Inode: 1, Size: int64(len(payload))}, Chunks: []string{chunk}}
			if err = c.saveFile(ctx, f.vault, "known", hint); err != nil {
				t.Fatal(err)
			}
			if err = c.flushFiles(ctx); err != nil {
				t.Fatal(err)
			}
			c.close()
			again, err := openCache(ctx, f.store, f.vault, f.opt, &model.Stats{})
			if err != nil {
				t.Fatal(err)
			}
			defer again.close()
			if got, err := again.getFile(ctx, f.vault, "known", hint.Stat); err != nil || got == nil || len(got.Chunks) != 1 || got.Chunks[0] != chunk {
				t.Fatal(got, err)
			}
		})
	}
}

func TestFirstDensePackSurvivesInterrupt(t *testing.T) {
	checkFirstPack(t, false)
}

func TestFirstLargeFilePackSurvivesInterrupt(t *testing.T) {
	checkFirstPack(t, true)
}

func checkFirstPack(t *testing.T, large bool) {
	f := setup(t)
	s := &indexBenchStore{objects: map[string][]byte{}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, err := openCache(ctx, s, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	b := writer{ctx: ctx, s: s, v: f.vault, cache: c, opt: f.opt, pending: map[string][]byte{}}
	b.startPacks(2)
	defer b.stopPacks()
	id, err := b.chunk([]byte("retained"), true)
	if err != nil {
		t.Fatal(err)
	}
	st := fileStamp{Inode: 1, Size: 8, Mtime: 3}
	if err = b.saveFileHint("complete", st, []string{id}); err != nil {
		t.Fatal(err)
	}
	c.lastCheckpoint = time.Now().Add(-2 * time.Second)
	if large {
		b.stats.FileSize = 4 * targetPack
	} else if err = c.recordHints(ctx, entriesPerPage); err != nil {
		t.Fatal(err)
	}
	if err = b.flush(); err != nil {
		t.Fatal(err)
	}
	if err = b.collectPack(); err != nil {
		t.Fatal(err)
	}
	cancel()
	c.close()
	before := s.indexGets
	resumed, err := openCache(t.Context(), s, f.vault, f.opt, &model.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.close()
	if s.indexGets != before {
		t.Fatal("retrieved an already verified index")
	}
	if hint, e := resumed.getFile(t.Context(), f.vault, "complete", st); e != nil || hint == nil {
		t.Fatal("missing hint", e)
	}
	st.Mtime++
	if hint, e := resumed.getFile(t.Context(), f.vault, "complete", st); e != nil || hint != nil {
		t.Fatal("reused a changed source", e)
	}
}

func TestBusyReaderHysteresis(t *testing.T) {
	var s resourceSample
	if s.sustainedBusy(96) || !s.sustainedBusy(95) || s.sustainedBusy(50) || s.sustainedBusy(95) {
		t.Fatal("disk pressure should need consecutive samples")
	}
}

func TestDenseHintCheckpointLimits(t *testing.T) {
	now := time.Now()
	c := cache{lastCheckpoint: now, cold: true, cacheBudget: 64 << 10, unsavedFiles: fileHintCheckpoint, unsavedChunks: fileHintCheckpoint / 2, filter: chunkFilter{words: []uint64{1}}}
	c.promotion.dir = filepath.Join(t.TempDir(), "missing")
	if !c.hintCheckpointDue(now) {
		t.Fatal("failed space probe must keep the shorter interval")
	}
	c.promotion.dir = t.TempDir()
	c.cacheBudget = (32 << 10) - 1
	if !c.hintCheckpointDue(now) {
		t.Fatal("small caches must retain frequent checkpoints")
	}
	c.cacheBudget++
	c.unsavedChunks--
	if !c.hintCheckpointDue(now) {
		t.Fatal("sparse transactions must retain frequent checkpoints")
	}
	c.unsavedChunks++
	if free, err := space.Available(c.promotion.dir); err == nil && free >= 4<<30 {
		if c.hintCheckpointDue(now) || !c.denseHints {
			t.Fatal("eligible cold transaction did not coalesce hints")
		}
	}
	c.denseHints = true
	if c.hintCheckpointDue(now) || !c.hintCheckpointDue(now.Add(checkpointInterval)) {
		t.Fatal("time bound lost")
	}
	c.unsavedFiles = checkpointChunks
	if !c.hintCheckpointDue(now) {
		t.Fatal("file bound lost")
	}
	c.denseHints = false
	c.cold = false
	c.unsavedFiles = fileHintCheckpoint
	if !c.hintCheckpointDue(now) {
		t.Fatal("warm passes must retain frequent checkpoints")
	}
}

func TestBatchProgressPreservesFinalTotals(t *testing.T) {
	f := setup(t)
	f.opt.BatchProgress = true
	const count = 3*smallBatchSize + 13
	for i := range count {
		name := fmt.Sprintf("batch-%04d", i)
		write(t, filepath.Join(f.source, name), []byte(name))
	}
	for range 2 {
		samples := 0
		var last, scanned model.Stats
		var timing string
		f.opt.Progress = func(st model.Stats) { samples++; last = st }
		f.opt.SourceScanned = func(st model.Stats) { scanned = st }
		f.opt.Debug = func(line string) {
			if strings.HasPrefix(line, "Backup timings:") {
				timing = line
			}
		}
		_, stats, err := Backup(t.Context(), f.store, f.vault, f.opt, f.job)
		if err != nil {
			t.Fatal(err)
		}
		if stats.Files != count || scanned.Files != count || last.Files != count || samples == 0 || samples >= count/2 || timing == "" || strings.Contains(timing, "batch-") {
			t.Fatalf("samples=%d files=%d last=%d scanned=%d timing=%q", samples, stats.Files, last.Files, scanned.Files, timing)
		}
	}
}
