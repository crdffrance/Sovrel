//go:build !windows

package maint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/model"
)

type testFileSync func([]pendingFile) (int, error)

func (f testFileSync) sync(p []pendingFile) (int, error) { return f(p) }
func (testFileSync) close() error                        { return nil }

func TestRestoreSiblingFailure(t *testing.T) {
	repo := setup(t)
	repo.chunks(t, "content")
	c, err := readCatalog(t.Context(), repo.s, repo.v, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []string{"short", "unavailable", "sync-io", "full", "cancel", "collision", "swap", "parent"} {
		t.Run(test, func(t *testing.T) {
			d := t.TempDir()
			if err := os.Mkdir(filepath.Join(d, "folder"), 0700); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(d)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			reader := newBlockReader(repo.s, repo.v, c, 2)
			state := &restoreState{root: root, tag: "test"}
			var files []restoreFile
			for i := range 5 {
				entry := repo.file(fmt.Sprintf("folder/item-%d", i), "content")
				files = append(files, restoreFile{name: entry.Path, entry: &entry})
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			progress := startRestoreProgress(func(RestoreProgress) {}, len(files), 35)
			var extra string
			calls := 0
			syncer := testFileSync(func(p []pendingFile) (int, error) {
				calls++
				if len(p) != len(files) {
					t.Fatalf("staged %d", len(p))
				}
				for _, f := range files {
					if _, err := root.Lstat(f.name); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("premature publication of %q", f.name)
					}
				}
				switch test {
				case "sync-io":
					return 0, unix.EIO
				case "full":
					return 0, unix.ENOSPC
				case "short":
					return 1, p[0].out.Sync()
				case "cancel":
					cancel()
				case "collision", "swap":
					extra = files[0].name
					if test == "swap" {
						extra = p[0].stage.name
						if err := root.Remove(extra); err != nil {
							t.Fatal(err)
						}
					}
					if err := root.WriteFile(extra, []byte("preserve"), 0600); err != nil {
						t.Fatal(err)
					}
				case "parent":
					if err := root.Rename("folder", "moved"); err != nil {
						t.Fatal(err)
					}
					if err := root.Mkdir("folder", 0700); err != nil {
						t.Fatal(err)
					}
				}
				return 0, nil
			})
			done, err := reader.publishGroup(ctx, root, files, state, progress, make([]pendingFile, len(files)), syncer)
			if calls != 1 {
				t.Fatalf("sync called %d times: %v", calls, err)
			}
			if test == "short" || test == "unavailable" {
				if err != nil || done != len(files) || progress.counts.FilesDone != len(files) || progress.counts.BytesDone != 35 {
					t.Fatal(done, err, progress.counts)
				}
				for _, f := range files {
					if data, e := root.ReadFile(f.name); e != nil || string(data) != "content" {
						t.Fatal(e, string(data))
					}
				}
				return
			}
			if err == nil || done != 0 || progress.counts.FilesDone != 0 {
				t.Fatal(done, err, progress.counts)
			}
			want := map[string]error{"sync-io": unix.EIO, "full": unix.ENOSPC, "cancel": context.Canceled, "collision": os.ErrExist}[test]
			if want != nil && !errors.Is(err, want) {
				t.Fatalf("want %v, got %v", want, err)
			}
			if extra != "" {
				data, e := root.ReadFile(extra)
				if e != nil || string(data) != "preserve" {
					t.Fatalf("changed unrelated file %q: %v", data, e)
				}
			}
			if err := filepath.WalkDir(d, func(name string, e os.DirEntry, err error) error {
				if err == nil && !e.IsDir() && name != filepath.Join(d, extra) {
					t.Errorf("unexpected file %s", name)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRestoreLargeSiblingGroups(t *testing.T) {
	repo := setup(t)
	const count = 4*syncWindow + 47
	entries := []model.Entry{{Path: "nested", Kind: "dir", Mode: 0700, UID: os.Getuid(), GID: os.Getgid()}}
	values := make([]string, count)
	for i := range count {
		values[i] = fmt.Sprintf("payload/%d", i)
		e := repo.file(fmt.Sprintf("nested/%04d", i), values[i])
		if i%7 == 0 {
			e.Mode = 0400
		}
		entries = append(entries, e)
	}
	entries = append(entries, model.Entry{Kind: "hardlink", Path: "nested/link", Target: "nested/0000"}, model.Entry{Kind: "file", Path: "nested/empty", Mode: 0600, UID: os.Getuid(), GID: os.Getgid()})
	repo.chunks(t, values...)
	id := repo.snapshot(t, "pc", "docs", 0, entries)
	for _, cancelFirst := range []bool{false, true} {
		d := t.TempDir()
		if cancelFirst {
			ctx, cancel := context.WithCancel(t.Context())
			err := RestoreWithProgress(ctx, repo.s, repo.v, id, "", d, "", func(p RestoreProgress) {
				if p.BytesDone > 0 {
					cancel()
				}
			}, 2)
			cancel()
			if !errors.Is(err, context.Canceled) || !HasRestoreMarker(d) {
				t.Fatal(err)
			}
		}
		var last RestoreProgress
		if err := RestoreWithProgress(t.Context(), repo.s, repo.v, id, "", d, "", func(p RestoreProgress) { last = p }, 2); err != nil {
			t.Fatal(err)
		}
		if last.FilesDone != last.FilesTotal || last.BytesDone != last.BytesTotal || (!cancelFirst && last.FilesDone != count+1) || HasRestoreMarker(d) {
			t.Fatal(last)
		}
		if children, err := os.ReadDir(filepath.Join(d, "nested")); err != nil || len(children) != count+2 {
			t.Fatal(len(children), err)
		}
		for i, expected := range values {
			path := filepath.Join(d, entries[i+1].Path)
			st, err := os.Stat(path)
			if err != nil || st.Mode().Perm() != os.FileMode(entries[i+1].Mode) || !st.ModTime().Equal(entries[i+1].Mtime) {
				t.Fatalf("metadata %s: %v %v", path, st, err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != expected {
				t.Fatalf("file %d: %s %v", i, data, err)
			}
		}
		orig, err := os.Stat(filepath.Join(d, "nested", "0000"))
		if err != nil {
			t.Fatal(err)
		}
		alias, err := os.Stat(filepath.Join(d, "nested", "link"))
		if err != nil || !os.SameFile(orig, alias) {
			t.Fatal("hard link not preserved", err)
		}
	}
}

func TestRestoreMixedDirectories(t *testing.T) {
	repo := setup(t)
	repo.chunks(t, "first", "second")
	c, err := readCatalog(t.Context(), repo.s, repo.v, 2)
	if err != nil {
		t.Fatal(err)
	}
	var files []restoreFile
	for i := range maxSyncParents + 1 {
		value := "first"
		if i%2 != 0 {
			value = "second"
		}
		e := repo.file(fmt.Sprintf("dir%02d/item", i), value)
		files = append(files, restoreFile{name: e.Path, entry: &e})
	}
	if got := syncGroup(files); got != maxSyncParents {
		t.Fatal(got)
	}
	files = files[:maxSyncParents]
	for _, test := range []string{"success", "changed", "collision", "missing", "cancel"} {
		t.Run(test, func(t *testing.T) {
			d := t.TempDir()
			root, err := os.OpenRoot(d)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			for i := range files {
				if i == 12 && test == "missing" {
					continue
				}
				if err := root.Mkdir(fmt.Sprintf("dir%02d", i), 0700); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			called := false
			queue := testFileSync(func(batch []pendingFile) (int, error) {
				called = true
				switch test {
				case "changed":
					if err := root.Rename("dir12", "moved"); err != nil {
						t.Fatal(err)
					}
					if err := root.Mkdir("dir12", 0700); err != nil {
						t.Fatal(err)
					}
					if err := root.WriteFile(batch[12].stage.name, []byte("preserve"), 0600); err != nil {
						t.Fatal(err)
					}
				case "collision":
					if err := root.WriteFile("dir12/item", []byte("keep"), 0600); err != nil {
						t.Fatal(err)
					}
				case "cancel":
					cancel()
				}
				return 0, nil
			})
			progress := startRestoreProgress(func(RestoreProgress) {}, len(files), int64(len(files)/2*11))
			reader := newBlockReader(repo.s, repo.v, c, 2)
			pending := make([]pendingFile, len(files))
			done, err := reader.publishGroup(ctx, root, files, &restoreState{root: root, tag: "test"}, progress, pending, queue)
			want := 0
			switch test {
			case "changed":
				if err == nil {
					t.Fatal("replaced parent accepted")
				}
				data, e := root.ReadFile(pending[12].stage.name)
				if e != nil || string(data) != "preserve" {
					t.Fatal(e, string(data))
				}
				if entries, e := os.ReadDir(filepath.Join(d, "moved")); e != nil || len(entries) > 0 {
					t.Fatal(entries, e)
				}
			case "missing":
				if called || !errors.Is(err, os.ErrNotExist) {
					t.Fatal(called, err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case "collision":
				if !errors.Is(err, os.ErrExist) {
					t.Fatal(err)
				}
				data, e := root.ReadFile("dir12/item")
				if e != nil || string(data) != "keep" {
					t.Fatal(e, string(data))
				}
				want = 12
			case "success":
				if err != nil {
					t.Fatal(err)
				}
				want = len(files)
			}
			if done != want || progress.counts.FilesDone != want || progress.counts.BytesDone != int64(want/2*11) {
				t.Fatal(done, want, progress.counts)
			}
			for i, f := range files {
				if pending[i].out != nil {
					t.Fatal("file left open")
				}
				if test == "collision" && i == 12 {
					continue
				}
				data, e := root.ReadFile(f.name)
				if i >= want {
					if !errors.Is(e, os.ErrNotExist) {
						t.Fatal(i, e)
					}
					continue
				}
				if e != nil || string(data) != []string{"first", "second"}[i%2] {
					t.Fatal(i, e, string(data))
				}
			}
		})
	}
}

func TestMixedSyncLimits(t *testing.T) {
	files := make([]restoreFile, syncWindow+1)
	for i := range files {
		files[i] = restoreFile{name: fmt.Sprintf("data/%d", i), entry: &model.Entry{Size: 32, Chunks: []string{"a"}}}
		if i%16 == 7 {
			files[i].entry.Size = 96 << 10
		}
	}
	if n := syncGroup(files); n != syncWindow {
		t.Fatal("mixed group split early", n)
	}
	files[53].entry.Chunks = []string{"a", "b"}
	if n := syncGroup(files); n != 53 {
		t.Fatal("multi-chunk file grouped", n)
	}
	files[53].entry.Chunks = []string{"a"}
	files[49].entry.Size = maxSyncFile + 1
	if n := syncGroup(files); n != 49 {
		t.Fatal("oversized file grouped", n)
	}
	for _, f := range files {
		f.entry.Size = maxSyncFile
	}
	if n := syncGroup(files); n != minSyncGroup || n*maxSyncFile != syncBytes {
		t.Fatal("unexpected byte limit", n)
	}
}
