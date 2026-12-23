package maint

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
)

func pagedRestorePoint(t *testing.T, r repository, packs []string, groups ...[]model.Entry) string {
	t.Helper()
	snap := model.Snapshot{Host: "test", Job: "tree", Version: 2, Created: time.Now().UTC(), Packs: packs}
	for _, page := range groups {
		data, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		frame := binary.BigEndian.AppendUint32([]byte{0}, uint32(len(data)))
		frame = append(frame, data...)
		id := r.v.ID("manifest-page", frame)
		key := "pages/" + id
		sealed, err := r.v.Seal(key, frame)
		if err != nil {
			t.Fatal(err)
		}
		if err = r.s.PutNew(t.Context(), key, sealed); err != nil {
			t.Fatal(err)
		}
		snap.Pages = append(snap.Pages, id)
	}
	return r.commitSnapshot(t, snap)
}

func TestPagedRestoreLinkSelection(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprint(reverse), func(t *testing.T) {
			r := setup(t)
			original := r.file("original", "keep")
			other := r.file("other", "skip")
			original.PackRefs = []uint32{0}
			other.PackRefs = []uint32{1}
			packs := []string{r.chunks(t, "keep"), r.chunks(t, "skip")}
			a := []model.Entry{original, other}
			b := []model.Entry{{Kind: "hardlink", Path: "x", Target: "original"}, {Kind: "hardlink", Path: "y", Target: "original"}}
			if reverse {
				a, b = b, a
			}
			id := pagedRestorePoint(t, r, packs, a, b)
			remote := &metadataReads{Store: r.s, gets: map[string]int{}, lists: map[string]int{}}
			dest := t.TempDir()
			if err := RestorePathsWithProgress(t.Context(), remote, r.v, id, []string{"x", "y"}, dest, "", nil, 2); err != nil {
				t.Fatal(err)
			}
			files, err := os.ReadDir(dest)
			if err != nil || len(files) != 2 {
				t.Fatalf("entries %d, err %v", len(files), err)
			}
			first, err := os.Stat(filepath.Join(dest, "x"))
			if err != nil {
				t.Fatal(err)
			}
			second, err := os.Stat(filepath.Join(dest, "y"))
			if err != nil || !os.SameFile(first, second) {
				t.Fatalf("lost hard link: %v", err)
			}
			data, err := os.ReadFile(filepath.Join(dest, "y"))
			if err != nil || string(data) != "keep" {
				t.Fatalf("wrong content: %v", err)
			}
			if n := manifestGets(remote); n != 3 {
				t.Fatalf("expected two initial pages and one link target page, got %d reads", n)
			}
			if remote.gets["indexes/"+packs[1]] != 0 || remote.gets["packs/"+packs[1]] != 0 {
				t.Fatal("unrelated file fetched")
			}
		})
	}
}

func TestPagedRestoreRejectsInvalidUnselectedNamespace(t *testing.T) {
	for _, bad := range []model.Entry{
		{Path: "wanted", Kind: "dir"},
		{Path: "missing/child", Kind: "dir"},
		{Path: "bad", Kind: "hardlink", Target: "unknown"},
		{Path: "invalid", Kind: "symlink"},
		{Path: "../escape", Kind: "file"},
		{Path: "extra", Kind: "dir", Chunks: []string{"x"}},
	} {
		t.Run(bad.Kind, func(t *testing.T) {
			r := setup(t)
			wanted := r.file("wanted", "ok")
			wanted.PackRefs = []uint32{0}
			id := pagedRestorePoint(t, r, []string{r.chunks(t, "ok")}, []model.Entry{wanted}, []model.Entry{bad})
			dest := filepath.Join(t.TempDir(), "untouched")
			if err := Restore(t.Context(), r.s, r.v, id, "wanted", dest, 2); err == nil {
				t.Fatal("invalid namespace accepted")
			}
			if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("destination was modified")
			}
		})
	}
}

func TestPagedRestoreStaleHintsCheckAllSizes(t *testing.T) {
	r := setup(t)
	r.chunks(t, "ok", "other")
	wanted := r.file("wanted", "ok")
	wanted.PackRefs = []uint32{0}
	other := r.file("other", "other")
	other.Size++
	id := pagedRestorePoint(t, r, []string{strings.Repeat("a", 64)}, []model.Entry{wanted}, []model.Entry{other})
	err := Restore(t.Context(), r.s, r.v, id, "wanted", t.TempDir(), 2)
	if err == nil || !strings.Contains(err.Error(), "expected 6 bytes") {
		t.Fatalf("stale hint bypassed complete size check: %v", err)
	}
}

