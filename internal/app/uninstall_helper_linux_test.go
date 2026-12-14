//go:build linux

package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRootUninstallHelperRejectsWritablePath(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root-owned fixture")
	}
	dir := t.TempDir()
	helper := filepath.Join(dir, "uninstall.sh")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := checkRootUninstallHelperPath(helper); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(helper, 0777); err != nil {
		t.Fatal(err)
	}
	if err := checkRootUninstallHelperPath(helper); err == nil {
		t.Fatal("accepted group-writable uninstall helper")
	}
	if err := os.Chmod(helper, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	if err := checkRootUninstallHelperPath(helper); err == nil {
		t.Fatal("accepted uninstall helper below a writable directory")
	}
}
