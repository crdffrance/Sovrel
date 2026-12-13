//go:build darwin

package update

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTrustedDesktopPathRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	actual := filepath.Join(dir, "actual")
	if err := os.WriteFile(actual, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "desktop")
	if err := os.Symlink(actual, link); err != nil {
		t.Fatal(err)
	}
	if err := requireTrustedRootPath(link); err == nil {
		t.Fatal("root updater accepted a symbolic link as a desktop executable")
	}
}

func TestTrustedDesktopPathRejectsWritableAncestor(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	path := filepath.Join(dir, "desktop")
	if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := requireTrustedRootPath(path); err == nil {
		t.Fatal("root updater accepted a desktop executable beneath a writable directory")
	}
}

func TestRootDesktopUpdateAndRollbackRejectWritableInstallation(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root update entry points require a root test process")
	}
	dir, err := os.MkdirTemp("/private/tmp", "sovrel-updater-trust-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	targets := DesktopTargets{
		CLI:        filepath.Join(dir, "sovrel"),
		GUI:        filepath.Join(dir, "Sovrel"),
		BundleInfo: filepath.Join(dir, "Info.plist"),
	}
	for _, path := range []string{targets.CLI, targets.GUI, targets.BundleInfo} {
		if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	client := &Client{}
	if err := client.ApplyDesktopPair(context.Background(), nil, targets); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("root update reached an untrusted target: %v", err)
	}
	if _, err := RollbackDesktopPair(context.Background(), targets); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("root rollback reached an untrusted target: %v", err)
	}
}

func TestRootRollbackRejectsUntrustedPreviousBeforeExecution(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root rollback requires a root test process")
	}
	dir, err := os.MkdirTemp("/private/tmp", "sovrel-rollback-trust-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	targets := DesktopTargets{
		CLI:        filepath.Join(dir, "sovrel"),
		GUI:        filepath.Join(dir, "Sovrel"),
		BundleInfo: filepath.Join(dir, "Info.plist"),
	}
	for _, path := range []string{targets.CLI, targets.GUI, targets.BundleInfo, targets.GUI + ".previous"} {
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
	if _, err := RollbackDesktopPair(context.Background(), targets); err == nil || !strings.Contains(err.Error(), "not root-owned") {
		t.Fatalf("root rollback accepted an untrusted previous executable: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("rollback executed the untrusted previous executable: %v", err)
	}
}

func TestDesktopArchiveTempIgnoresInheritedTMPDIR(t *testing.T) {
	target := filepath.Join(t.TempDir(), "sovrel")
	t.Setenv("TMPDIR", t.TempDir())
	dir, err := desktopArchiveTempDir(target)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if filepath.Dir(dir) != filepath.Dir(target) {
		t.Fatalf("archive staged outside the CLI installation directory: %s", dir)
	}
}
