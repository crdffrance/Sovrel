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
	// Simulate a process death after publishing only the new GUI.
	brokenGUI := stage("v0.1.26")
	if err := os.Rename(brokenGUI.GUI, targets.GUI); err != nil {
		t.Fatal(err)
	}
	if err := checkInstalledPair(t.Context(), targets, "v0.1.25"); err == nil {
		t.Fatal("mixed desktop pair reported current")
	}
	if err := replaceDesktopPair(t.Context(), targets, stage("v0.1.25"), "v0.1.25"); err != nil {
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
	if err := replaceDesktopPair(t.Context(), targets, broken, "v0.1.28"); err == nil {
		t.Fatal("accepted a desktop pair with a missing GUI executable")
	}
	if err := checkDesktopPair(t.Context(), targets, "v0.1.24"); err != nil {
		t.Fatalf("partial swap did not restore the CLI: %v", err)
	}
}

func TestDesktopRollbackRejectsLegacyUnsealedPrevious(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the root installation trust checks have separate tests")
	}
	dir := t.TempDir()
	targets := DesktopTargets{CLI: filepath.Join(dir, "sovrel"), GUI: filepath.Join(dir, "sovrel-gui")}
	for _, path := range []string{targets.CLI, targets.GUI, targets.CLI + ".previous", targets.GUI + ".previous"} {
		desktopTestExecutable(t, path, "v0.1.24", path == targets.GUI || path == targets.GUI+".previous")
	}
	if _, err := RollbackDesktopPair(t.Context(), targets); err == nil || !strings.Contains(err.Error(), "without a verified previous-version seal") {
		t.Fatalf("accepted an unsealed legacy rollback: %v", err)
	}
}

func TestDesktopRollbackRejectsChangedPreviousExecutable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the root installation trust checks have separate tests")
	}
	dir := t.TempDir()
	targets := DesktopTargets{CLI: filepath.Join(dir, "sovrel"), GUI: filepath.Join(dir, "sovrel-gui")}
	staged := DesktopTargets{CLI: filepath.Join(dir, "next-cli"), GUI: filepath.Join(dir, "next-gui")}
	for _, path := range []string{targets.CLI, targets.GUI} {
		desktopTestExecutable(t, path, "v0.1.24", path == targets.GUI)
	}
	for _, path := range []string{staged.CLI, staged.GUI} {
		desktopTestExecutable(t, path, "v0.1.25", path == staged.GUI)
	}
	if err := replaceDesktopPair(t.Context(), targets, staged, "v0.1.25"); err != nil {
		t.Fatal(err)
	}
	desktopTestExecutable(t, targets.CLI+".previous", "v0.1.26", false)
	if _, err := RollbackDesktopPair(t.Context(), targets); err == nil || !strings.Contains(err.Error(), "do not match their verified seal") {
		t.Fatalf("accepted a changed previous executable: %v", err)
	}
}

func TestDesktopBuildHealth(t *testing.T) {
	dir := t.TempDir()
	targets := DesktopTargets{CLI: filepath.Join(dir, "sovrel"), GUI: filepath.Join(dir, "sovrel-gui")}
	for _, n := range []int{40, 64} {
		id := "main-" + strings.Repeat("ab", n/2)
		desktopTestExecutable(t, targets.CLI, id, false)
		desktopTestExecutable(t, targets.GUI, id, true)
		if err := checkDesktopPair(t.Context(), targets, id); err != nil {
			t.Fatal(err)
		}
		if _, err := orderRelease(id); err == nil {
			t.Fatal("development build entered release ordering")
		}
		desktopTestExecutable(t, targets.GUI, "main-"+strings.Repeat("c", n), true)
		if err := checkDesktopPair(t.Context(), targets, id); err == nil {
			t.Fatal("accepted different builds")
		}
		for _, invalid := range []string{id[:len(id)-1], id + "0", id + "-rc", "main-" + strings.Repeat("g", n), id + "\nother"} {
			desktopTestExecutable(t, targets.CLI, invalid, false)
			desktopTestExecutable(t, targets.GUI, invalid, true)
			if err := checkDesktopPair(t.Context(), targets, invalid); err == nil {
				t.Fatalf("accepted %q", invalid)
			}
		}
	}
}

func TestDesktopRollbackToConsolePilot(t *testing.T) {
	const pilot = "0.4.0-console.92606d333243"
	dir := t.TempDir()
	makePair := func(prefix, version string) DesktopTargets {
		pair := DesktopTargets{CLI: filepath.Join(dir, prefix+"-cli"), GUI: filepath.Join(dir, prefix+"-gui")}
		desktopTestExecutable(t, pair.CLI, version, false)
		desktopTestExecutable(t, pair.GUI, version, true)
		return pair
	}
	targets := makePair("old", pilot)
	if err := replaceDesktopPair(t.Context(), targets, makePair("new", "v0.4.0"), "v0.4.0"); err != nil {
		t.Fatal(err)
	}
	if got, err := RollbackDesktopPair(t.Context(), targets); err != nil || got != pilot {
		t.Fatalf("rollback to %q: %v", got, err)
	}
	if err := checkDesktopPair(t.Context(), targets, pilot); err != nil {
		t.Fatal(err)
	}
}
