//go:build linux && (amd64 || arm64)

package maint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/model"
)

func TestFileSyncResults(t *testing.T) {
	if unsafe.Sizeof(syncRequest{}) != 64 || unsafe.Offsetof(syncRequest{}.opcode) != 16 || unsafe.Offsetof(syncRequest{}.fd) != 20 || unsafe.Sizeof(syncEvent{}) != 32 {
		t.Fatal("invalid Linux AIO layout")
	}
	files := []pendingFile{{name: "a"}, {name: "b"}}
	if err := checkSyncResults(files, []syncEvent{{cookie: 2}, {cookie: 1}}); err != nil {
		t.Fatal(err)
	}
	for _, events := range [][]syncEvent{nil, {{cookie: 1}}, {{cookie: 1}, {cookie: 1}}, {{cookie: 1}, {cookie: 0}}, {{cookie: 2}, {cookie: 3}}, {{cookie: 1}, {cookie: 2, result: 1}}, {{cookie: 1, reserved: 1}, {cookie: 2}}} {
		if err := checkSyncResults(files, events); err == nil {
			t.Fatal("accepted invalid sync events", events)
		}
	}
	for _, err := range []unix.Errno{unix.EIO, unix.ENOSPC, unix.EDQUOT} {
		if got := checkSyncResults(files, []syncEvent{{cookie: 2, result: -int64(err)}, {cookie: 1}}); !errors.Is(got, err) {
			t.Fatal(got)
		}
	}
}

func TestNativeFileSync(t *testing.T) {
	const count = 37
	q := newFileSync(syncWindow)
	if q == nil {
		t.Skip("Linux native asynchronous sync unavailable")
	}
	defer func() {
		if err := q.close(); err != nil {
			t.Error(err)
		}
	}()
	dir := t.TempDir()
	items := make([]pendingFile, count)
	for i := range items {
		f, err := os.CreateTemp(dir, "tmp-")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString("sync me"); err != nil {
			t.Fatal(err)
		}
		items[i] = pendingFile{out: f, name: f.Name()}
	}
	for _, n := range []int{count, 1, 13, count} {
		submitted, err := q.sync(items[:n])
		if err != nil {
			t.Fatal(err)
		}
		if submitted == 0 {
			t.Skip("kernel did not accept fsync submissions")
		}
		if submitted > n {
			t.Fatal(submitted)
		}
		t.Logf("kernel completed %d/%d fsync requests", submitted, n)
	}
}

// Exercise fd-only staging without relying on the kernel's AIO scheduler.
type anonymousSync struct{ testFileSync }

func (anonymousSync) supportsUnnamedFiles() {}

