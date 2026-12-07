package update

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func fakeExecutable(t *testing.T, path, version string) {
	t.Helper()
	content := []byte("#!/bin/sh\nprintf 'sovrel " + version + "\\n'\n")
	if err := os.WriteFile(path, content, 0700); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateLockRejectsConcurrentWriter(t *testing.T) {
	target := filepath.Join(t.TempDir(), "sovrel")
	first, err := lockUpdate(target)
	if err != nil {
		t.Fatal(err)
	}
	defer unlockUpdate(first)
	if second, err := lockUpdate(target); err == nil {
		unlockUpdate(second)
		t.Fatal("concurrent update acquired the lock")
	}
}

func TestAtomicUpdateKeepsRollbackAndRestoresFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sovrel")
	staged := filepath.Join(dir, "staged")
	fakeExecutable(t, target, "v0.1.1")
	fakeExecutable(t, staged, "v0.1.2")
	if err := replaceWithBackup(context.Background(), target, staged, "v0.1.2"); err != nil {
		t.Fatal(err)
	}
	if current, err := executableVersion(context.Background(), target); err != nil || current != "v0.1.2" {
		t.Fatalf("current: %s, %v", current, err)
	}
	if old, err := executableVersion(context.Background(), target+".previous"); err != nil || old != "v0.1.1" {
		t.Fatalf("previous: %s, %v", old, err)
	}
	version, err := Rollback(context.Background(), target)
	if err != nil || version != "v0.1.1" {
		t.Fatalf("rollback: %s, %v", version, err)
	}
	if current, err := executableVersion(context.Background(), target); err != nil || current != "v0.1.1" {
		t.Fatalf("restored: %s, %v", current, err)
	}
	fakeExecutable(t, staged, "v0.1.0")
	if err := replaceWithBackup(context.Background(), target, staged, "v0.1.2"); err == nil {
		t.Fatal("wrong version was accepted")
	}
	if current, err := executableVersion(context.Background(), target); err != nil || current != "v0.1.1" {
		t.Fatalf("failed update changed executable: %s, %v", current, err)
	}
}

func TestArchiveExtractionSelectsOnlyExpectedRegularBinary(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "archive.tar.gz")
	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	packageName := "sovrel-v0.1.2-linux-arm64"
	content := []byte("#!/bin/sh\nprintf 'sovrel v0.1.2\\n'\n")
	if err := tw.WriteHeader(&tar.Header{Name: packageName + "/sovrel", Mode: 0755, Typeflag: tar.TypeReg, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	staged, err := extractBinary(archive, filepath.Join(dir, "installed"), packageName)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(staged)
	if version, err := executableVersion(context.Background(), staged); err != nil || version != "v0.1.2" {
		t.Fatalf("extracted: %s, %v", version, err)
	}
	if _, err := extractBinary(archive, filepath.Join(dir, "installed"), "wrong-package"); err == nil {
		t.Fatal("accepted archive without expected executable")
	}
	if err := os.Remove(staged); err != nil {
		t.Fatal(err)
	}
	duplicate := filepath.Join(dir, "duplicate.tar.gz")
	file, err = os.Create(duplicate)
	if err != nil {
		t.Fatal(err)
	}
	gz = gzip.NewWriter(file)
	tw = tar.NewWriter(gz)
	for range 2 {
		if err := tw.WriteHeader(&tar.Header{Name: packageName + "/sovrel", Mode: 0755, Typeflag: tar.TypeReg, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := extractBinary(duplicate, filepath.Join(dir, "installed"), packageName); err == nil {
		t.Fatal("accepted duplicate executable")
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".sovrel-update-*"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("failed extraction left staged files: %v, %v", leftovers, err)
	}
}
