package maint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

type interruptedRead struct {
	store.Store
	key string
}

func (s interruptedRead) Get(ctx context.Context, key string) ([]byte, error) {
	if key == s.key {
		return nil, syscall.ECONNRESET
	}
	return s.Store.Get(ctx, key)
}

// Model the on-disk states left by a process that did not run its defers.
// Use independent packs to prove completed chunks are not fetched again.
func TestRestoreAfterCrash(t *testing.T) {
	r := setup(t)
	first := r.chunks(t, "prefix")
	last := r.chunks(t, "suffix")
	e := r.file("report", "prefix")
	e.Chunks = append(e.Chunks, r.v.ID("chunk", []byte("suffix")))
	e.Size += 6
	id := r.snapshot(t, "nas", "docs", 1, []model.Entry{e})
	for _, tc := range []struct {
		name, a, b        string
		reject, published bool
	}{
		{name: "between writes", a: "prefix"},
		{name: "torn write", a: "prefixsu"},
		{name: "second interruption", a: "prefix", b: "prefixsu"},
		{name: "second interruption reversed", a: "prefixsu", b: "prefix"},
		{name: "full file before publication", b: "prefixsuffix"},
		{name: "full file after publication", a: "prefixsuffix", published: true},
		{name: "changed tail", a: "prefixx", reject: true},
		{name: "changed shorter copy", a: "broken", b: "prefixsu", reject: true},
		{name: "changed longer copy", a: "prefix", b: "prefixx", reject: true},
		{name: "appended data", a: "prefixsuffix!", reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := t.TempDir()
			tag, err := markerTag(dest, r.v, id, "")
			if err != nil {
				t.Fatal(err)
			}
			parts := (&restoreState{tag: tag}).partialNames(r.v, e.Path)
			write := func(name, value string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dest, name), []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(restoreMarker, tag)
			write(".sovrel-part-unrelated", "keep")
			if tc.a != "" {
				write(parts[0], tc.a)
			}
			if tc.b != "" {
				write(parts[1], tc.b)
			}
			target := filepath.Join(dest, e.Path)
			if tc.published {
				if err := os.Link(filepath.Join(dest, parts[0]), target); err != nil {
					t.Fatal(err)
				}
			}
			counts := countingPackStore{r.s, map[string]int{}}
			err = Restore(t.Context(), counts, r.v, id, "", dest, 1)
			if b, err := os.ReadFile(filepath.Join(dest, ".sovrel-part-unrelated")); err != nil || string(b) != "keep" {
				t.Fatal("unrelated file touched")
			}
			if tc.reject {
				if err == nil || !HasRestoreMarker(dest) {
					t.Fatal("accepted changed data")
				}
				if _, err := os.Lstat(target); !os.IsNotExist(err) {
					t.Fatal("file published")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if counts.reads[first] != 0 {
				t.Fatal("downloaded verified prefix")
			}
			if tc.b == "prefixsuffix" || tc.published {
				if counts.reads[last] != 0 {
					t.Fatal("downloaded verified suffix")
				}
			} else if counts.reads[last] != 1 {
				t.Fatal(counts.reads)
			}
			if b, err := os.ReadFile(target); err != nil || string(b) != "prefixsuffix" {
				t.Fatal("wrong restored bytes")
			}
			if files, err := os.ReadDir(dest); err != nil || len(files) != 2 || HasRestoreMarker(dest) {
				t.Fatal("temporary files remain", files, err)
			}
		})
	}
}

func TestInterruptedRestore(t *testing.T) {
	r := setup(t)
	first := r.chunks(t, "complete")
	prefix := r.chunks(t, "first half")
	last := r.chunks(t, "second half")
	large := r.file("b", "first half")
	large.Size += int64(len("second half"))
	large.Chunks = append(large.Chunks, r.v.ID("chunk", []byte("second half")))
	entries := []model.Entry{r.file("a", "complete"), large}
	id := r.snapshot(t, "nas", "docs", 1, entries)
	newer := r.snapshot(t, "nas", "docs", 0, entries)
	for _, mode := range []string{"resume", "tamper", "partial", "marker", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			dest := t.TempDir()
			ctx := t.Context()
			broken := interruptedRead{r.s, "packs/" + last}
			if err := Restore(ctx, broken, r.v, id, "", dest, 1); !errors.Is(err, syscall.ECONNRESET) {
				t.Fatalf("expected interruption, got %v", err)
			}
			if got, err := PendingRestore(dest, r.v, ""); err != nil || got != id {
				t.Fatal(got, err)
			}
			if _, err := PendingRestore(dest, r.v, "b"); err == nil {
				t.Fatal("selection changed")
			}
			if err := Restore(ctx, r.s, r.v, newer, "", dest, 1); err == nil {
				t.Fatal("snapshot changed")
			}
			if _, err := os.Stat(filepath.Join(dest, "b")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("published incomplete file")
			}
			parts, _ := filepath.Glob(filepath.Join(dest, ".sovrel-part-*"))
			if len(parts) != 1 {
				t.Fatalf("expected resumable chunk, got %v", parts)
			}
			if bad, err := latched(ctx, r.s); err != nil || bad {
				t.Fatalf("network error latched corruption: %v", err)
			}
			if mode == "cancel" {
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				if err := Restore(cancelled, r.s, r.v, id, "", dest, 1); err == nil || !HasRestoreMarker(dest) {
					t.Fatal("lost progress on cancel")
				}
			}
			if mode == "tamper" || mode == "partial" || mode == "marker" {
				file := map[string]string{"tamper": filepath.Join(dest, "a"), "partial": parts[0], "marker": filepath.Join(dest, restoreMarker)}[mode]
				if err := os.WriteFile(file, []byte("modified"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := Restore(ctx, r.s, r.v, id, "", dest, 1); err == nil {
					t.Fatal("accepted modified data")
				}
				if buf, _ := os.ReadFile(file); string(buf) != "modified" {
					t.Fatal("modified file was overwritten")
				}
				return
			}
			counts := countingPackStore{r.s, map[string]int{}}
			if err := Restore(ctx, counts, r.v, id, "", dest, 1); err != nil {
				t.Fatal(err)
			}
			if counts.reads[first] != 0 || counts.reads[prefix] != 0 || counts.reads[last] != 1 {
				t.Fatal(counts.reads)
			}
			if b, err := os.ReadFile(filepath.Join(dest, "b")); err != nil || string(b) != "first halfsecond half" {
				t.Fatal(string(b), err)
			}
			if files, _ := os.ReadDir(dest); len(files) != 2 || HasRestoreMarker(dest) {
				t.Fatal(files)
			}
			if err := Restore(ctx, r.s, r.v, id, "", dest, 1); err == nil {
				t.Fatal("overwriting completed restore")
			}
		})
	}
}

func TestInterruptedMultiPathRestoreKeepsSelection(t *testing.T) {
	r := setup(t)
	r.chunks(t, "alpha")
	missingPack := r.chunks(t, "bravo")
	r.chunks(t, "charlie")
	id := r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("a", "alpha"), r.file("b", "bravo"), r.file("c", "charlie")})
	dest := t.TempDir()
	if err := RestorePathsWithProgress(t.Context(), interruptedRead{r.s, "packs/" + missingPack}, r.v, id, []string{"b", "a"}, dest, "", nil, 1); !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("expected interrupted transfer: %v", err)
	}
	if err := RestorePathsWithProgress(t.Context(), r.s, r.v, id, []string{"a", "c"}, dest, "", nil, 1); err == nil {
		t.Fatal("resumed with a changed selection")
	}
	if err := RestorePathsWithProgress(t.Context(), r.s, r.v, id, []string{"a", "b"}, dest, "", nil, 1); err != nil {
		t.Fatalf("resume selected files: %v", err)
	}
	for _, name := range []string{"a", "b"} {
		if _, err := os.ReadFile(filepath.Join(dest, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "c")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("restored an unselected file", err)
	}
}

