package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDesktopCache(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, custom := range []string{"", filepath.Join(home, "Custom profile", "cache")} {
		t.Setenv("XDG_CACHE_HOME", custom)
		dir := custom
		if dir == "" {
			dir = filepath.Join(home, ".cache")
		}
		if err := prepareDesktopCache(); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(dir)
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0700 {
			t.Fatalf("expected private cache, got %v, %v", fi, err)
		}
		if err := os.Chmod(dir, 0750); err != nil {
			t.Fatal(err)
		}
		if err := prepareDesktopCache(); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0750 {
			t.Fatalf("existing permissions changed: %v, %v", fi, err)
		}
	}
	file := filepath.Join(home, "file")
	if err := os.WriteFile(file, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"relative", file} {
		t.Setenv("XDG_CACHE_HOME", invalid)
		if err := prepareDesktopCache(); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "original" {
		t.Fatal("cache file changed")
	}
}
