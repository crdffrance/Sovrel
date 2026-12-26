package engine

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func TestLiveReadStopsBeforeUpload(t *testing.T) {
	f := setup(t)
	stable := []byte("first pending file")
	write(t, filepath.Join(f.source, "a"), stable)
	file := filepath.Join(f.source, "b")
	data := make([]byte, 16<<20)
	rand.New(rand.NewSource(48)).Read(data)
	write(t, file, data)
	// Append while the splitter is reading. The rejected attempt must
	// not publish its pending chunks or lose the preceding file's data.
	paced := 0
	changed := false
	f.opt.PaceSource = func(ctx context.Context, n int) error {
		paced += n
		if !changed && paced > 1<<20 {
			changed = true
			out, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			_, err = out.Write([]byte("!"))
			if e := out.Close(); err == nil {
				err = e
			}
			return err
		}
		return nil
	}
	point, st := f.backup(t)
	if !changed || st.DiscardedBytes <= 0 || st.DiscardedBytes >= targetPack || st.WithheldBytes != st.DiscardedBytes || st.ProcessedBytes != int64(len(data)+1+len(stable)) || st.PendingPackBytes != 0 || st.Files != 2 || point.OmittedEntries() != 0 {
		t.Fatalf("unexpected accounting %+v", st)
	}
	snap, err := ReadSnapshot(t.Context(), f.store, f.vault, point.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, e := range snap.Entries {
		if e.Kind != "file" {
			continue
		}
		found++
		switch e.Path {
		case "root/a":
			if len(e.Chunks) != 1 || e.Chunks[0] != f.vault.ID("chunk", stable) {
				t.Fatal("lost preceding file")
			}
		case "root/b":
			if e.Size != int64(len(data)+1) {
				t.Fatal("published changed file without retry")
			}
		default:
			t.Fatal(e.Path)
		}
	}
	if found != 2 {
		t.Fatal(found)
	}
}

func TestLargeDisplacementFindsOnlyMatchingFiles(t *testing.T) {
	f := setup(t)
	f.opt.Workers, f.opt.StreamManifest = 4, true
	const deleted = 10*smallBatchSize + 7
	const remaining = 8 * smallBatchSize
	name := func(i int) string { return filepath.Join(f.source, fmt.Sprintf("item-%06d", i)) }
	for i := range deleted + remaining {
		write(t, name(i), []byte(fmt.Sprint(i)))
	}
	f.backup(t)
	for i := range deleted {
		if err := os.Remove(name(i)); err != nil {
			t.Fatal(err)
		}
	}
	write(t, name(deleted+3*smallBatchSize), []byte("different data"))
	for _, want := range []int64{1, 0} {
		sn, st := f.backup(t)
		if st.SourceReadFiles != want || st.Files != remaining || st.CacheHitFiles != remaining-want {
			t.Fatalf("expected %d reads, got %+v", want, st)
		}
		snap, err := ReadSnapshot(t.Context(), f.store, f.vault, sn.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range snap.Entries {
			if e.Kind != "file" {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(f.source, filepath.Base(e.Path)))
			if err != nil || len(e.Chunks) != 1 || e.Chunks[0] != f.vault.ID("chunk", raw) {
				t.Fatalf("incorrect reuse %s %v", e.Path, err)
			}
		}
	}
}

func TestSlowPackCheckpointBudget(t *testing.T) {
	b := writer{cache: &cache{unsavedPacks: 1}, packs: 4, stats: model.Stats{FileSize: 4 * targetPack}}
	if b.shouldCheckpointPack(9*time.Second) || !b.shouldCheckpointPack(10*time.Second) {
		t.Fatal("large stream cadence")
	}
	b.cache.unsavedChunks = 4097
	if b.shouldCheckpointPack(time.Minute) {
		t.Fatal("large transaction")
	}
	b.cache.unsavedChunks = 0
	b.cache.unsavedPacks = 0
	if b.shouldCheckpointPack(time.Minute) {
		t.Fatal("empty checkpoint")
	}
}

func TestRejectedLiveReadPreservesBorrowedChunks(t *testing.T) {
	b := writer{
		stats: model.Stats{PendingPackBytes: 15, NewBytes: 15}, pendingBytes: 10,
		pending: map[string][]byte{"previous": make([]byte, 6), "mine": make([]byte, 4)},
		live:    &liveRead{staged: []string{"mine", "already-submitted"}},
	}
	b.rejectLiveRead()
	if len(b.pending) != 1 || b.pendingBytes != 6 || len(b.pending["previous"]) != 6 || b.stats.WithheldBytes != 4 || b.stats.NewBytes != 11 || b.stats.PendingPackBytes != 11 {
		t.Fatalf("incorrect pending set %+v", b.stats)
	}
}

func TestLiveReadSecondChangeIsReported(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.source, "a"), []byte("kept"))
	file := filepath.Join(f.source, "large")
	write(t, file, make([]byte, 12<<20))
	attempts, modified := 1, false
	f.opt.Info = func(line string) {
		if strings.HasPrefix(line, "Retrying") {
			attempts++
			modified = false
		}
	}
	f.opt.PaceSource = func(ctx context.Context, n int) error {
		if modified || n < 1<<16 {
			return nil
		}
		modified = true
		out, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return err
		}
		_, err = out.Write([]byte("!"))
		if e := out.Close(); err == nil {
			err = e
		}
		return err
	}
	point, stats := f.backup(t)
	if attempts != 2 || stats.Files != 1 || stats.ProcessedBytes != 4 || stats.SkippedSourceEntries != 1 || point.OmittedEntries() != 1 || stats.DiscardedBytes <= 0 || stats.WithheldBytes > stats.DiscardedBytes {
		t.Fatalf("%d attempts %+v", attempts, stats)
	}
}
