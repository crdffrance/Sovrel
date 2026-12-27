package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
)

func TestSimpleBackupAndRestorePaths(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "etc")
	second := filepath.Join(dir, "home")
	for _, source := range []string{first, second} {
		if err := os.Mkdir(source, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	specialFolder := "données [2026] # & 📁"
	specialFile := "été [1] + %.txt"
	if runtime.GOOS != "windows" {
		specialFile = "été *?[] : \\ \t\n.txt "
	}
	if err := os.Mkdir(filepath.Join(first, specialFolder), 0700); err != nil {
		t.Fatal(err)
	}
	specialPath := filepath.Join(first, specialFolder, specialFile)
	if err := os.WriteFile(specialPath, []byte("literal filename contents"), 0600); err != nil {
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
	config := fmt.Sprintf("# keep comment\nhost: test\nrepository: {local_path: %q}\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\ncache_dir: %q\nbackups: []\n", filepath.Join(dir, "repo"), filepath.Join(dir, "vault"), secret, public, filepath.Join(dir, "cache"))
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(configFile, 0600); err != nil {
		t.Fatal(err)
	}
	var out, log bytes.Buffer
	run := func(args ...string) error {
		out.Reset()
		log.Reset()
		return Run(context.Background(), append([]string{"--config", configFile}, args...), &out, &log)
	}
	if err := run("init"); err != nil {
		t.Fatal(err)
	}
	if err := run("backup", "files", "--path", first+"/"); err != nil {
		t.Fatalf("first backup: %v\n%s", err, log.String())
	}
	if err := run("backup", "files", "--path", first); err != nil {
		t.Fatalf("repeat backup: %v\n%s", err, log.String())
	}
	if err := run("backup", "files", "--path", second, "--exclude", "*.tmp"); err != nil {
		t.Fatalf("second source backup: %v\n%s", err, log.String())
	}
	c, err := readConfig(configFile)
	if err != nil || len(c.Jobs) != 2 || c.Jobs[0].Name != generatedBackupName(first) || c.Jobs[1].Name != generatedBackupName(second) || len(c.Jobs[1].Exclude) != 1 || c.Jobs[1].Exclude[0] != "*.tmp" {
		t.Fatalf("configured sources: %+v, %v", c.Jobs, err)
	}
	if err := run("backup", "files", "--all"); err != nil {
		t.Fatalf("all file backups: %v\n%s", err, log.String())
	}
	hits, err := (DesktopHistory{ConfigPath: configFile}).SearchRestoreFiles(context.Background(), specialFile, 2)
	if err != nil || len(hits) != 2 {
		t.Fatalf("search file versions: %d results, %v", len(hits), err)
	}
	for _, hit := range hits {
		if !strings.HasSuffix(hit.Path, specialFile) || hit.Snapshot.ID == "" {
			t.Fatalf("unexpected search result: %+v", hit)
		}
	}
	// Browse the authenticated archive without consulting the source tree.
	point := hits[0].Snapshot.ID
	archived := strings.TrimSuffix(hits[0].Path, "/"+specialFile)
	if err := run("restore", "browse", point); err != nil || !strings.Contains(out.String(), "dir\t") || strings.Contains(out.String(), specialFolder) {
		t.Fatalf("root listing: %v %s", err, out.String())
	}
	if err := run("restore", "browse", point, "--path", archived); err != nil || !strings.Contains(out.String(), strconv.Quote(hits[0].Path)) {
		t.Fatalf("folder listing: %v %s", err, out.String())
	}
	if err := run("restore", "browse", "latest", "--path", first, "--recursive"); err != nil || !strings.Contains(out.String(), strconv.Quote(hits[0].Path)) {
		t.Fatalf("absolute lookup: %v %s", err, out.String())
	}
	for _, opts := range [][]string{{point, "--path", hits[0].Path}, {point, "--path", "../other"}, {point, "--job", "wrong"}, {"invalid"}, {"--to", dir}} {
		if err := run(append([]string{"restore", "browse"}, opts...)...); err == nil {
			t.Fatalf("accepted %q", opts)
		}
	}
	recovered := filepath.Join(dir, "archive-copy")
	if err := run("restore", point, "--path", archived, "--to", recovered); err != nil {
		t.Fatal(err)
	}
	if b, e := os.ReadFile(filepath.Join(recovered, filepath.FromSlash(hits[0].Path))); e != nil || string(b) != "literal filename contents" {
		t.Fatalf("folder restore: %v", e)
	}
	// Match composed and decomposed accents in text searches, but a tree
	// selection must not silently switch to a different archive path.
	history := DesktopHistory{ConfigPath: configFile}.WithSearchIndex()
	win, browseErr := history.BrowseWindow(t.Context(), point, "E\u0301TE\u0301", RestoreCursor{})
	if browseErr != nil || len(win.Entries) == 0 || win.More {
		t.Fatal("filtered window", browseErr, len(win.Entries))
	}
	if _, err := history.BrowseWindow(t.Context(), point, "", RestoreCursor{Page: -1}); err == nil {
		t.Fatal("negative cursor accepted")
	}
	if _, err := history.BrowseWindow(t.Context(), point, "", RestoreCursor{Page: 999999}); err == nil {
		t.Fatal("oversized cursor accepted")
	}
	accented, e := history.SearchRestoreFiles(t.Context(), "E\u0301TE\u0301", 2)
	if e != nil || len(accented) != 2 || accented[0].Path != hits[0].Path {
		t.Fatal("Unicode search lost stored spelling", accented, e)
	}
	other := strings.ReplaceAll(hits[0].Path, "é", "e\u0301")
	if exact, e := history.FileVersions(t.Context(), hits[0].Snapshot, other); e != nil || len(exact) != 0 {
		t.Fatal("exact selection crossed spellings", exact, e)
	}
	versionEntries, err := (DesktopHistory{ConfigPath: configFile}).Entries(context.Background(), hits[0].Snapshot.ID)
	if err != nil {
		t.Fatal(err)
	}
	var notePath string
	for _, entry := range versionEntries {
		if strings.HasSuffix(entry.Path, "/note.txt") {
			notePath = entry.Path
			break
		}
	}
	if notePath == "" {
		t.Fatal("note missing from restore point")
	}
	selectedJSON, _ := json.Marshal([]string{notePath, hits[0].Path})
	multiDestination := filepath.Join(dir, "restore-multiple")
	if err := run("restore", hits[0].Snapshot.ID, "--to", multiDestination, "--paths-json", string(selectedJSON)); err != nil {
		t.Fatalf("restore selected files: %v\n%s", err, log.String())
	}
	for _, selected := range []string{notePath, hits[0].Path} {
		if _, err := os.ReadFile(filepath.Join(multiDestination, filepath.FromSlash(selected))); err != nil {
			t.Fatalf("selected file %q: %v", selected, err)
		}
	}
	if err := run("restore", hits[0].Snapshot.ID, "--to", filepath.Join(dir, "invalid-multiple"), "--paths-json", `["../outside"]`); err == nil {
		t.Fatal("accepted an unsafe multi-path selection")
	}
	if err := run("list", "files"); err != nil || !strings.Contains(out.String(), "BACKUP NAME\tPATH") || !strings.Contains(out.String(), generatedBackupName(first)+"\t"+first) {
		t.Fatalf("list files: %v, %q", err, out.String())
	}
	if err := run("backup", "list"); err != nil || !strings.Contains(out.String(), generatedBackupName(first)+"\t"+first) || !strings.Contains(out.String(), generatedBackupName(second)+"\t"+second) {
		t.Fatalf("backup list: %v, %q", err, out.String())
	}
	if err := run("restore", "list"); err != nil || !strings.Contains(out.String(), "\ttest\t"+generatedBackupName(first)+"\n") {
		t.Fatalf("restore list: %v, %q", err, out.String())
	}
	to := filepath.Join(dir, "restore")
	if err := run("restore", "--path", filepath.Join(first, "note.txt"), "--to", to); err != nil {
		t.Fatalf("restore latest absolute path: %v\n%s", err, log.String())
	}
	restored, err := os.ReadFile(filepath.Join(to, "etc", "note.txt"))
	if err != nil || string(restored) != first {
		t.Fatalf("restored file: %q, %v", restored, err)
	}
	filtered := filepath.Join(dir, "filtered")
	if err := run("restore", "files", "--latest", "--name", generatedBackupName(first), "--path", filtered, "--include-glob", "**/note.txt", "--preview"); err != nil || !strings.Contains(log.String(), "Restore preview: 1 entries") {
		t.Fatalf("preview: %v %s", err, log.String())
	}
	if _, err := os.Stat(filtered); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preview created output")
	}
	if err := run("restore", hits[0].Snapshot.ID, "--to", filtered, "--include-glob", "**/note.txt", "--debug"); err != nil || !strings.Contains(log.String(), "Restore timing:") {
		t.Fatalf("glob: %v %s", err, log.String())
	}
	if b, err := os.ReadFile(filepath.Join(filtered, "etc", "note.txt")); err != nil || string(b) != first {
		t.Fatal(err)
	}
	if err := run("restore", hits[0].Snapshot.ID, "--to", filtered+"other", "--include-glob", "**/note.txt", "--path", notePath); err == nil {
		t.Fatal("accepted conflicting selection")
	}
	toSnaper := filepath.Join(dir, "restore-snaper")
	if err := run("restore", "files", "--name", generatedBackupName(first), "--path", toSnaper, "--latest"); err != nil {
		t.Fatalf("restore files syntax: %v\n%s", err, log.String())
	}
	if restored, err := os.ReadFile(filepath.Join(toSnaper, "etc", "note.txt")); err != nil || string(restored) != first {
		t.Fatalf("restored file through files syntax: %q, %v", restored, err)
	}
	toSelected := filepath.Join(dir, "restore-selected")
	if err := run("restore", "files", "--name", generatedBackupName(first), "--path", toSelected, "--include", "note.txt", "--latest"); err != nil {
		t.Fatalf("restore selected file: %v\n%s", err, log.String())
	}
	if restored, err := os.ReadFile(filepath.Join(toSelected, "etc", "note.txt")); err != nil || string(restored) != first {
		t.Fatalf("selected file content: %q, %v", restored, err)
	}
	toSpecial := filepath.Join(dir, "restore-special")
	if runtime.GOOS != "windows" {
		toSpecial += " "
	}
	if err := run("restore", "files", "--name", generatedBackupName(first), "--path", toSpecial, "--include", specialFolder+"/"+specialFile, "--latest"); err != nil {
		t.Fatalf("restore a literal path: %v\n%s", err, log.String())
	}
	if restored, err := os.ReadFile(filepath.Join(toSpecial, "etc", specialFolder, specialFile)); err != nil || string(restored) != "literal filename contents" {
		t.Fatalf("literal filename did not round-trip: %q, %v", restored, err)
	}
	if err := run("retention", "set", "--daily", "7", "--weekly", "4", "--monthly", "12"); err != nil {
		t.Fatal(err)
	}
	if err := run("retention", "show"); err != nil || !strings.Contains(out.String(), "7 daily, 4 weekly, 12 monthly") {
		t.Fatalf("retention was not saved: %s (%v)", &out, err)
	}
	if err := run("config", "compression", "balanced"); err != nil {
		t.Fatal(err)
	}
	if err := run("backup", "files", "--path", first); err != nil {
		t.Fatal(err)
	}
	var saved struct{ Snapshot string }
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "{") {
			if err := json.Unmarshal([]byte(line), &saved); err != nil {
				t.Fatal(err)
			}
		}
	}
	if saved.Snapshot == "" {
		t.Fatal("snapshot ID missing from backup output")
	}
	if err := run("retention", "pin", saved.Snapshot); err != nil {
		t.Fatal(err)
	}
	if err := run("prune", "--dry-run"); err != nil || !strings.Contains(out.String(), "\tpinned\n") {
		t.Fatalf("pin missing from retention preview: %s (%v)", &out, err)
	}
	if err := run("retention", "unpin", saved.Snapshot); err != nil {
		t.Fatal(err)
	}
	if err := run("retention", "set", "--age-days", "60"); err != nil {
		t.Fatal(err)
	}
	if err := run("retention", "show"); err != nil || out.String() != "Retention: 60 days by default\n" {
		t.Fatalf("failed to restore retention by age: %s (%v)", &out, err)
	}
	if c, err := readConfig(configFile); err != nil || c.Compression != "balanced" || len(c.PinnedSnapshots) != 0 || c.Retention != nil {
		t.Fatalf("unexpected settings after editing: retention=%v, pins=%v, compression=%q, err=%v", c.Retention, c.PinnedSnapshots, c.Compression, err)
	}
	if err := run("delete", "files", "--path", second); err != nil {
		t.Fatal(err)
	}
	c, err = readConfig(configFile)
	if err != nil || len(c.Jobs) != 1 || c.Jobs[0].Path != first {
		t.Fatalf("removed source: %+v, %v", c.Jobs, err)
	}
	t.Run("delegated scheduled backup after policy approval", func(t *testing.T) {
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		src := filepath.Join(base, "reports")
		if err = os.Mkdir(src, 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(src, "report.csv"), []byte("verified"), 0600); err != nil {
			t.Fatal(err)
		}
		root, err := allowTree(configFile, c, base)
		if err != nil {
			t.Fatal(err)
		}
		m := managedPlan{Binding: binding(c), Plan: "default", Agent: "a", Active: localSettings(c), Roots: map[string]allowedTree{"data": root}}
		settings := m.Active
		settings.Folders = []string{"data/reports"}
		now := time.Now()
		proposal := fleet.Policy{Agent: "a", Plan: "default", Expires: now.Add(time.Hour), Revision: 1, Settings: settings}
		if err = m.stage(configFile, c, proposal, now); err != nil {
			t.Fatalf("stage %v: %v", settings, err)
		}
		if !m.promote(configFile, c, "backup", now.Add(time.Second), now.Add(time.Minute)) {
			t.Fatal("not approved")
		}
		if err = privateWrite(configFile+".console", m); err != nil {
			t.Fatal(err)
		}
		if err = run("list", "files"); err != nil || !strings.Contains(out.String(), src) {
			t.Fatalf("missing source %s %v", out.String(), err)
		}
		if err = run("backup", "--all"); err != nil || !strings.Contains(out.String(), delegatedJobName(src)) {
			t.Fatal(err, out.String())
		}
		approved := m.Binding
		m.Binding = "stale"
		if err = privateWrite(configFile+".console", m); err != nil {
			t.Fatal(err)
		}
		if e := run("backup", "--all"); e == nil || strings.Contains(out.String(), delegatedJobName(src)) {
			t.Fatal("stale policy reported complete", out.String())
		} else if _, ok := e.(PartialBackupError); !ok {
			t.Fatal(e)
		}
		m.Binding = approved
		if err = privateWrite(configFile+".console", m); err != nil {
			t.Fatal(err)
		}
		ctx := context.WithValue(t.Context(), scheduledTaskKey{}, true)
		if err = Run(ctx, []string{"--config", configFile, "backup", "--all"}, io.Discard, &log); err != nil {
			t.Fatal(err, log.String())
		}
		if err = os.Rename(src, src+"-gone"); err != nil {
			t.Fatal(err)
		}
		if err = run("restore", "browse", "latest", "--path", src); err != nil || !strings.Contains(out.String(), "report.csv") {
			t.Fatal(err, out.String())
		}
		target := filepath.Join(dir, "recovered-reports")
		if err = run("restore", "latest", "--path", src, "--to", target); err != nil {
			t.Fatal(err)
		}
		if b, e := os.ReadFile(filepath.Join(target, delegatedJobName(src), "report.csv")); e != nil || string(b) != "verified" {
			t.Fatalf("delegated restore %q %v", b, e)
		}
	})
	if err := run("delete", "files", "--name", generatedBackupName(first)); err != nil {
		t.Fatal(err)
	}
	c, err = readConfig(configFile)
	if err != nil || len(c.Jobs) != 0 {
		t.Fatalf("removed final source: %+v, %v", c.Jobs, err)
	}
	configBytes, err := os.ReadFile(configFile)
	if err != nil || !bytes.Contains(configBytes, []byte("# keep comment")) {
		t.Fatalf("comment lost: %v", err)
	}
}

