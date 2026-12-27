package engine

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func createTestJunction(t *testing.T, name, target string) {
	t.Helper()
	// mklink creates a real junction without waiting for a PowerShell
	// profile or first launch. Expand the two test paths after cmd parses
	// the fixed command, including when TEMP contains spaces or '&'.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "cmd.exe")
	command.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /v:on /c mklink /J "!SOVREL_TEST_JUNCTION!" "!SOVREL_TEST_JUNCTION_TARGET!"`}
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

func TestWindowsDirectoryTimestampFromHandle(t *testing.T) {
	base := t.TempDir()
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("child", 0700); err != nil {
		t.Fatal(err)
	}
	original, err := root.Lstat("child")
	if err != nil {
		t.Fatal(err)
	}
	lookup := sourceInfo(root, "child", fs.FileInfoToDirEntry(original))
	want := original.ModTime().Add(-3 * time.Millisecond)
	if err := root.Chtimes("child", want, want); err != nil {
		t.Fatal(err)
	}
	info, err := lookup()
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(want) {
		t.Fatalf("got %v, want %v", info.ModTime(), want)
	}
	if err := root.Remove("child"); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("child", []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := lookup(); !errors.Is(err, errSourceChanged) {
		t.Fatalf("directory replaced by file: %v", err)
	}
}