func TestRestoreExercise(t *testing.T) {
	r := setup(t)
	r.chunks(t, "old")
	r.snapshot(t, "nas", "docs", 2, []model.Entry{r.file("old", "old")})
	pack := r.chunks(t, "latest")
	id := r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("current", "latest")})
	data := strings.Repeat("x", 1<<20)
	r.chunks(t, data)
	large := r.file("test.sql", data)
	for i := 1; i < 17; i++ {
		large.Chunks = append(large.Chunks, large.Chunks[0])
		large.Size += int64(len(data))
	}
	db := r.snapshot(t, "nas", "db", 0, []model.Entry{large})
	cache := t.TempDir()
	for _, s := range []store.Store{r.s, r.s, interruptedRead{r.s, "packs/" + pack}} {
		reports := map[string]RestoreTestResult{}
		err := VerifyWithRestoreTest(t.Context(), s, r.v, cache, 30, false, nil, func(result RestoreTestResult) { reports[result.Job] = result }, 2)
		if _, broken := s.(interruptedRead); broken {
			if !errors.Is(err, syscall.ECONNRESET) {
				t.Fatal("missed failed restore exercise", err)
			}
		} else if err != nil || len(reports) != 2 || reports["docs"].Snapshot != id || reports["docs"].Bytes != 6 || reports["db"].Snapshot != db || !reports["db"].Partial || reports["db"].Bytes != 1<<20 {
			t.Fatal(err, reports)
		}
		if remaining, _ := filepath.Glob(filepath.Join(cache, ".restore-test-*")); len(remaining) > 0 {
			t.Fatal(remaining)
		}
	}
}

