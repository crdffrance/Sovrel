//go:build linux || darwin

package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestDirectoryCountBoundaries(t *testing.T) {
	src, other := t.TempDir(), t.TempDir()
	job := model.Job{Name: "tree", Roots: []model.Root{{Path: src, Name: "root", Exclude: []string{"skip", "**/*.tmp"}}}}
	opt := model.Options{CacheDir: filepath.Join(src, "cache"), ExcludePaths: []string{filepath.Join(src, "private"), filepath.Join(src, "reserved")}}
	for _, name := range []string{"cache/data", "private/a", "reserved", "skip/b", "deep/test.tmp", "deep/file", "zero", "à"} {
		write(t, filepath.Join(src, name), nil)
	}
	write(t, filepath.Join(other, "outside"), nil)
	if err := os.Symlink(other, filepath.Join(src, "alias")); err != nil {
		t.Fatal(err)
	}
	for i := range 1030 {
		write(t, filepath.Join(src, fmt.Sprintf("tiny-%04d", i)), nil)
	}
	if n, ok, err := EstimateFileCount(t.Context(), opt, job); err != nil || !ok || n != 1033 {
		t.Fatal(n, ok, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := EstimateFileCount(ctx, opt, job); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	job.Roots = append(job.Roots, model.Root{Path: filepath.Join(src, "missing"), Name: "lost"})
	if n, ok, err := EstimateFileCount(t.Context(), opt, job); err == nil || ok || n != 0 {
		t.Fatal("published partial count", n, ok, err)
	}
	for _, r := range []model.Root{
		{Cautious: true}, {Include: []string{"deep/file"}}, {Marker: "ready"}, {OriginalPath: src},
		{CheckSource: func(string, os.FileInfo) bool { t.Fatal("unexpected delegated walk"); return false }},
	} {
		job.Roots = []model.Root{r}
		if n, ok, err := EstimateFileCount(t.Context(), opt, job); err != nil || ok || n != 0 {
			t.Fatal(n, ok, err)
		}
	}
}

func TestDirectoryCountDoesNotAuthorizeContent(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.source, "ok"), []byte("only"))
	if err := os.Link(f.opt.ExcludePaths[0], filepath.Join(f.source, "alias")); err != nil {
		t.Fatal(err)
	}
	n, ok, err := EstimateFileCount(t.Context(), f.opt, f.job)
	if err != nil || !ok || n != 2 {
		t.Fatal(n, ok, err)
	}
	_, st := f.backup(t)
	if st.Files != 1 || st.ReadBytes != 4 {
		t.Fatal(st)
	}
}

// Compare the inexpensive progress estimate with the independent stat-based
// walk on an unchanged tree. Put directories and files in the same listing,
// span the 512-entry read boundary and leave a partial final directory.
func TestDirectoryCountStableTree(t *testing.T) {
	n := 3073
	if os.Getenv("SOVREL_MILLION") == "1" {
		n = 1000000
	}
	src := t.TempDir()
	opt := model.Options{CacheDir: t.TempDir(), Workers: 1}
	const width = 1025
	var dir string
	for i := 0; i < n; i++ {
		if i%width == 0 {
			dir = filepath.Join(src, fmt.Sprintf("d-%04d", i/width))
			write(t, filepath.Join(dir, "skip", "excluded"), nil)
			write(t, filepath.Join(dir, "temporary.tmp"), nil)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("item-%07d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	job := model.Job{Name: "tree", Roots: []model.Root{{Path: src, Name: "root", Exclude: []string{"**/skip", "**/*.tmp"}}}}
	quick, ok, err := EstimateFileCount(t.Context(), opt, job)
	if err != nil || !ok || quick != int64(n) {
		t.Fatalf("quick inventory got %d files, supported=%t, want %d: %v", quick, ok, n, err)
	}
	full, size, omitted, err := EstimateSelection(t.Context(), opt, job)
	if err != nil || full != quick || size != 0 || omitted != 0 {
		t.Fatalf("full inventory got %d files, %d bytes, %d omissions, want %d files: %v", full, size, omitted, quick, err)
	}
	t.Logf("matching inventory counts for %d files", full)
}