func TestSimpleBackupDryRunDoesNotEditConfig(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "etc")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nbackups: []\n", filepath.Join(dir, "repo"), filepath.Join(dir, "cache"))
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"--config", configFile, "backup", "files", "--path", source, "--dry-run"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(configFile)
	if err != nil || string(after) != config {
		t.Fatalf("dry run changed configuration: %v", err)
	}
}

func TestConfigureFileBackupWithoutRepositoryAccess(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "photos")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nbackups: []\n", filepath.Join(dir, "repo"), filepath.Join(dir, "cache"))
	if err := writePrivateFixture(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--config", configFile, "backup", "files", "-p", source, "-n", "photos", "--exclude", "*.tmp,cache", "--configure"}
	if err := Run(context.Background(), args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(configFile)
	if err != nil || len(c.Jobs) != 1 || c.Jobs[0].Name != "photos" || c.Jobs[0].Path != source || len(c.Jobs[0].Exclude) != 2 {
		t.Fatalf("configured backup: %+v, %v", c.Jobs, err)
	}
	before, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(configFile)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("repeat configure changed YAML: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cache")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configure contacted repository or made cache: %v", err)
	}
}

func TestExistingFileJobAndAbsoluteRestorePath(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "etc")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nbackups:\n  - name: documents\n    roots:\n      - name: system\n        path: %q\n", filepath.Join(dir, "repo"), filepath.Join(dir, "cache"), source+"/")
	if err := writePrivateFixture(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(configFile)
	if err != nil {
		t.Fatal(err)
	}
	jobs, updated, err := prepareBackupPaths(context.Background(), configFile, c, []string{source + "/"}, "system-backup", false, 4, "", "", io.Discard, io.Discard)
	if err != nil || len(jobs) != 1 || jobs[0] != "system-backup" || len(updated.Jobs) != 1 || len(updated.Jobs[0].Roots) != 1 {
		t.Fatalf("existing source should be migrated: %q, %+v, %v", jobs, updated.Jobs, err)
	}
	selection, matchedJob, err := resolveRestorePath(updated, filepath.Join(source, "hosts"), "")
	if err != nil || selection != "system/hosts" || matchedJob != "system-backup" {
		t.Fatalf("absolute selection: %q, %q, %v", selection, matchedJob, err)
	}
}

