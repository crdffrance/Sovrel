//go:build windows

package update

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func buildDesktopFixture(t *testing.T, dir, version string) string {
	t.Helper()
	source := filepath.Join(dir, "fixture-"+version+".go")
	code := fmt.Sprintf(`package main
import ("fmt"; "io"; "os")
func main() {
	switch os.Args[1] {
	case "version":
		fmt.Println("sovrel %s")
	case "--version":
		fmt.Println("%s")
	case "hold":
		fmt.Println("ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
	default:
		os.Exit(2)
	}
}
`, version, version)
	if err := os.WriteFile(source, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "fixture-"+version+".exe")
	if output, err := exec.Command("go", "build", "-o", binary, source).CombinedOutput(); err != nil {
		t.Fatalf("build desktop fixture: %s: %v", output, err)
	}
	return binary
}

func copyDesktopFixture(t *testing.T, binary, target string) {
	t.Helper()
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, data, 0755); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsDesktopPairUpdateRollback(t *testing.T) {
	dir := t.TempDir()
	old := buildDesktopFixture(t, dir, "v0.1.24")
	next := buildDesktopFixture(t, dir, "v0.1.25")
	targets := DesktopTargets{CLI: filepath.Join(dir, "sovrel.exe"), GUI: filepath.Join(dir, "Sovrel-GUI.exe")}
	copyDesktopFixture(t, old, targets.CLI)
	copyDesktopFixture(t, old, targets.GUI)

	// Keep the installed executable mapped even after version checks exit.
	running := exec.CommandContext(t.Context(), targets.CLI, "hold")
	stdin, err := running.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := running.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		if err := running.Wait(); err != nil {
			t.Error(err)
		}
	}()
	ready := make([]byte, len("ready\n"))
	if _, err := io.ReadFull(stdout, ready); err != nil || string(ready) != "ready\n" {
		t.Fatalf("wait for the running CLI: %q, %v", ready, err)
	}

	staged := DesktopTargets{CLI: filepath.Join(dir, "next-cli.exe"), GUI: filepath.Join(dir, "next-gui.exe")}
	copyDesktopFixture(t, next, staged.CLI)
	copyDesktopFixture(t, next, staged.GUI)
	if err := replaceDesktopPair(t.Context(), targets, DesktopTargets{CLI: staged.CLI, GUI: staged.GUI + ".missing"}, "v0.1.25"); err == nil {
		t.Fatal("expected second replacement to fail")
	}
	if err := checkDesktopPair(t.Context(), targets, "v0.1.24"); err != nil {
		t.Fatalf("partial replacement did not restore the installed pair: %v", err)
	}
	copyDesktopFixture(t, next, staged.CLI)
	if err := replaceDesktopPair(t.Context(), targets, staged, "v0.1.25"); err != nil {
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
}
