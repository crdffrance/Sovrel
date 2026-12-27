package maint

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sovrel.local/sovrel/internal/model"
	"testing"
)

func TestRestorePatternSelection(t *testing.T) {
	repo := setup(t)
	repo.chunks(t, "content")
	id := repo.snapshot(t, "pc", "docs", 0, []model.Entry{
		{Path: "src", Kind: "dir", Mode: 0700},
		repo.file("src/a.txt", "content"),
		repo.file("src/b.bin", "content"),
		{Path: "src/private", Kind: "dir", Mode: 0700},
		repo.file("src/private/a.txt", "content"),
	})
	root := filepath.Join(t.TempDir(), "target")
	var summary RestoreMetrics
	var count int
	var size int64
	preview, key, err := WithRestorePatterns(t.Context(), "**/*.txt", "**/private", func(n int, b int64) { count, size = n, b })
	if err != nil || key == "" {
		t.Fatal(err)
	}
	if err = Restore(preview, repo.s, repo.v, id, "", root); err != nil || count != 1 || size != 7 {
		t.Fatal(count, size, err)
	}
	if _, err = os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preview modified destination")
	}
	ctx, key2, err := WithRestorePatterns(t.Context(), "**/*.txt", "**/private", nil)
	if err != nil || key2 != key {
		t.Fatal(key2, err)
	}
	ctx = WithRestoreMetrics(ctx, func(m RestoreMetrics) { summary = m })
	if err = Restore(ctx, repo.s, repo.v, id, "", root); err != nil {
		t.Fatal(err)
	}
	if summary.Fetches != 1 || summary.Ordinary != 1 || summary.Total < summary.LastPublished || summary.FirstPublished == 0 {
		t.Fatal(summary)
	}
	if got, err := os.ReadFile(filepath.Join(root, "src", "a.txt")); err != nil || string(got) != "content" {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(filepath.Join(root, "src")); err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	for _, bad := range []string{"a/../b", "[", "/private", "x\\y", "{a,b}", "a\x00b", "."} {
		if _, _, err := WithRestorePatterns(t.Context(), bad, "", nil); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	empty, _, _ := WithRestorePatterns(t.Context(), "**/*.absent", "", nil)
	if Restore(empty, repo.s, repo.v, id, "", root+"none") == nil {
		t.Fatal("empty selection")
	}
	if Restore(ctx, repo.s, repo.v, id, "src", root+"other") == nil {
		t.Fatal("mixed selection")
	}
}

func TestRestorePatternResumeKey(t *testing.T) {
	repo := setup(t)
	repo.chunks(t, "content")
	id := repo.snapshot(t, "pc", "docs", 0, []model.Entry{repo.file("a.txt", "content"), repo.file("b.txt", "content")})
	dest := t.TempDir()
	ctx, key, _ := WithRestorePatterns(t.Context(), "*.txt", "", nil)
	stop, cancel := context.WithCancel(ctx)
	defer cancel()
	err := RestoreWithProgress(stop, repo.s, repo.v, id, "", dest, "", func(p RestoreProgress) {
		if p.FilesTotal > 0 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || !HasRestoreMarker(dest) {
		t.Fatal(err)
	}
	if got, err := PendingRestore(dest, repo.v, key); err != nil || got != id {
		t.Fatal(got, err)
	}
	other, otherKey, _ := WithRestorePatterns(t.Context(), "*.txt", "a.txt", nil)
	if _, err := PendingRestore(dest, repo.v, otherKey); err == nil {
		t.Fatal("wrong marker")
	}
	if Restore(other, repo.s, repo.v, id, "", dest) == nil {
		t.Fatal("changed exclusion accepted")
	}
	if err := Restore(ctx, repo.s, repo.v, id, "", dest); err != nil {
		t.Fatal(err)
	}
}
