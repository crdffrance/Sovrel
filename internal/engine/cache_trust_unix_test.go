//go:build !windows

package engine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRootCacheIndexRejectsLegacySymlink(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache", "repo-legacy")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(dir, "index.db")
	if err := os.Symlink(victim, index); err != nil {
		t.Fatal(err)
	}
	if _, err := checkRootCacheFile(index); err == nil {
		t.Fatal("root cache check accepted a symlinked legacy index")
	}
	data, err := os.ReadFile(victim)
	if err != nil || string(data) != "unchanged" {
		t.Fatalf("victim changed: %q, %v", data, err)
	}
}

func TestRootCacheIndexRejectsHardlink(t *testing.T) {
	dir := t.TempDir()
	index := filepath.Join(dir, "index.db")
	if err := os.WriteFile(index, []byte("cache"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(index, filepath.Join(dir, "other")); err != nil {
		t.Fatal(err)
	}
	if _, err := checkRootCacheFile(index); err == nil {
		t.Fatal("root cache check accepted a hardlinked index")
	}
}
