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

func TestReadOnlyMetadataRoundTrip(t *testing.T) {
	r := setup(t)
	src := t.TempDir()
	name := filepath.Join(src, "sample")
	if err := os.WriteFile(name, []byte("body"), 0600); err != nil {
		t.Fatal(err)
	}
	for f, mode := range map[string]os.FileMode{src: 0500, name: 0400} {
		if err := unix.Setxattr(f, "user.sovrel", []byte("metadata"), 0); err != nil {
			t.Skip(err)
		}
		if err := os.Chmod(f, mode); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(f, 0700)
	}
	ctx := t.Context()
	snap, _, err := engine.Backup(ctx, r.s, r.v, model.Options{ExtendedMetadata: true, StreamManifest: true, Host: "pc", CacheDir: t.TempDir()}, model.Job{Name: "docs", Roots: []model.Root{{Name: "src", Path: src}}})
	if err != nil || snap.OmittedEntries() != 0 {
		t.Fatal(err, snap.OmittedEntries())
	}
	for _, extended := range []bool{false, true} {
		dest := t.TempDir()
		dir := filepath.Join(dest, "src")
		defer os.Chmod(dir, 0700)
		restoreCtx := ctx
		if extended {
			restoreCtx = WithExtendedMetadata(ctx)
		}
		if err := Restore(restoreCtx, r.s, r.v, snap.ID, "", dest); err != nil {
			t.Fatal(err)
		}
		check := func() {
			t.Helper()
			for f, mode := range map[string]os.FileMode{dir: 0500, filepath.Join(dir, "sample"): 0400} {
				if info, err := os.Stat(f); err != nil || info.Mode().Perm() != mode {
					t.Fatalf("restore changed permissions on %s: %v %v", f, info, err)
				}
				data := make([]byte, 16)
				n, err := unix.Getxattr(f, "user.sovrel", data)
				if extended && (err != nil || string(data[:n]) != "metadata") || !extended && err == nil {
					t.Fatalf("metadata mismatch for %s (extended=%t): %v", f, extended, err)
				}
			}
		}
		check()
		// Simulate a process crash after publication and before marker removal.
		tag, err := markerTag(dest, r.v, snap.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dest, restoreMarker), []byte(tag), 0600); err != nil {
			t.Fatal(err)
		}
		if err := Restore(restoreCtx, r.s, r.v, snap.ID, "", dest); err != nil {
			t.Fatal(err)
		}
		check()
	}
}
