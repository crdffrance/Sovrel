//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestElevatedMacActionRejectsUserWritableExecutable(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sovrel")
	if err := os.WriteFile(file, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := trustedMacInstalledPath(file, false); os.Geteuid() != 0 && err == nil {
		t.Fatal("accepted an executable controlled by the desktop account")
	}
	if err := os.Chmod(file, 0777); err != nil {
		t.Fatal(err)
	}
	if err := trustedMacInstalledPath(file, false); err == nil {
		t.Fatal("accepted a writable executable for an administrator action")
	}
}
