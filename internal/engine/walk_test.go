package engine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInaccessibleProtectedPathStillExcluded(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can traverse a directory without search permission")
	}
	blocked := filepath.Join(t.TempDir(), "blocked")
	kit := filepath.Join(blocked, "kit")
	if err := os.MkdirAll(kit, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(blocked, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })

	paths, err := protect([]string{kit})
	if err != nil {
		t.Fatal(err)
	}
	if !paths.contains(kit, nil) || !paths.contains(filepath.Join(kit, "private.json"), nil) {
		t.Fatal("inaccessible recovery kit was not excluded by path")
	}
}
