package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSelectedFilesMatchesUnfilteredWalk(t *testing.T) {
	f := setup(t)
	for i := 2100; i >= 0; i-- {
		write(t, filepath.Join(f.source, fmt.Sprintf("item-%04d.json", i)), []byte("row"))
	}
	for _, file := range []string{"all/file", "all/sub/child", "all/sub/private", "deep/more/é.json", "deep/omit.txt", "all/skip.tmp", "empty/omit"} {
		write(t, filepath.Join(f.source, file), []byte(file))
	}
	root := f.job.Roots[0]
	root.Include = []string{"item-?100.json", "all", "deep/**/*.json"}
	root.Exclude = []string{"**/*.tmp", "item-1100.json"}
	protected, err := protect([]string{filepath.Join(f.source, "all/sub/private")})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"root/all/file", "root/all/sub/child", "root/deep/more/é.json", "root/item-0100.json", "root/item-2100.json"}
	var reference []string
	for _, filter := range []bool{false, true} {
		var files, paths []string
		w := walker{filterBeforeSort: filter, protected: protected, emit: func(item sourceItem) error {
			paths = append(paths, item.Entry.Path)
			if item.Entry.Kind == "file" {
				files = append(files, item.Entry.Path)
			}
			return nil
		}}
		if err := w.walk(t.Context(), root); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(files, want) {
			t.Fatalf("filter=%t, selected %v", filter, files)
		}
		if filter && !slices.Equal(reference, paths) {
			t.Fatalf("directory structure or order changed: %v vs %v", reference, paths)
		}
		reference = paths
	}
}

func TestSelectedFilesStopsOnError(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ctx, cancel := context.WithCancel(t.Context())
	view := sourceDirectoryFS{FS: root.FS(), ctx: ctx, includes: []string{"*.json"}}
	if _, err := view.ReadDir("gone"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lost directory error: %v", err)
	}
	cancel()
	if _, err := view.ReadDir("."); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
}

func TestLiteralSelectionEquivalence(t *testing.T) {
	f := setup(t)
	root := f.job.Roots[0]
	include := []string{"all", "a/é.json", "b/data", "private", "keep", "a/deny", "a/literal", "a/literal", "z/other"}
	want := []string{"root/a/literal", "root/a/é.json", "root/all/nested/deeper", "root/all/other", "root/b/data", "root/keep"}
	for _, name := range []string{"a/é.json", "a/literal", "a/deny", "a/other", "a/data", "all/nested/deeper", "all/deny", "all/other", "allish/miss", "b/data", "b/other", "private", "keep", "unselected"} {
		write(t, filepath.Join(f.source, name), []byte(name))
	}
	protected, err := protect([]string{filepath.Join(f.source, "private")})
	if err != nil {
		t.Fatal(err)
	}
	root.Include = include
	root.Exclude = []string{"**/deny"}
	if literalSelections(include) == nil {
		t.Fatal("missing literal index")
	}
	for _, filter := range []bool{false, true} {
		var got []string
		w := walker{protected: protected, filterBeforeSort: filter, emit: func(i sourceItem) error {
			if i.Entry.Kind == "file" {
				got = append(got, i.Entry.Path)
			}
			return nil
		}}
		if err := w.walk(t.Context(), root); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(want, got) {
			t.Fatalf("filter=%t: %v", filter, got)
		}
	}
	for _, p := range []string{"a/*.json", "a/**", "?", "f[01]", "{a,b}", "a/../data", "a//b", "a\\b", "a/\uFFFD", "a/\xff"} {
		if literalSelections(append(slices.Clone(include), p)) != nil {
			t.Fatalf("unexpected literal %q", p)
		}
	}
	if literalSelections(include[:7]) != nil {
		t.Fatal("indexed a short list")
	}
}

func BenchmarkSelectedSiblings(b *testing.B) {
	var patterns []string
	for i := range 128 {
		patterns = append(patterns, fmt.Sprintf("one/directory/%08d.json", i))
	}
	names := make([]string, 4096)
	for i := range names {
		names[i] = fmt.Sprintf("one/directory/%08d.json", i)
	}
	for _, index := range []bool{false, true} {
		b.Run(fmt.Sprintf("indexed=%t", index), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				s := sourceDirectoryFS{includes: patterns}
				if index {
					s.exact = literalSelections(patterns)
				}
				n := 0
				for _, name := range names {
					if s.selected(name) {
						n++
					}
				}
				if n != len(patterns) {
					b.Fatal(n)
				}
			}
		})
	}
}
