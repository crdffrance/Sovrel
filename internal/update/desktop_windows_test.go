//go:build windows

package update

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func buildDesktopFixture(t *testing.T, dir, version string) string {
	t.Helper()
	source := filepath.Join(dir, "fixture-"+version+".go")
	code := fmt.Sprintf("package main\nimport (\"fmt\";\"os\")\nfunc main(){ if len(os.Args)>1 && os.Args[1]==\"version\" {fmt.Println(\"sovrel %s\"); return}; if len(os.Args)>1 && os.Args[1]==\"--version\" {fmt.Println(\"%s\"); return}; os.Exit(2) }\n", version, version)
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
	staged := DesktopTargets{CLI: filepath.Join(dir, "next-cli.exe"), GUI: filepath.Join(dir, "next-gui.exe")}
	copyDesktopFixture(t, next, staged.CLI)
	copyDesktopFixture(t, next, staged.GUI)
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