func TestRestorePublicationRaceInFreshNestedDirectory(t *testing.T) {
	r := setup(t)
	body := "restored"
	r.chunks(t, body)
	id := r.snapshot(t, "nas", "tree", 0, []model.Entry{{Path: "nested", Kind: "dir", Mode: 0700}, r.file("nested/file", body)})
	dest := t.TempDir()
	target := filepath.Join(dest, "nested", "file")
	var once bool
	var writeErr error
	err := RestoreWithProgress(t.Context(), r.s, r.v, id, "", dest, "", func(p RestoreProgress) {
		if !once && p.FilesTotal > 0 {
			once = true
			writeErr = os.WriteFile(target, []byte("unrelated"), 0600)
		}
	}, 2)
	if !once || writeErr != nil || !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected no-replace error, got %v / %v", writeErr, err)
	}
	if got, e := os.ReadFile(target); e != nil || string(got) != "unrelated" {
		t.Fatalf("concurrent file was lost: %v", e)
	}
}

func TestRestoreIndependentPublicationAndCancellation(t *testing.T) {
	files := make([]restoreFile, 8)
	for i := range files {
		files[i] = restoreFile{name: fmt.Sprint(i), entry: &model.Entry{}}
	}
	reader := newBlockReader(nil, nil, nil, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release := make(chan struct{})
	err := reader.publishFiles(ctx, files, false, startRestoreProgress(nil, len(files), 0), func(ctx context.Context, f restoreFile) error {
		switch f.name {
		case "0":
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		case "7":
			close(release)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("write failed")
	err = reader.publishFiles(ctx, files, false, startRestoreProgress(nil, len(files), 0), func(ctx context.Context, f restoreFile) error {
		if f.name == "0" {
			return failure
		}
		<-ctx.Done()
		return ctx.Err()
	})
	if !errors.Is(err, failure) {
		t.Fatalf("worker error lost: %v", err)
	}
}

func TestRestoreIdentityNames(t *testing.T) {
	if !exactRestoreNames([]string{"docs/a", "résultats", "child/" + strings.Repeat("a", 255)}) {
		t.Fatal("ordinary name required rewriting")
	}
	for _, p := range []string{restoreMarker, restoreMarker + "/file", "child/" + strings.Repeat("a", 256)} {
		if exactRestoreNames([]string{p}) {
			t.Fatalf("bypassed mapping for %q", p)
		}
	}
}

func manifestGets(remote *metadataReads) int {
	n := 0
	for key, count := range remote.gets {
		if strings.HasPrefix(key, "pages/") {
			n += count
		}
	}
	return n
}

func TestPagedPreviewLegacyIndexes(t *testing.T) {
	r := setup(t)
	r.chunks(t, "ok", "other")
	unrelated := r.file("other", "other")
	unrelated.Size++
	id := pagedRestorePoint(t, r, nil, []model.Entry{r.file("wanted", "ok")}, []model.Entry{unrelated})
	remote := &metadataReads{Store: r.s, gets: map[string]int{}, lists: map[string]int{}}
	data, err := Preview(t.Context(), remote, r.v, id, "wanted")
	if err != nil || string(data) != "ok" || manifestGets(remote) != 2 {
		t.Fatalf("preview %q, err %v, page reads %d", data, err, manifestGets(remote))
	}
	if _, err = Preview(t.Context(), remote, r.v, id, "other"); err == nil {
		t.Fatal("preview ignored size mismatch")
	}
}

func TestRestoreDuplicatePackLocations(t *testing.T) {
	r := setup(t)
	live := r.chunks(t, "same")
	one, two := r.file("one", "same"), r.file("two", "same")
	one.PackRefs = []uint32{0}
	two.PackRefs = []uint32{1}
	for _, stale := range []string{strings.Repeat("f", 64), strings.Repeat("0", 64)} {
		remote := &metadataReads{Store: r.s, gets: map[string]int{}, lists: map[string]int{}}
		for _, table := range [][]string{{stale, live}, {live, stale}} {
			c, err := readSelectedCatalog(t.Context(), remote, r.v, "", model.Snapshot{Packs: table, Entries: []model.Entry{one, two}}, 2)
			if err != nil || len(c.packs) != 1 || c.packs[0] != live || c.chunks[one.Chunks[0]] != (location{pack: live, size: 4}) {
				t.Fatalf("duplicate selection failed: %v", err)
			}
		}
		wantStale := 0
		if stale < live {
			wantStale = 2
		}
		if remote.gets["indexes/"+live] != 2 || remote.gets["indexes/"+stale] != wantStale {
			t.Fatal("unexpected duplicate index reads", remote.gets)
		}
	}
}

func TestPagedRestoreRetriesDuplicateHintsBeforeListing(t *testing.T) {
	r := setup(t)
	a, b := r.chunks(t, "left"), r.chunks(t, "right")
	body := "right"
	if a > b {
		a, b = b, a
		body = "left"
	}
	// The first candidate is missing, the second is valid but does not
	// contain this chunk, and only the third can satisfy the selection.
	missing := strings.Repeat("0", 64)
	group := []model.Entry{{Kind: "dir", Path: "chosen", Mode: 0700}}
	for i := range 3 {
		e := r.file(fmt.Sprintf("chosen/%d", i), body)
		e.PackRefs = []uint32{uint32(i)}
		group = append(group, e)
	}
	id := pagedRestorePoint(t, r, []string{missing, a, b}, group)
	remote := &metadataReads{Store: r.s, gets: map[string]int{}, lists: map[string]int{}}
	dest := t.TempDir()
	if err := Restore(t.Context(), remote, r.v, id, "chosen", dest, 2); err != nil {
		t.Fatal(err)
	}
	if len(remote.lists) != 0 || manifestGets(remote) != 1 || remote.gets["packs/"+b] != 1 || remote.gets["packs/"+a] != 0 {
		t.Fatalf("unexpected reads: %v, lists: %v", remote.gets, remote.lists)
	}
	for _, pack := range []string{missing, a, b} {
		if remote.gets["indexes/"+pack] != 1 {
			t.Fatalf("index reads: %v", remote.gets)
		}
	}
	for _, e := range group[1:] {
		data, err := os.ReadFile(filepath.Join(dest, e.Path))
		if err != nil || string(data) != body {
			t.Fatalf("wrong content at %s: %v", e.Path, err)
		}
	}
}

func TestRestoreDuplicateHintsPreserveFallback(t *testing.T) {
	r := setup(t)
	live := r.chunks(t, "same")
	missing := strings.Repeat("0", 64)
	one, two := r.file("one", "same"), r.file("two", "same")
	one.PackRefs, two.PackRefs = []uint32{0}, []uint32{1}
	snap := model.Snapshot{Packs: []string{missing, strings.Repeat("f", 64)}}
	entries := map[string]*model.Entry{"one": &one, "two": &two}
	remote := &metadataReads{Store: r.s, gets: map[string]int{}, lists: map[string]int{}}
	c, err := restoreCatalog(t.Context(), remote, r.v, snap, entries, "", 2, false)
	if err != nil || c.chunks[one.Chunks[0]].pack != live || remote.lists["indexes/"] != 1 {
		t.Fatalf("exhausted hints did not trigger a catalog scan: %v, lists: %v", err, remote.lists)
	}

	// A damaged index must not be interpreted as a missing index.
	if err := r.s.PutNew(t.Context(), "indexes/"+missing, []byte("damaged")); err != nil {
		t.Fatal(err)
	}
	snap.Packs[1] = live
	snap.Entries = []model.Entry{one, two}
	if _, err := readSelectedCatalog(t.Context(), remote, r.v, "", snap, 2); err == nil {
		t.Fatal("damaged index was ignored")
	}
}

func TestRestoreBoundedWorkers(t *testing.T) {
	for requested, want := range map[int]int{-1: parallel.DefaultWorkers, 0: parallel.DefaultWorkers, 1: 1, 17: parallel.MaxWorkers} {
		r := newBlockReader(nil, nil, nil, requested)
		if r.workers != want || cap(r.slots) != want {
			t.Fatalf("limit %d: workers=%d slots=%d", requested, r.workers, cap(r.slots))
		}
	}
}

func TestRestoreManyPaths(t *testing.T) {
	paths := []string{"a", "a/b", "apps/log", "app/one", "app/one"}
	for i := range 12000 {
		paths = append(paths, fmt.Sprintf("d/%d", i))
	}
	match := restoreMatcher(paths)
	for path, want := range map[string]bool{"a": true, "a/d/e": true, "app": false, "app/one": true, "app/ones": false, "d/11999/data": true, "d/119990": false, "d/0": true, "x/d/0": false, "apps/logs": false} {
		if match(path) != want {
			t.Errorf("path %q want %v", path, want)
		}
	}
}

func TestGroupRestoreFilesStableAndCancelable(t *testing.T) {
	c := &catalog{chunks: map[string]location{"x": {pack: "a"}, "y": {pack: "b"}, "z": {pack: "a"}}}
	var files []restoreFile
	var first, empty, second []string
	for i := range 8195 {
		e := &model.Entry{}
		name := fmt.Sprint(i)
		switch i % 4 {
		case 0:
			e.Chunks = []string{"x"}
			first = append(first, name)
		case 1:
			empty = append(empty, name)
		case 2:
			e.Chunks = []string{"z"}
			first = append(first, name)
		case 3:
			e.Chunks = []string{"y"}
			second = append(second, name)
		}
		files = append(files, restoreFile{name, e})
	}
	stop, cancel := context.WithCancel(t.Context())
	cancel()
	if err := groupRestoreFiles(stop, files, c); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := groupRestoreFiles(t.Context(), files, c); err != nil {
		t.Fatal(err)
	}
	for i, want := range append(append(first, empty...), second...) {
		if files[i].name != want {
			t.Fatalf("at %d: got %q want %q", i, files[i].name, want)
		}
	}
	files[1], files[len(first)] = files[len(first)], files[1]
	if err := groupRestoreFiles(t.Context(), files, c); err != nil || len(files[1].entry.Chunks) != 0 {
		t.Fatal("unneeded regrouping for empty files", err)
	}
}

func TestRestoreCancelAtPublicationBoundary(t *testing.T) {
	r := setup(t)
	r.chunks(t, "hello")
	id := r.snapshot(t, "nas", "tree", 0, []model.Entry{r.file("test", "hello")})
	dest := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := RestoreWithProgress(ctx, r.s, r.v, id, "", dest, "", func(p RestoreProgress) {
		if p.FilesDone == 1 {
			cancel()
		}
	}, 2)
	if !errors.Is(err, context.Canceled) || !HasRestoreMarker(dest) {
		t.Fatalf("lost interruption: %v", err)
	}
	if err := Restore(t.Context(), r.s, r.v, id, "", dest, 2); err != nil || HasRestoreMarker(dest) {
		t.Fatalf("resume failed: %v", err)
	}
}

func TestOrderedPrefixValidation(t *testing.T) {
	file := func(p string) model.Entry { return model.Entry{Path: p, Kind: "file"} }
	dir := func(p string) model.Entry { return model.Entry{Path: p, Kind: "dir"} }
	for _, tc := range []struct {
		name  string
		extra []model.Entry
		valid bool
	}{
		{"duplicate across pages", []model.Entry{file("a"), file("z")}, false},
		{"file replaced with directory", []model.Entry{dir("b")}, false},
		{"ordinary file as parent", []model.Entry{file("b/child")}, false},
		{"missing parent", []model.Entry{file("d/child")}, false},
		{"child before parent", []model.Entry{file("d/child"), dir("d")}, true},
		{"previous page target", []model.Entry{{Kind: "hardlink", Path: "x", Target: "a"}}, true},
		{"missing target", []model.Entry{{Kind: "hardlink", Path: "x", Target: "c"}}, false},
		{"legacy order", []model.Entry{file("d"), file("c")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := setup(t)
			id := pagedRestorePoint(t, r, nil, []model.Entry{file("a"), file("b")}, tc.extra)
			for _, selective := range []bool{false, true} {
				_, _, err := readRestoreTree(t.Context(), r.s, r.v, id, 2, selective, func(string) bool { return false })
				if (err == nil) != tc.valid {
					t.Fatalf("selective=%v error=%v", selective, err)
				}
			}
			err := Verify(t.Context(), r.s, r.v, filepath.Join(r.dir, "ledger"), 30, true, 2)
			if (err == nil) != tc.valid {
				t.Fatalf("verify error=%v", err)
			}
		})
	}
}