func TestAnonymousPublication(t *testing.T) {
	repo := setup(t)
	repo.chunks(t, "content")
	c, err := readCatalog(t.Context(), repo.s, repo.v, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []string{"success", "collision", "cancel", "sync-error", "fallback"} {
		t.Run(test, func(t *testing.T) {
			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			reader := newBlockReader(repo.s, repo.v, c, 2)
			state := &restoreState{root: root, tag: "test"}
			var files []restoreFile
			for i := range 5 {
				e := repo.file(fmt.Sprintf("item-%d", i), "content")
				files = append(files, restoreFile{name: e.Path, entry: &e})
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			progress := startRestoreProgress(func(RestoreProgress) {}, len(files), 35)
			if test == "fallback" {
				reader.namedOnly.Store(true)
			}
			called := false
			queue := anonymousSync{testFileSync(func(batch []pendingFile) (int, error) {
				called = true
				if test == "fallback" {
					for _, p := range batch {
						if p.stage == nil {
							t.Fatal("expected named files")
						}
					}
					return 0, nil
				}
				if reader.namedOnly.Load() {
					t.Skip("no unnamed inodes on this filesystem")
				}
				if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
					t.Fatal("published before sync", entries, err)
				}
				for _, p := range batch {
					if p.stage != nil || p.out == nil {
						t.Fatal("unexpected staging file")
					}
				}
				switch test {
				case "collision":
					if err := root.WriteFile("item-1", []byte("original"), 0600); err != nil {
						t.Fatal(err)
					}
				case "cancel":
					cancel()
				case "sync-error":
					return 0, unix.EIO
				}
				return 0, nil
			})}
			done, err := reader.publishGroup(ctx, root, files, state, progress, make([]pendingFile, len(files)), queue)
			if test != "fallback" && reader.namedOnly.Load() && err == nil {
				t.Skip("linking anonymous files unavailable")
			}
			if !called {
				t.Fatal("expected grouped sync")
			}
			expected, want := 5, 5
			switch test {
			case "cancel", "sync-error":
				expected, want = 0, 0
				if !errors.Is(err, context.Canceled) && test == "cancel" || !errors.Is(err, unix.EIO) && test == "sync-error" {
					t.Fatal(err)
				}
			case "collision":
				expected, want = 1, 2
				if !errors.Is(err, os.ErrExist) {
					t.Fatal(err)
				}
				b, e := root.ReadFile("item-1")
				if e != nil || string(b) != "original" {
					t.Fatal("overwritten", e)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
			if done != expected || progress.counts.FilesDone != expected || progress.counts.BytesDone != int64(7*expected) {
				t.Fatal(done, progress.counts)
			}
			if entries, e := os.ReadDir(dir); e != nil || len(entries) != want {
				t.Fatal(entries, e)
			}
			for _, f := range files[:done] {
				b, e := root.ReadFile(f.name)
				if e != nil || string(b) != "content" {
					t.Fatal(f.name, e)
				}
			}
		})
	}
}

func TestRestoreSiblingReadAhead(t *testing.T) {
	dir := t.TempDir()
	marker, err := os.CreateTemp(t.TempDir(), "probe")
	if err != nil {
		t.Fatal(err)
	}
	defer marker.Close()
	if !supportsSyncGroups(&restoreState{marker: marker}) {
		t.Skip("needs a disk-backed destination")
	}
	queue := newFileSync(syncWindow)
	if queue == nil {
		t.Skip("Linux AIO unavailable")
	}
	if err := queue.close(); err != nil {
		t.Fatal(err)
	}
	r := setup(t)
	r.chunks(t, "alpha")
	r.chunks(t, "beta")
	var entries []model.Entry
	for i := range 1536 {
		value := "alpha"
		if i >= 1024 {
			value = "beta"
		}
		entries = append(entries, r.file(fmt.Sprintf("a%04d", i), value))
	}
	id := r.snapshot(t, "nas", "docs", 0, entries)
	s := &concurrentPackReads{Store: r.s, second: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := Restore(ctx, s, r.v, id, "", dir, 2); err != nil {
		t.Fatal(err)
	}
	if s.max.Load() != 2 || s.arrivals.Load() != 2 || s.active.Load() != 0 {
		t.Fatal(s.max.Load(), s.arrivals.Load(), s.active.Load())
	}
	for i, f := range entries {
		want := "alpha"
		if i >= 1024 {
			want = "beta"
		}
		got, err := os.ReadFile(filepath.Join(dir, f.Path))
		if err != nil || string(got) != want {
			t.Fatal(f.Path, err)
		}
	}
}

func TestResumeMixedStages(t *testing.T) {
	repo := setup(t)
	repo.chunks(t, "content")
	c, err := readCatalog(t.Context(), repo.s, repo.v, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []string{"first", "second", "both", "bad-prefix", "bad-type", "cancel"} {
		t.Run(test, func(t *testing.T) {
			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			reader := newBlockReader(repo.s, repo.v, c, 2)
			state := &restoreState{root: root, tag: "test", resuming: true}
			var files []restoreFile
			for i := range 5 {
				e := repo.file(fmt.Sprintf("item-%d", i), "content")
				files = append(files, restoreFile{name: e.Path, entry: &e})
			}
			slots := state.partialNames(repo.v, files[2].name)
			if test == "bad-type" {
				if err := root.Symlink("item-1", slots[1]); err != nil {
					t.Fatal(err)
				}
			} else {
				if test != "second" {
					data := "con"
					if test == "bad-prefix" {
						data = "xyz"
					}
					if err := root.WriteFile(slots[0], []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if test == "second" || test == "both" {
					if err := root.WriteFile(slots[1], []byte("conte"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p := startRestoreProgress(func(RestoreProgress) {}, len(files), 35)
			called := false
			queue := anonymousSync{testFileSync(func(batch []pendingFile) (int, error) {
				called = true
				if test == "bad-prefix" || test == "bad-type" {
					t.Fatal("invalid partial accepted")
				}
				for i, x := range batch {
					if (x.stage != nil) != (reader.namedOnly.Load() || i == 2) {
						t.Fatalf("incorrect staging type for %d", i)
					}
					if _, err := root.Lstat(x.name); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("published %s before sync", x.name)
					}
				}
				if test == "cancel" {
					cancel()
				}
				return 0, nil
			})}
			pending := make([]pendingFile, len(files))
			done, err := reader.publishGroup(ctx, root, files, state, p, pending, queue)
			for _, x := range pending {
				if x.out != nil {
					t.Fatal("leaked descriptor")
				}
			}
			switch test {
			case "bad-prefix", "bad-type":
				if err == nil || done != 0 || called {
					t.Fatal(done, err, called)
				}
				if test == "bad-prefix" {
					got, e := root.ReadFile(slots[0])
					if string(got) != "xyz" || e != nil {
						t.Fatal("corrupt partial modified", e)
					}
				} else if target, e := root.Readlink(slots[1]); e != nil || target != "item-1" {
					t.Fatal(target, e)
				}
			case "cancel":
				if !called || !errors.Is(err, context.Canceled) || done != 0 {
					t.Fatal(done, err, called)
				}
			default:
				if !called || err != nil || done != 5 || p.counts.FilesDone != 5 || p.counts.BytesDone != 35 {
					t.Fatal(called, err, done, p.counts)
				}
				for _, slot := range slots {
					if _, e := root.Lstat(slot); !errors.Is(e, os.ErrNotExist) {
						t.Fatal(slot, e)
					}
				}
			}
			for i, x := range files {
				b, e := root.ReadFile(x.name)
				if i < done {
					if e != nil || string(b) != "content" {
						t.Fatal(x.name, e)
					}
				} else if !errors.Is(e, os.ErrNotExist) {
					t.Fatal("unexpected output", x.name, e)
				}
			}
		})
	}
}

func TestNativeLeafDescriptorLifetime(t *testing.T) {
	const count = 51
	for _, clash := range []int{-1, 23} {
		r, s, names, entries := leafFixture(t, count)
		dir, err := s.root.Open("tree")
		leafOK(t, err)
		defer dir.Close()
		q := newFileSync(count)
		if q == nil {
			t.Skip("no native AIO")
		}
		if clash >= 0 {
			leafOK(t, s.root.WriteFile("tree/"+filepath.Base(names[clash]), []byte("existing"), 0600))
		}
		records := make([]denseFile, count)
		for i, name := range names {
			e := entries[name]
			id, ok := decodeChunk(e.Chunks[0])
			if !ok {
				t.Fatal(name)
			}
			records[i] = denseFile{id: id, mode: 0600, uid: uint32(os.Geteuid()), gid: uint32(os.Getegid()), size: uint32(e.Size), sec: 1670000000 + int64(i)}
		}
		group := make([]pendingFile, count)
		ids := make([]leafIdentity, count)
		err = r.writeLeafBatch(t.Context(), dir, names, nil, leafWriter{queue: q, window: count}, ids, group, dir.Sync, records)
		leafOK(t, q.close())
		for _, p := range group {
			if p.rawPlusOne != 0 || p.out != nil || p.name != "" {
				t.Fatal("descriptor retained")
			}
		}
		if clash >= 0 {
			if !errors.Is(err, os.ErrExist) {
				t.Fatal(err)
			}
			b, err := s.root.ReadFile("tree/" + filepath.Base(names[clash]))
			if err != nil || string(b) != "existing" {
				t.Fatal("collision", err)
			}
			continue
		}
		leafOK(t, err)
		for i, name := range names {
			p := "tree/" + filepath.Base(name)
			b, err := s.root.ReadFile(p)
			leafOK(t, err)
			st, err := s.root.Stat(p)
			leafOK(t, err)
			if string(b) != "content" || st.Mode().Perm() != 0600 || st.ModTime().Unix() != records[i].sec {
				t.Fatal(name)
			}
		}
	}
}

func TestRawLeafSyncFallback(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "raw-")
	leafOK(t, err)
	fd := int(f.Fd())
	batch := []pendingFile{{rawPlusOne: fd + 1, name: "raw"}}
	q := testFileSync(func([]pendingFile) (int, error) { return 0, nil })
	leafOK(t, syncLeafBatch(t.Context(), batch, q, nil))
	leafOK(t, f.Close())
	batch[0].rawPlusOne = 1 << 30
	if err := syncLeafBatch(t.Context(), batch, q, nil); !errors.Is(err, unix.EBADF) {
		t.Fatal(err)
	}
}
