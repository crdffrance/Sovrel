//go:build !windows

package engine

import (
	"context"
	"crypto/sha256"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// This opt-in test also runs, unmodified, on 0.7.1. Replace the file
// atomically once the first MiB has been split. Never time fixture setup.
func TestVolatileReplacementCost(t *testing.T) {
	if os.Getenv("SOVREL_VOLATILE_TEST") != "1" {
		t.Skip("requires temporary disk for a 64 MiB atomic replacement")
	}
	f := setup(t)
	f.opt.Workers = 4
	f.opt.StreamManifest = true
	const size = 64 << 20
	file := filepath.Join(f.source, "active")
	replacement := filepath.Join(filepath.Dir(f.source), "replacement")
	makeFile := func(path string, seed int64) [32]byte {
		out, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.New()
		_, err = io.CopyN(io.MultiWriter(out, h), rand.New(rand.NewSource(seed)), size)
		if e := out.Close(); err == nil {
			err = e
		}
		if err != nil {
			t.Fatal(err)
		}
		return [32]byte(h.Sum(nil))
	}
	makeFile(file, 10)
	want := makeFile(replacement, 11)
	consumed := 0
	changed := false
	f.opt.PaceSource = func(ctx context.Context, n int) error {
		consumed += n
		if !changed && consumed >= 1<<20 {
			changed = true
			return os.Rename(replacement, file)
		}
		return nil
	}
	started := time.Now()
	point, stats := f.backup(t)
	elapsed := time.Since(started)
	if !changed || stats.Files != 1 || stats.ProcessedBytes != size || point.OmittedEntries() != 0 {
		t.Fatalf("missing stable retry %+v", stats)
	}
	snap, err := ReadSnapshot(t.Context(), f.store, f.vault, point.ID)
	if err != nil {
		t.Fatal(err)
	}
	blocks := map[string][]byte{}
	// Pack references are optional hints. Read all packs of this fresh
	// repository, then assemble only the snapshot's ordered chunks.
	packs, err := f.store.List(t.Context(), "packs/")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range packs {
		id := filepath.Base(name)
		chunks, err := ReadPack(t.Context(), f.store, f.vault, id)
		if err != nil {
			t.Fatal(err)
		}
		for key, body := range chunks {
			blocks[key] = body
		}
	}
	digest := sha256.New()
	for _, e := range snap.Entries {
		if e.Kind != "file" {
			continue
		}
		for _, id := range e.Chunks {
			if len(blocks[id]) == 0 {
				t.Fatal("missing content chunk")
			}
			digest.Write(blocks[id])
		}
	}
	if [32]byte(digest.Sum(nil)) != want {
		t.Fatal("replacement content mismatch")
	}
	t.Logf("elapsed=%s consumed=%d classified=%d uploaded=%d verified=%d", elapsed, consumed, stats.ReadBytes, stats.UploadedBytes, stats.VerifiedBytes)
}