func TestConciseConfigAndLegacyMigration(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "root")
	second := filepath.Join(dir, "etc")
	for _, source := range []string{first, second} {
		if err := os.Mkdir(source, 0700); err != nil {
			t.Fatal(err)
		}
	}
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("# keep this note\nhost: test\nrepository: {local_path: %q}\ncache_dir: %q\nbackups:\n  - name: documents\n    retention_days: 45\n    roots:\n      - name: root\n        path: %q\n        exclude: [volatile, '**/*.tmp']\n      - name: etc\n        path: %q\n", filepath.Join(dir, "repo"), filepath.Join(dir, "cache"), first, second)
	if err := writePrivateFixture(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"--config", configFile, "config", "simplify"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(configFile)
	if err != nil || len(c.Jobs) != 2 || c.Jobs[0].Name != generatedBackupName(first) || c.Jobs[1].Name != generatedBackupName(second) || c.Jobs[0].RetentionDays != 45 || c.Jobs[1].RetentionDays != 45 || len(c.Jobs[0].Exclude) != 2 {
		t.Fatalf("simplified config: %+v, %v", c.Jobs, err)
	}
	encoded, err := os.ReadFile(configFile)
	if err != nil || !bytes.Contains(encoded, []byte("# keep this note")) || bytes.Contains(encoded, []byte("name: documents")) || bytes.Contains(encoded, []byte("roots:")) {
		t.Fatalf("legacy grouping remains or comments lost: %v\n%s", err, encoded)
	}
	if err := Run(context.Background(), []string{"--config", configFile, "config", "simplify"}, &out, io.Discard); err != nil {
		t.Fatalf("idempotent migration: %v", err)
	}
	if err := Run(context.Background(), []string{"--config", configFile, "source", "exclude", filepath.Join(second, "private")}, &out, io.Discard); err != nil {
		t.Fatalf("exclude on concise entry: %v", err)
	}
	c, err = readConfig(configFile)
	if err != nil || len(c.Jobs[1].Exclude) != 1 || c.Jobs[1].Exclude[0] != "private" {
		t.Fatalf("exclude after migration: %+v, %v", c.Jobs, err)
	}
}

