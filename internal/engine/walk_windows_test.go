package engine

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func createTestJunction(t *testing.T, name, target string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		`$ErrorActionPreference='Stop'; New-Item -ItemType Junction -Path $env:SOVREL_TEST_JUNCTION -Target $env:SOVREL_TEST_JUNCTION_TARGET | Out-Null`)
	command.Env = append(os.Environ(), "SOVREL_TEST_JUNCTION="+name, "SOVREL_TEST_JUNCTION_TARGET="+target)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create junction: %v\n%s", err, output)
	}
	t.Cleanup(func() {
		if err := os.Remove(name); err != nil {
			t.Errorf("remove test junction: %v", err)
		}
	})
}

func TestWindowsBackupDirectoryJunctions(t *testing.T) {
	f := setup(t)
	outside := t.TempDir()
	write(t, filepath.Join(outside, "outside.txt"), []byte("not in the selected source"))
	write(t, filepath.Join(f.source, "music", "Ma musique", "track.txt"), []byte("a regular folder with the same name"))
	createTestJunction(t, filepath.Join(f.source, "Ma musique"), outside)
	createTestJunction(t, filepath.Join(f.source, "loop"), f.source)

	var preview bytes.Buffer
	if err := Preview(t.Context(), f.opt, f.job, &preview); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{"exclude\troot/Ma musique\t", "exclude\troot/loop\t", "include\troot/music/Ma musique/track.txt"} {
		if !strings.Contains(preview.String(), entry) {
			t.Fatalf("expected %q in preview:\n%s", entry, preview.String())
		}
	}
	if files, _, err := Estimate(t.Context(), f.opt, f.job); err != nil || files != 1 {
		t.Fatalf("expected to estimate only the regular file, got %d: %v", files, err)
	}
	var warnings []string
	f.opt.Warning = func(message string) { warnings = append(warnings, message) }
	point, stats := f.backup(t)
	wantRegular := "root/music/Ma musique/track.txt"
	if stats.Files != 1 || !slices.ContainsFunc(point.Entries, func(e model.Entry) bool { return e.Path == wantRegular }) {
		t.Fatalf("regular file did not make it into the backup: %+v", point.Entries)
	}
	for _, entry := range point.Entries {
		if entry.Path == "root/Ma musique" || entry.Path == "root/loop" || strings.HasSuffix(entry.Path, "/outside.txt") {
			t.Fatalf("backup included a junction or followed its target: %s", entry.Path)
		}
	}
	if len(warnings) != 2 || !strings.Contains(strings.Join(warnings, "\n"), windowsDirectoryJunction) {
		t.Fatalf("expected two junction exclusion messages: %v", warnings)
	}
}