func TestPackLocality(t *testing.T) {
	r := setup(t)
	var entries []model.Entry
	for i := 0; i < 80; i++ {
		body := fmt.Sprintf("%d", i%8)
		if i < 8 {
			r.chunks(t, body)
		}
		entries = append(entries, r.file(fmt.Sprintf("test-%03d", i), body))
	}
	id := r.snapshot(t, "nas", "docs", 0, entries)
	s := countingPackStore{r.s, map[string]int{}}
	if err := Restore(t.Context(), s, r.v, id, "", t.TempDir(), 1); err != nil {
		t.Fatal(err)
	}
	if len(s.reads) != 8 {
		t.Fatal(s.reads)
	}
	for _, n := range s.reads {
		if n != 1 {
			t.Fatal(s.reads)
		}
	}
}

func TestResumeTornChunkReportsRepositoryCorruption(t *testing.T) {
	r := setup(t)
	ctx := t.Context()
	pack := r.chunks(t, "content")
	key := "packs/" + pack
	id := r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("document", "content")})
	dir := t.TempDir()
	tag, err := markerTag(dir, r.v, id, "")
	if err != nil {
		t.Fatal(err)
	}
	part := (&restoreState{tag: tag}).partialNames(r.v, "document")[0]
	for name, data := range map[string]string{restoreMarker: tag, part: "con"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// A temporary outage must be retryable and leave the repository healthy.
	if err := Restore(ctx, interruptedRead{r.s, key}, r.v, id, "", dir, 1); !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("expected network error, got %v", err)
	}
	if bad, err := latched(ctx, r.s); err != nil || bad {
		t.Fatal("network error classified as corruption", err)
	}
	data, err := r.s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err := r.s.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := r.s.PutNew(ctx, key, data); err != nil {
		t.Fatal(err)
	}
	if err := Restore(ctx, r.s, r.v, id, "", dir, 1); err == nil {
		t.Fatal("accepted corrupt pack")
	}
	if bad, err := latched(ctx, r.s); err != nil || !bad {
		t.Fatal("corrupt pack not recorded during partial chunk verification", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "document")); !os.IsNotExist(err) {
		t.Fatal("published incomplete file", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, part)); err != nil || string(got) != "con" || !HasRestoreMarker(dir) {
		t.Fatal("lost partial restore", err)
	}
}
