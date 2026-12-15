//go:build linux || darwin

package maint

import (
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"testing"
)

func TestExtendedMetadataRoundTrip(t *testing.T) {
	r := setup(t)
	src := t.TempDir()
	name := filepath.Join(src, "sample")
	if err := os.WriteFile(name, []byte("body"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(name, "user.sovrel", []byte("metadata"), 0); err != nil {
		t.Skip(err)
	}
	ctx := t.Context()
	snap, _, err := engine.Backup(ctx, r.s, r.v, model.Options{ExtendedMetadata: true, StreamManifest: true, Host: "pc", CacheDir: t.TempDir()}, model.Job{Name: "docs", Roots: []model.Root{{Name: "src", Path: src}}})
	if err != nil || snap.OmittedEntries() != 0 {
		t.Fatal(err, snap.OmittedEntries())
	}
	dest := t.TempDir()
	if err = Restore(WithExtendedMetadata(ctx), r.s, r.v, snap.ID, "", dest); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 16)
	n, err := unix.Getxattr(filepath.Join(dest, "src", "sample"), "user.sovrel", data)
	if err != nil || string(data[:n]) != "metadata" {
		t.Fatal("metadata mismatch", err)
	}
}

func TestReadOnlyDrillCleanup(t *testing.T) {
	r := setup(t)
	src, cache := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "sample"), []byte("body"), 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(src, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(src, 0700)
	job := model.Job{Name: "docs", Roots: []model.Root{{Name: "src", Path: src}}}
	ctx := t.Context()
	if _, _, err := engine.Backup(ctx, r.s, r.v, model.Options{StreamManifest: true, Host: "pc", CacheDir: t.TempDir()}, job); err != nil {
		t.Fatal(err)
	}
	if err := RestoreDrill(ctx, r.s, r.v, cache, "pc", []model.Job{job}, 1, nil, nil); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(cache); err != nil || len(files) != 0 {
		t.Fatal(err, files)
	}
}
