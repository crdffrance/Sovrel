package maint

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRestoreDestinationRejectsLinkedAncestor(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	linked := filepath.Join(base, "linked")
	if err := os.Symlink(outside, linked); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}
	root, err := openRestoreRoot(filepath.Join(linked, "new", "restore"))
	if root != nil {
		root.Close()
	}
	if err == nil {
		t.Fatal("restore accepted a linked destination ancestor")
	}
	if _, err := os.Lstat(filepath.Join(outside, "new")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restore created a directory outside the requested path: %v", err)
	}
}

func TestRestoreDestinationCreatesNestedDirectory(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "new", "restore")
	root, err := openRestoreRoot(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("restored.txt", []byte("safe"), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "restored.txt"))
	if err != nil || string(data) != "safe" {
		t.Fatalf("restore root did not target the new directory: %q, %v", data, err)
	}
}

func TestRestoreDestinationAcceptsMacSystemTempAlias(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS system aliases only")
	}
	dest := filepath.Join(t.TempDir(), "restore")
	if !strings.HasPrefix(dest, "/private/tmp/") {
		t.Skip("test temporary directory is outside /private/tmp")
	}
	alias := strings.TrimPrefix(dest, "/private")
	root, err := openRestoreRoot(alias)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("system alias did not lead to the requested directory: %v", err)
	}
}
