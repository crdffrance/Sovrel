//go:build !windows

package update

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func desktopTestExecutable(t *testing.T, path, version string, gui bool) {
	t.Helper()
	response := "sovrel " + version
	if gui {
		response = version
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' '"+response+"'\n"), 0755); err != nil {
		t.Fatal(err)
	}
}

func TestDesktopPairUpdateRollbackAndFailedHealthCheck(t *testing.T) {
	dir := t.TempDir()
	targets := DesktopTargets{CLI: filepath.Join(dir, "sovrel"), GUI: filepath.Join(dir, "sovrel-gui")}
	desktopTestExecutable(t, targets.CLI, "v0.1.24", false)
	desktopTestExecutable(t, targets.GUI, "v0.1.24", true)
	stage := func(version string) DesktopTargets {
		staged := DesktopTargets{CLI: filepath.Join(dir, "next-cli"), GUI: filepath.Join(dir, "next-gui")}
		desktopTestExecutable(t, staged.CLI, version, false)
		desktopTestExecutable(t, staged.GUI, version, true)
		return staged
	}
	if err := replaceDesktopPair(t.Context(), targets, stage("v0.1.25"), "v0.1.25"); err != nil {
		t.Fatal(err)
	}
	if err := checkDesktopPair(t.Context(), targets, "v0.1.25"); err != nil {
		t.Fatal(err)
	}
	version, err := RollbackDesktopPair(t.Context(), targets)
	if err != nil || version != "v0.1.24" {
		t.Fatalf("rollback: %q, %v", version, err)
	}
	if err := checkDesktopPair(t.Context(), targets, "v0.1.24"); err != nil {
		t.Fatal(err)
	}
	if err := checkDesktopPair(t.Context(), DesktopTargets{CLI: targets.CLI + ".previous", GUI: targets.GUI + ".previous"}, "v0.1.25"); err != nil {
		t.Fatalf("rollback did not retain the newer pair: %v", err)
	}
	bad := stage("v0.1.26")
	if err := replaceDesktopPair(context.Background(), targets, bad, "v0.1.27"); err == nil {
		t.Fatal("mismatched desktop pair was accepted")
	}
	if err := checkDesktopPair(t.Context(), targets, "v0.1.24"); err != nil {
		t.Fatalf("failed update did not restore both binaries: %v", err)
	}
	broken := stage("v0.1.28")
	if err := os.Remove(broken.GUI); err != nil {
		t.Fatal(err)
	}
	if err := replaceDesktopPair(t.Context(), targets, broken, "v0.1.28"); err == nil || !strings.Contains(err.Error(), "replace") {
		t.Fatalf("expected a failed second swap, got %v", err)
	}
	if err := checkDesktopPair(t.Context(), targets, "v0.1.24"); err != nil {
		t.Fatalf("partial swap did not restore the CLI: %v", err)
	}
}
