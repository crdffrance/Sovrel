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

func TestRestoreSingleFileKeepsBothAtNameLimit(t *testing.T) {
	r := setup(t)
	r.chunks(t, "earlier")
	id := r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("report", "earlier")})
	dir := t.TempDir()
	dest := filepath.Join(dir, strings.Repeat("x", 251)+".txt")
	if err := os.WriteFile(dest, []byte("today"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{" (restored 1).txt", " (restored 2).txt"} {
		out, err := RestoreSingleFile(t.Context(), r.s, r.v, id, "report", dest, "", true, nil, 2)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(out, suffix) || len(filepath.Base(out)) != 255 {
			t.Fatalf("restored path %q", out)
		}
		if body, err := os.ReadFile(out); err != nil || string(body) != "earlier" {
			t.Fatal("incorrect restored copy", err)
		}
	}
	if body, err := os.ReadFile(dest); err != nil || string(body) != "today" {
		t.Fatal("existing destination changed", err)
	}
}

func TestRestoreNumberedCopyNames(t *testing.T) {
	unix := restoreNamePolicy{}
	win := restoreNamePolicy{windows: true}
	suffix := " (restored 9)"
	for _, tc := range []struct {
		p           restoreNamePolicy
		input, want string
	}{
		{unix, ".env", ".env" + suffix},
		{unix, "sample.tar.gz", "sample.tar" + suffix + ".gz"},
		{unix, strings.Repeat("界", 83) + ".pdf", strings.Repeat("界", (255-len(suffix)-4)/3) + suffix + ".pdf"},
		{win, strings.Repeat("📄", 125) + ".pdf", strings.Repeat("📄", (255-len(suffix)-4)/2) + suffix + ".pdf"},
		{unix, "note." + strings.Repeat("x", 249), "note." + strings.Repeat("x", 255-5-len(suffix)) + suffix},
	} {
		if got := tc.p.numberedCopy(tc.input, 9); got != tc.want {
			t.Fatalf("numbered copy %q want %q", got, tc.want)
		}
	}
}

func TestPartialRestoreReportsBothOmissions(t *testing.T) {
	msg := (PartialRestoreError{OmittedLinks: 2, OmittedMetadata: 3}).Error()
	if !strings.Contains(msg, "Symbolic links omitted: 2") || !strings.Contains(msg, "Extended metadata omitted for 3 entries") {
		t.Fatalf("incomplete restore summary: %s", msg)
	}
}
