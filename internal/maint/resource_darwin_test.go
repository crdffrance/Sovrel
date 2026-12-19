package maint

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
)

func TestMacResourceForkPreservesModificationTime(t *testing.T) {
	r := setup(t)
	src := t.TempDir()
	name := filepath.Join(src, "sample")
	if err := os.WriteFile(name, []byte("body"), 0640); err != nil {
		t.Fatal(err)
	}
	const fork = "com.apple.ResourceFork"
	if err := unix.Setxattr(name, fork, []byte("resource"), 0); err != nil {
		t.Fatal(err)
	}
	stamp := time.Unix(1700000000, 123456789)
	if err := os.Chtimes(name, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	snap, _, err := engine.Backup(ctx, r.s, r.v, model.Options{ExtendedMetadata: true, StreamManifest: true, Host: "mac", CacheDir: t.TempDir()}, model.Job{Name: "docs", Roots: []model.Root{{Name: "src", Path: src}}})
	if err != nil || snap.OmittedEntries() != 0 {
		t.Fatal(err, snap.OmittedEntries())
	}
	dest := t.TempDir()
	if err = Restore(WithExtendedMetadata(ctx), r.s, r.v, snap.ID, "", dest); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dest, "src", "sample")
	after, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("restored mtime %v, want %v", after.ModTime(), before.ModTime())
	}
	buf := make([]byte, 16)
	if n, err := unix.Getxattr(out, fork, buf); err != nil || string(buf[:n]) != "resource" {
		t.Errorf("resource fork mismatch: %v", err)
	}
}
