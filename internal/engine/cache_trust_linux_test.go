//go:build linux

package engine

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRootCacheRefusesLegacyOwnedRepoDirectory(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to exercise the privileged cache guard")
	}
	parent := filepath.Join(t.TempDir(), "cache")
	dir := filepath.Join(parent, "repo-legacy")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, 1000, 1000); err != nil {
		t.Skipf("cannot create legacy-owned cache directory: %v", err)
	}
	t.Cleanup(func() { _ = os.Chown(dir, 0, 0) })
	index := filepath.Join(dir, "index.db")
	if err := prepareCacheIndex(dir, index); err == nil {
		t.Fatal("root backup accepted a cache directory owned by the legacy service user")
	}
	if _, err := os.Lstat(index); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("index should not be opened or created: %v", err)
	}
}

func TestRootCacheRefusesLegacySymlinkedIndex(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to exercise the privileged cache guard")
	}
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
	if err := prepareCacheIndex(dir, index); err == nil {
		t.Fatal("root backup accepted a symlinked legacy cache index")
	}
	data, err := os.ReadFile(victim)
	if err != nil || string(data) != "unchanged" {
		t.Fatalf("victim changed: %q, %v", data, err)
	}
}
