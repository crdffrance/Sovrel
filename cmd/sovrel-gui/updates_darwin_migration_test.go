//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstallerMigrationOnlyForLegacyAppWithoutProtectedCLI(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, "Applications", "Sovrel.app", "Contents", "MacOS", "Sovrel")
	protected := filepath.Join(root, "Sovrel-System", "bin", "sovrel")
	if !installerMigrationForPaths(legacy, legacy, protected) {
		t.Fatal("legacy app without protected CLI should offer the package migration")
	}
	if installerMigrationForPaths(filepath.Join(root, "test-binary"), legacy, protected) {
		t.Fatal("an unrelated executable was treated as the legacy app")
	}
	if err := os.MkdirAll(filepath.Dir(protected), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(protected, []byte("installed"), 0700); err != nil {
		t.Fatal(err)
	}
	if installerMigrationForPaths(legacy, legacy, protected) {
		t.Fatal("the protected installation should use the normal updater")
	}
}
