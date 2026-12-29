package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifiedPrefixResume(t *testing.T) {
	if testing.Short() {
		t.Skip("large file")
	}
	f := setup(t)
	path := filepath.Join(f.source, "large.dat")
	const size = 272 << 20
	write(t, path, []byte("first prefix"))
	if e := os.Truncate(path, size); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.opt.Workers = 3
	var n int
	f.opt.PaceSource = func(ctx context.Context, sz int) error {
		n += sz
		if n > 200<<20 {
			cancel()
		}
		return ctx.Err()
	}
	if _, _, e := Backup(ctx, f.store, f.vault, f.opt, f.job); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	f.opt.PaceSource = nil
	snap, stats := f.backup(t)
	if stats.ReadBytes > size-prefixInterval || stats.ProcessedBytes != size {
		t.Fatalf("did not resume %+v", stats)
	}
	f.opt.CacheDir = t.TempDir()
	cold, _ := f.backup(t)
	if len(snap.Entries) != len(cold.Entries) {
		t.Fatal("entries")
	}
	for i, e := range snap.Entries {
		other := cold.Entries[i]
		if len(e.Chunks) != len(other.Chunks) {
			t.Fatal("boundary changed")
		}
		for j, id := range e.Chunks {
			if id != other.Chunks[j] {
				t.Fatal("content changed")
			}
		}
	}
}

func TestSQLiteSourceProtection(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "db")
	write(t, file, []byte("file"))
	if _, err := CheckSQLiteSource(file, []string{dir}); err == nil {
		t.Fatal("protected parent")
	}
	if _, err := CheckSQLiteSource(file, nil); err != nil {
		t.Fatal(err)
	}
	write(t, file+"-wal", []byte("wal"))
	if _, err := CheckSQLiteSource(file, []string{file + "-wal"}); err == nil {
		t.Fatal("protected WAL")
	}
}
