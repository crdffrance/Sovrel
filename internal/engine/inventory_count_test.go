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
