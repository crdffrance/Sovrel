//go:build linux

package update

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRootLinuxRollbackRejectsUntrustedPreviousBeforeExecution(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root rollback requires a root test process")
	}
	dir, err := os.MkdirTemp("/tmp", "sovrel-rollback-trust-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	targets := DesktopTargets{CLI: filepath.Join(dir, "sovrel"), GUI: filepath.Join(dir, "sovrel-gui")}
	for _, path := range []string{targets.CLI, targets.GUI, targets.GUI + ".previous"} {
		if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(dir, "executed")
	previous := targets.CLI + ".previous"
	if err := os.WriteFile(previous, []byte("#!/bin/sh\n/usr/bin/touch "+marker+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(previous, 65534, -1); err != nil {
		t.Fatal(err)
	}
	if _, err := RollbackDesktopPair(context.Background(), targets); err == nil || !strings.Contains(err.Error(), "root-owned") {
		t.Fatalf("root rollback accepted an untrusted previous executable: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("rollback executed the untrusted previous executable: %v", err)
	}
}

func TestRootLinuxDesktopRejectsWritableAncestor(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root path guard requires a root test process")
	}
	dir, err := os.MkdirTemp("/tmp", "sovrel-writable-desktop-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sovrel")
	if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := requireTrustedDesktopTargets(DesktopTargets{CLI: path}); err == nil {
		t.Fatal("root updater accepted a writable executable ancestor")
	}
}
