package maint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
)

func TestRestorePublicationWindow(t *testing.T) {
	files := make([]restoreFile, 96)
	for i := range files {
		files[i].entry = &model.Entry{Size: 1024, Chunks: []string{"chunk"}}
	}
	for _, test := range []struct {
		workers int
		count   int
		resume  bool
		overlap bool
	}{
		{1, 96, false, false},
		{2, 31, false, false},
		{2, 96, true, false},
		{2, 96, false, true},
		{8, 96, false, true},
		{parallel.MaxWorkers, 96, false, false},
	} {
		r := newBlockReader(nil, nil, nil, test.workers)
		window := r.fileWorkers(files[:test.count], test.resume)
		if window > parallel.MaxWorkers || window < test.workers || (window > test.workers) != test.overlap || cap(r.slots) != test.workers {
			t.Fatalf("bad publication window %d for %+v", window, test)
		}
		if !test.overlap {
			continue
		}
		if cap(r.writers) != test.workers {
			t.Fatal("missing copy limit")
		}
		for range test.workers {
			r.writers <- struct{}{}
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := r.writeFile(ctx, io.Discard, *files[0].entry, nil); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	for i := range 50 {
		files[i].entry.Size = 1 << 20
	}
	r := newBlockReader(nil, nil, nil, 2)
	if r.fileWorkers(files, false) != 2 {
		t.Fatal("large files should keep the regular window")
	}
}

// Exercise the concurrent publisher with original v1 snapshots, an
// interrupted transfer, and a verified resume. A successful result must
// have all names, the expected bytes and no leftover staging files.
func TestRestoreSmallFilePipelineResume(t *testing.T) {
	repo := setup(t)
	const count = 96
	var entries []model.Entry
	var contents []string
	var total int64
	for i := range count {
		body := fmt.Sprintf("small file %03d", i)
		contents = append(contents, body)
		total += int64(len(body))
		entries = append(entries, repo.file(fmt.Sprintf("test-%03d", i), body))
	}
	repo.chunks(t, contents...)
	id := repo.snapshot(t, "nas", "docs", 0, entries)
	dest := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := RestoreWithProgress(ctx, repo.s, repo.v, id, "", dest, "", func(p RestoreProgress) {
		if p.BytesDone > 0 {
			cancel()
		}
	}, 2)
	if !errors.Is(err, context.Canceled) || !HasRestoreMarker(dest) {
		t.Fatalf("missing resumable interruption: %v", err)
	}
	if err := Restore(t.Context(), repo.s, repo.v, id, "", dest, 2); err != nil {
		t.Fatal(err)
	}
	check := func(dir string) {
		t.Helper()
		list, err := os.ReadDir(dir)
		if err != nil || len(list) != count {
			t.Fatalf("restored %d entries: %v", len(list), err)
		}
		for i, e := range entries {
			data, err := os.ReadFile(filepath.Join(dir, e.Path))
			if err != nil || string(data) != contents[i] {
				t.Fatalf("unexpected %s after restore: %v", e.Path, err)
			}
		}
	}
	check(dest)
	fresh := t.TempDir()
	var last RestoreProgress
	if err := RestoreWithProgress(t.Context(), repo.s, repo.v, id, "", fresh, "", func(p RestoreProgress) { last = p }, 2); err != nil {
		t.Fatal(err)
	}
	if last.FilesDone != count || last.BytesDone != total {
		t.Fatalf("wrong totals: %+v", last)
	}
	check(fresh)
}