func TestGeneratedNameAndOptionalName(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "photos")
	second := filepath.Join(dir, "etc")
	for _, source := range []string{first, second} {
		if err := os.Mkdir(source, 0700); err != nil {
			t.Fatal(err)
		}
	}
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nretention_days: 60\nbackups:\n  - path: %q\n    exclude: ['**/*.tmp']\n  - path: %q\n    name: system\n    keep_forever: true\n", filepath.Join(dir, "repo"), filepath.Join(dir, "cache"), first, second)
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(configFile)
	if err != nil || c.Jobs[0].Name != generatedBackupName(first) || c.Jobs[0].RetentionDays != 60 || c.Jobs[0].Roots[0].Name != "photos" || c.Jobs[1].Name != "system" || c.Jobs[1].RetentionDays != 0 {
		t.Fatalf("concise config: %+v, %v", c.Jobs, err)
	}
}

func TestLegacySnapshotsRemainRestorableAfterAutomaticMigration(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "root")
	second := filepath.Join(dir, "etc")
	for _, source := range []string{first, second} {
		if err := os.Mkdir(source, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "secret")
	if err := os.WriteFile(secret, key, 0600); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(dir, "public")
	if err := vault.Keygen(filepath.Join(dir, "private"), public); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: test\nrepository: {local_path: %q}\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\ncache_dir: %q\nbackups:\n  - name: documents\n    retention_days: 30\n    roots:\n      - name: root\n        path: %q\n      - name: etc\n        path: %q\n", filepath.Join(dir, "repo"), filepath.Join(dir, "vault"), secret, public, filepath.Join(dir, "cache"), first, second)
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	// Mode bits alone do not install the protected Windows ACL required
	// by both the original and the migrated configuration.
	for _, path := range []string{secret, configFile} {
		if err := privatefile.Restrict(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out, log bytes.Buffer
	run := func(args ...string) error {
		out.Reset()
		log.Reset()
		return Run(context.Background(), append([]string{"--config", configFile}, args...), &out, &log)
	}
	if err := run("init"); err != nil {
		t.Fatal(err)
	}
	if err := run("backup", "documents"); err != nil {
		t.Fatalf("legacy backup: %v\n%s", err, log.String())
	}
	if err := run("snapshots"); err != nil {
		t.Fatal(err)
	}
	oldID := strings.SplitN(out.String(), "\t", 2)[0]
	if len(oldID) != 64 {
		t.Fatalf("missing legacy snapshot: %q", out.String())
	}
	if err := run("backup", "files", "--path", first); err != nil {
		t.Fatalf("automatic migration backup: %v\n%s", err, log.String())
	}
	c, err := readConfig(configFile)
	if err != nil || len(c.Jobs) != 2 || c.LegacyRetention["documents"] != 30 {
		t.Fatalf("migration did not preserve old retention: %+v, %v", c, err)
	}
	to := filepath.Join(dir, "restore-legacy")
	if err := run("restore", oldID, "--to", to, "--path", "root/note.txt"); err != nil {
		t.Fatalf("legacy restore: %v\n%s", err, log.String())
	}
	restored, err := os.ReadFile(filepath.Join(to, "root", "note.txt"))
	if err != nil || string(restored) != first {
		t.Fatalf("legacy content changed: %q, %v", restored, err)
	}
}

func TestDelegatedRestoreCatalogAfterSourceLoss(t *testing.T) {
	base := t.TempDir()
	config := filepath.Join(base, "config.yaml")
	c := Config{Host: "test"}
	m := managedPlan{Binding: binding(c), Roots: map[string]allowedTree{"data": {Path: base}}, IDs: map[string]string{"data/lost": "pin"}}
	m.Active.Folders = []string{"data/lost", "data/unpinned"}
	m.Proposed.Folders = []string{"data/pending"}
	if err := privateWrite(config+".console", m); err != nil {
		t.Fatal(err)
	}
	jobs := restoreCatalog(config, c)
	if len(jobs) != 1 || jobs[0].Path != filepath.Join(base, "lost") || len(c.Jobs) != 0 {
		t.Fatalf("catalog %#v", jobs)
	}
	path, job, err := resolveRestorePath(Config{Jobs: jobs}, filepath.Join(base, "lost", "child"), "")
	if err != nil || job != delegatedJobName(filepath.Join(base, "lost")) || path != job+"/child" {
		t.Fatal(path, job, err)
	}
	c.Host = "another"
	if len(restoreCatalog(config, c)) != 0 {
		t.Fatal("used unbound policy")
	}
}

func TestRestoreFilesRejectsEmptyOrRepeatedPatterns(t *testing.T) {
	for _, args := range [][]string{{"--include-glob", ""}, {"--exclude-glob="}, {"--include-glob", "x", "--include-glob", "y"}} {
		if _, err := rewriteRestoreFilesArgs(append([]string{"--path", "out", "--latest"}, args...), io.Discard); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}
