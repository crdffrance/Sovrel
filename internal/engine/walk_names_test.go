package engine

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestDirectoryNamesMerge(t *testing.T) {
	var d directoryNames
	var want []string
	for i := range 5 {
		names := []string{fmt.Sprint(i), strings.Repeat("long", 40) + fmt.Sprint(i), "z", "x", "x\n", "Σ", string([]byte{0xff, byte('a' + i)})}
		for j := range nameRunSize {
			names = append(names, fmt.Sprintf("prefix-%08d.bin", j*5+i))
		}
		want = append(want, names...)
		slices.Sort(names)
		d.runs = append(d.runs, encodeNames(names))
	}
	heap.Init(&d.runs)
	slices.Sort(want)
	for i, expected := range want {
		if got := d.next(); got != expected {
			t.Fatalf("entry %d got %q want %q", i, got, expected)
		}
	}
	if d.next() != "" || len(d.runs) != 0 {
		t.Fatal("unconsumed names")
	}
}

func TestDirectoryNamesTraversal(t *testing.T) {
	base := t.TempDir()
	deep := strings.Repeat("a/", 38)
	for _, item := range []string{"skip/one", "b/2", "b/10", "b/more/£", "1", "d\nq", deep + "last"} {
		if runtime.GOOS == "windows" && strings.Contains(item, "\n") {
			continue
		}
		write(t, filepath.Join(base, item), []byte("file"))
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink("../b", filepath.Join(base, "b", "symlink")); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	st, err := root.Stat(".")
	if err != nil {
		t.Fatal(err)
	}
	s := sourceDirectoryFS{FS: root.FS(), ctx: t.Context()}
	var got []string
	visit := func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == "skip" {
			return fs.SkipDir
		}
		got = append(got, path)
		return nil
	}
	if err := fs.WalkDir(s, ".", visit); err != nil {
		t.Fatal(err)
	}
	want := got
	got = nil
	if err := s.walk(root, st, visit); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("walk order changed: got %q vs %q", got, want)
	}
}

func TestDirectoryNamesCancellationAndReplacement(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix rooted traversal")
	}
	base := t.TempDir()
	write(t, filepath.Join(base, "a", "file"), []byte("test"))
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	f, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := readDirectoryNames(ctx, f); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	st, err := root.Stat(".")
	if err != nil {
		t.Fatal(err)
	}
	s := sourceDirectoryFS{FS: root.FS(), ctx: t.Context()}
	err = s.walk(root, st, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == "a" {
			if err := os.Rename(filepath.Join(base, "a"), filepath.Join(base, "b")); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(base, "a", "replacement"), nil)
		}
		if path == "a/replacement" {
			t.Fatal("walked replaced directory")
		}
		return nil
	})
	if !errors.Is(err, errSourceChanged) {
		t.Fatalf("directory replacement: %v", err)
	}
}

func BenchmarkDirectoryListing(b *testing.B) {
	if runtime.GOOS == "windows" {
		b.Skip("Unix rooted traversal")
	}
	base := b.TempDir()
	const n = 2*nameRunSize + 3
	for i := range n {
		if err := os.WriteFile(filepath.Join(base, fmt.Sprintf("file-%08d.json.gz", i)), nil, 0600); err != nil {
			b.Fatal(err)
		}
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		b.Fatal(err)
	}
	defer root.Close()
	s := sourceDirectoryFS{FS: root.FS(), ctx: b.Context(), parallelStat: true}
	st, err := root.Stat(".")
	if err != nil {
		b.Fatal(err)
	}
	for _, compact := range []bool{false, true} {
		b.Run(fmt.Sprintf("compact=%t", compact), func(b *testing.B) {
			walk := func(visit fs.WalkDirFunc) error {
				if compact {
					return s.walk(root, st, visit)
				}
				return fs.WalkDir(s, ".", visit)
			}
			// Compare live heap at the first leaf, separately from
			// cumulative allocations and timed traversal.
			var before, first runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			err := walk(func(path string, d fs.DirEntry, err error) error {
				if err != nil || path == "." {
					return err
				}
				runtime.GC()
				runtime.ReadMemStats(&first)
				return fs.SkipAll
			})
			if err != nil {
				b.Fatal(err)
			}
			b.ResetTimer()
			b.ReportAllocs()
			b.ReportMetric(float64(int64(first.HeapAlloc)-int64(before.HeapAlloc)), "live-B")
			for range b.N {
				count := 0
				err := walk(func(path string, d fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					count++
					_, e := d.Info()
					return e
				})
				if err != nil || count != n+1 {
					b.Fatalf("count=%d, err=%v", count, err)
				}
			}
		})
	}
}

func TestDirectoryBatchOrderAndErrors(t *testing.T) {
	base := t.TempDir()
	const n = 2*smallBatchSize + 1
	var names []string
	for i := range n {
		name := fmt.Sprintf("%05d", i)
		names = append(names, name)
		if i != smallBatchSize/2 {
			write(t, filepath.Join(base, name), nil)
		}
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, stop := range []string{"none", "error", "cancel"} {
		ctx, cancel := context.WithCancel(t.Context())
		d := directoryNames{single: slices.Clone(names)}
		count := 0
		stopErr := errors.New("stop")
		err := d.statBatches(ctx, root, func(name string, info fs.FileInfo, err error) error {
			if names[count] != name {
				t.Fatalf("entry %d, got %q", count, name)
			}
			if count == smallBatchSize/2 {
				if !errors.Is(err, fs.ErrNotExist) || info != nil {
					t.Fatalf("unexpected missing file: %v %v", info, err)
				}
			} else if err != nil || info.Name() != name {
				t.Fatalf("metadata mismatch %v %v", info, err)
			}
			count++
			if count == smallBatchSize+1 {
				if stop == "error" {
					return stopErr
				}
				if stop == "cancel" {
					cancel()
				}
			}
			return nil
		})
		cancel()
		switch stop {
		case "none":
			if err != nil || count != n {
				t.Fatalf("walk incomplete: %d %v", count, err)
			}
		case "error":
			if count != smallBatchSize+1 || !errors.Is(err, stopErr) {
				t.Fatalf("callback error lost: %d %v", count, err)
			}
		case "cancel":
			if count != smallBatchSize+1 || !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation lost: %d %v", count, err)
			}
		}
	}
}

func TestMillionDirectoryNames(t *testing.T) {
	if os.Getenv("SOVREL_MILLION") != "1" {
		t.Skip("set SOVREL_MILLION=1 to test a million directory names")
	}
	const runs = 128
	var d directoryNames
	name := func(i int) string { return fmt.Sprintf("record-%09d.json.gz", i) }
	var retained int
	for i := range runs {
		in := make([]string, nameRunSize)
		for j := range in {
			in[j] = name(j*runs + i)
		}
		r := encodeNames(in)
		retained += cap(r.tail) + len(r.head)
		d.runs = append(d.runs, r)
	}
	heap.Init(&d.runs)
	t.Logf("%d names, %d bytes in sorted name buffers", runs*nameRunSize, retained)
	if retained > 20<<20 {
		t.Fatalf("excess retained directory names: %d bytes", retained)
	}
	for i := range runs * nameRunSize {
		if got := d.next(); got != name(i) {
			t.Fatalf("entry %d, got %q", i, got)
		}
	}
	if d.next() != "" {
		t.Fatal("extra name")
	}
}
