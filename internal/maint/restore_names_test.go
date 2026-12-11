package maint

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestRestorePreservesFilesWithCrossPlatformNames(t *testing.T) {
	r := setup(t)
	files := []string{
		"docs/A.txt", "docs/a.txt", "docs/café.txt", "docs/cafe\u0301.txt",
		"docs/Report:2026.txt", `docs/part\one.txt`, "docs/COM¹.txt", "docs/name. ", "docs/été 📄.txt",
		"docs/" + strings.Repeat("界", 120) + ".txt",
	}
	r.chunks(t, files...)
	entries := []model.Entry{{Path: "docs", Kind: "dir", Mode: 0700, UID: os.Getuid(), GID: os.Getgid()}}
	for _, name := range files {
		entries = append(entries, r.file(name, name))
	}
	entries = append(entries, model.Entry{Path: "docs/shortcut", Kind: "symlink", Target: "Report:2026.txt", UID: os.Getuid(), GID: os.Getgid()})
	id := r.snapshot(t, "test", "docs", 0, entries)
	dest := filepath.Join(r.dir, "portable")
	var notices []string
	err := RestoreWithProgress(t.Context(), r.s, r.v, id, "", dest, "", func(p RestoreProgress) {
		if p.Notice != "" {
			notices = append(notices, p.Notice)
		}
	})
	var partial PartialRestoreError
	if err != nil && (!errors.As(err, &partial) || partial.OmittedLinks != 1) {
		t.Fatal(err)
	}
	entriesOnDisk, err := os.ReadDir(filepath.Join(dest, "docs"))
	if err != nil {
		t.Fatal(err)
	}
	wantCount := len(files) + 1 - partial.OmittedLinks
	if len(entriesOnDisk) != wantCount {
		t.Fatalf("expected %d independent entries on disk, got %d", wantCount, len(entriesOnDisk))
	}
	seen := make(map[string]string)
	for _, entry := range entriesOnDisk {
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dest, "docs", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		seen[string(data)] = entry.Name()
	}
	for _, name := range files {
		if seen[name] == "" {
			t.Fatalf("missing content for %q: %v", name, seen)
		}
	}
	if partial.OmittedLinks == 0 {
		data, err := os.ReadFile(filepath.Join(dest, "docs", "shortcut"))
		if err != nil || string(data) != "docs/Report:2026.txt" {
			t.Fatalf("link does not refer to the restored file: %q, %v", data, err)
		}
	}
	if seen["docs/été 📄.txt"] != "été 📄.txt" {
		t.Fatal("an ordinary Unicode filename was renamed")
	}
	if runtime.GOOS == "windows" && (!strings.Contains(strings.Join(notices, "\n"), "Restoring") || strings.Contains(seen["docs/Report:2026.txt"], ":")) {
		t.Fatalf("Windows restore did not report and avoid a filename restriction: %v, %v", notices, seen)
	}
}

func TestPortableRestoreNamePolicy(t *testing.T) {
	names := []string{"docs/A/readme.txt", "docs/a/readme.txt", "docs/A/COM¹.txt", "docs/a/name. ", "docs/dir\\literal/file.txt", "docs/" + strings.Repeat("é", 170)}
	slices.Sort(names)
	windows := mapRestoreNames(names, restoreNamePolicy{windows: true, foldCase: true}, nil)
	if strings.EqualFold(windows["docs/A/readme.txt"], windows["docs/a/readme.txt"]) || windows["docs/A/COM¹.txt"] == "docs/A/COM¹.txt" || strings.Contains(windows["docs/dir\\literal/file.txt"], `\`) {
		t.Fatalf("unsafe output names: %v", windows)
	}
	unix := mapRestoreNames(names, restoreNamePolicy{}, nil)
	if unix["docs/A/readme.txt"] != "docs/A/readme.txt" || unix["docs/a/readme.txt"] != "docs/a/readme.txt" || unix["docs/dir\\literal/file.txt"] != "docs/dir\\literal/file.txt" {
		t.Fatalf("case-sensitive names should be preserved: %v", unix)
	}
}
