//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPublishLinkMovesOldBundleWithoutFollowingContents(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(root, "protected")
	present := filepath.Join(root, "Applications")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(present, 0775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(present, 0775); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(present, "Sovrel.app")
	if err := os.Mkdir(old, 0755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(old, "planted")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(stage, "Sovrel.app")
	if err := os.Mkdir(target, 0755); err != nil {
		t.Fatal(err)
	}
	if err := publishLink(stage, old, target); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(old); err != nil || got != target {
		t.Fatalf("presentation link: %q, %v", got, err)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "keep" {
		t.Fatalf("followed old bundle contents: %q, %v", got, err)
	}
	entries, err := os.ReadDir(stage)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".sovrel-publish-") {
			if _, err := os.Lstat(filepath.Join(stage, entry.Name(), "legacy", "planted")); err == nil {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("old bundle was not retained under the protected directory")
	}
}

func TestPublishLinkReplacesOldPresentationSymlink(t *testing.T) {
	previous := unix.Umask(0077)
	defer unix.Umask(previous)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(root, "protected")
	present := filepath.Join(root, "Applications")
	for _, path := range []string{stage, present} {
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	destination := filepath.Join(present, "Sovrel.app")
	if err := os.Symlink("/obsolete", destination); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(stage, "Sovrel.app")
	if err := publishLink(stage, destination, target); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(destination); err != nil || got != target {
		t.Fatalf("presentation link: %q, %v", got, err)
	}
	info, err := os.Lstat(destination)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0055 != 0055 {
		t.Fatalf("desktop account cannot traverse presentation link: %v", info.Mode())
	}
	if current := unix.Umask(0077); current != 0077 {
		t.Fatalf("publisher did not restore the installer's private umask: %04o", current)
	}
}

func TestPresentationDirectoriesWithPrivateUmask(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	previous := unix.Umask(0077)
	defer unix.Umask(previous)
	for _, name := range []string{"bin", "sbin"} {
		if err := ensureDirectory(root, name); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0755 {
			t.Errorf("%s has mode %o, want 0755", name, info.Mode().Perm())
		}
		if mask := unix.Umask(0077); mask != 0077 {
			t.Fatalf("umask changed to %o", mask)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "existing"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := ensureDirectory(root, "existing"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, "existing"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0700 {
		t.Fatal("changed an existing directory")
	}
}
