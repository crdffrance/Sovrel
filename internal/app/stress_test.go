package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
)

// Set SOVREL_STRESS_TEST=1 for a full CLI round trip with thousands of files.
func TestThousandsOfFilesRoundTrip(t *testing.T) {
	// Keep the full-volume run opt-in for machines with limited disk space.
	directories := 32
	switch os.Getenv("SOVREL_STRESS_TEST") {
	case "10000":
		directories = 100
	case "200000":
		directories = 2000
	case "1":
	default:
		t.Skip("set SOVREL_STRESS_TEST=1 for the large file-tree test")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	if err := os.Mkdir(source, 0750); err != nil {
		t.Fatal(err)
	}
	expected := make(map[string]string)
	for d := 0; d < directories; d++ {
		folder := fmt.Sprintf("d%02d", d)
		if err := os.Mkdir(filepath.Join(source, folder), 0750); err != nil {
			t.Fatal(err)
		}
		for f := 0; f < 100; f++ {
			name := filepath.Join(folder, fmt.Sprintf("f%03d.txt", f))
			value := fmt.Sprintf("first generation %s: %08d\n", name, d*100+f)
			if err := os.WriteFile(filepath.Join(source, name), []byte(value), 0640); err != nil {
				t.Fatal(err)
			}
			expected[name] = value
		}
	}
	if err := os.Link(filepath.Join(source, "d00", "f000.txt"), filepath.Join(source, "hardlink.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("d00/f001.txt", filepath.Join(source, "shortcut.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(source, "volatile"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "volatile", "secret"), []byte("excluded"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "throwaway.tmp"), []byte("excluded"), 0600); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "secret")
	if err := os.WriteFile(secret, key, 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(secret, 0600); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(dir, "public")
	if err := vault.Keygen(filepath.Join(dir, "private"), public); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: stress\nrepository: {local_path: %q}\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\ncache_dir: %q\nbackups: []\n", filepath.Join(dir, "repo"), filepath.Join(dir, "vault"), secret, public, filepath.Join(dir, "cache"))
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(configFile, 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := Run(context.Background(), append([]string{"--config", configFile}, args...), &out, io.Discard); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}
	latestID := func() string {
		t.Helper()
		line := strings.SplitN(run("snapshots"), "\n", 2)[0]
		id := strings.SplitN(line, "\t", 2)[0]
		if len(id) != 64 {
			t.Fatalf("invalid snapshot list: %q", line)
		}
		return id
	}
	run("init")
	run("backup", "files", "--path", source, "--exclude", "volatile,**/*.tmp", "--concurrent", "8")
	firstID := latestID()
	history := DesktopHistory{ConfigPath: configFile}.WithSearchIndex()
	var cursor RestoreCursor
	seen := map[string]bool{}
	for {
		current, e := history.BrowseWindow(t.Context(), firstID, "", cursor)
		if e != nil {
			t.Fatal(e)
		}
		for _, item := range current.Entries {
			if seen[item.Path] {
				t.Fatalf("duplicate %q", item.Path)
			}
			seen[item.Path] = true
		}
		if !current.More {
			break
		}
		if current.Next == cursor {
			t.Fatal("cursor did not advance")
		}
		cursor = current.Next
	}
	all, e := history.Entries(t.Context(), firstID)
	if e != nil || len(seen) != len(all) {
		t.Fatal(e, len(seen), len(all))
	}
	for _, item := range all {
		if !seen[item.Path] {
			t.Fatal("missing", item.Path)
		}
	}
	for _, search := range []string{"not-a-real-name-x", "F049.txt", "f049.TXT"} {
		filtered, e := history.BrowseWindow(t.Context(), firstID, search, RestoreCursor{})
		want := directories
		if search == "not-a-real-name-x" {
			want = 0
		}
		if e != nil || len(filtered.Entries) != want {
			t.Fatal(e, search, len(filtered.Entries), want)
		}
	}

	firstExpected := make(map[string]string, len(expected))
	for name, value := range expected {
		firstExpected[name] = value
	}
	for i := 0; i < 20; i++ {
		name := filepath.Join("d03", fmt.Sprintf("f%03d.txt", i))
		value := fmt.Sprintf("second generation %s\n", name)
		if err := os.WriteFile(filepath.Join(source, name), []byte(value), 0640); err != nil {
			t.Fatal(err)
		}
		expected[name] = value
	}
	for i := 0; i < 5; i++ {
		name := filepath.Join("d04", fmt.Sprintf("f%03d.txt", i))
		if err := os.Remove(filepath.Join(source, name)); err != nil {
			t.Fatal(err)
		}
		delete(expected, name)
	}
	for i := 0; i < 30; i++ {
		name := filepath.Join("d05", fmt.Sprintf("new%03d.txt", i))
		value := fmt.Sprintf("new file %s\n", name)
		if err := os.WriteFile(filepath.Join(source, name), []byte(value), 0640); err != nil {
			t.Fatal(err)
		}
		expected[name] = value
	}
	run("backup", "files", "--path", source, "--concurrent", "8")
	secondID := latestID()
	if firstID == secondID {
		t.Fatal("second backup did not create a new generation")
	}
	run("verify", "--full", "--workers", "8")
	run("prune", "--dry-run")
	run("status")
	for _, generation := range []struct {
		id, dest string
		files    map[string]string
	}{
		{firstID, filepath.Join(dir, "restore-first"), firstExpected},
		{secondID, filepath.Join(dir, "restore-second"), expected},
	} {
		run("restore", generation.id, "--to", generation.dest, "--workers", "8")
		t.Logf("Checking SHA-256 for %d files in %s", len(generation.files), generation.id)
		for name, want := range generation.files {
			got, err := os.ReadFile(filepath.Join(generation.dest, "source", name))
			if err != nil || sha256.Sum256(got) != sha256.Sum256([]byte(want)) {
				t.Fatalf("%s in %s: %q, %v", name, generation.id, got, err)
			}
		}
		for _, excluded := range []string{"volatile", "throwaway.tmp"} {
			if _, err := os.Lstat(filepath.Join(generation.dest, "source", excluded)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("excluded %s appeared in %s: %v", excluded, generation.id, err)
			}
		}
		link, err := os.Readlink(filepath.Join(generation.dest, "source", "shortcut.txt"))
		if err != nil || filepath.ToSlash(link) != "d00/f001.txt" {
			t.Fatalf("symlink mismatch: %q, %v", link, err)
		}
		original, err := os.Stat(filepath.Join(generation.dest, "source", "d00", "f000.txt"))
		if err != nil {
			t.Fatal(err)
		}
		hardlink, err := os.Stat(filepath.Join(generation.dest, "source", "hardlink.txt"))
		if err != nil || !os.SameFile(original, hardlink) {
			t.Fatalf("hard link not restored: %v", err)
		}
		input, err := os.Stat(filepath.Join(source, "d00", "f000.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && original.Mode().Perm() != input.Mode().Perm() {
			t.Fatalf("file mode changed: %v", original.Mode())
		}
	}
	selected := filepath.Join(dir, "restore-selected")
	run("restore", "files", "--snapshot", secondID, "--name", generatedBackupName(source), "--path", selected, "--include", "d03/f000.txt")
	if got, err := os.ReadFile(filepath.Join(selected, "source", "d03", "f000.txt")); err != nil || string(got) != expected[filepath.Join("d03", "f000.txt")] {
		t.Fatalf("selected file mismatch: %q, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(selected, "source", "d03", "f001.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unselected file appeared: %v", err)
	}
}
