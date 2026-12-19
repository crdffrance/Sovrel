package update

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMacDesktopBundleVersionFollowsUpdateAndRollback(t *testing.T) {
	dir := t.TempDir()
	targets := DesktopTargets{
		CLI:        filepath.Join(dir, "sovrel"),
		GUI:        filepath.Join(dir, "Sovrel-GUI"),
		BundleInfo: filepath.Join(dir, "Info.plist"),
	}
	staged := DesktopTargets{CLI: filepath.Join(dir, "next-cli"), GUI: filepath.Join(dir, "next-gui")}
	stage := func(version string) {
		desktopTestExecutable(t, staged.CLI, version, false)
		desktopTestExecutable(t, staged.GUI, version, true)
	}
	desktopTestExecutable(t, targets.CLI, "v0.1.29", false)
	desktopTestExecutable(t, targets.GUI, "v0.1.29", true)
	// Older tar installations can lack both version keys.
	initial := []byte(`<?xml version="1.0"?><plist version="1.0"><dict>
		<key>CFBundleIdentifier</key><string>fr.crdf.sovrel</string>
	</dict></plist>`)
	if err := os.WriteFile(targets.BundleInfo, initial, 0644); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("/usr/bin/plutil", "-convert", "binary1", "--", targets.BundleInfo).CombinedOutput(); err != nil {
		t.Fatalf("prepare a binary property list: %s: %v", output, err)
	}
	readKey := func(key string) string {
		t.Helper()
		output, err := exec.Command("/usr/bin/plutil", "-extract", key, "raw", "--", targets.BundleInfo).CombinedOutput()
		if err != nil {
			t.Fatalf("read %s: %s: %v", key, output, err)
		}
		return strings.TrimSpace(string(output))
	}
	checkVersion := func(want string) {
		t.Helper()
		for _, key := range []string{"CFBundleShortVersionString", "CFBundleVersion"} {
			if got := readKey(key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
	}
	if err := checkInstalledPair(t.Context(), targets, "v0.1.29"); err == nil {
		t.Fatal("missing Finder version accepted")
	}
	stage("v0.1.31")
	if err := replaceDesktopPair(t.Context(), targets, staged, "v0.1.31"); err != nil {
		t.Fatal(err)
	}
	checkVersion("0.1.31")
	stage("v0.1.31")
	if err := replaceDesktopPair(t.Context(), targets, staged, "v0.1.32"); err == nil {
		t.Fatal("expected the executable version check to fail")
	}
	checkVersion("0.1.31")

	// Prepare the actual previous pair after testing a failed update.
	stage("v0.1.32")
	if err := replaceDesktopPair(t.Context(), targets, staged, "v0.1.32"); err != nil {
		t.Fatal(err)
	}
	checkVersion("0.1.32")
	if version, err := RollbackDesktopPair(t.Context(), targets); err != nil || version != "v0.1.31" {
		t.Fatalf("rollback: %q, %v", version, err)
	}
	checkVersion("0.1.31")
	if got := readKey("CFBundleIdentifier"); got != "fr.crdf.sovrel" {
		t.Fatalf("application identifier changed: %q", got)
	}
}
