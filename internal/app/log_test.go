package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func TestRunLogLevelsRedactCredentials(t *testing.T) {
	var output bytes.Buffer
	l := newRunLog(&output)
	l.start = time.Now().Add(-2 * time.Second)
	l.protect(Config{Repository: store.Config{AccessKeyID: "ACCESS", SecretAccessKey: "SECRET", SessionToken: "TOKEN"}})
	l.info("repository ready")
	l.debugf("hidden before debug")
	l.debug = true
	l.debugf("credentials ACCESS SECRET TOKEN")
	got := output.String()
	if !strings.Contains(got, "INFO[0002] repository ready") || !strings.Contains(got, "DEBU[0002] credentials [REDACTED] [REDACTED] [REDACTED]") {
		t.Fatalf("unexpected log format: %q", got)
	}
	if strings.Contains(got, "hidden before debug") || strings.Contains(got, "ACCESS") || strings.Contains(got, "SECRET") || strings.Contains(got, "TOKEN") {
		t.Fatalf("debug output leaked a credential or disabled message: %q", got)
	}
}

func TestDebugEnvironmentAndErrorFormat(t *testing.T) {
	t.Setenv("SOVREL_DEBUG", "1")
	if !newRunLog(io.Discard).debug {
		t.Fatal("SOVREL_DEBUG did not enable debug output")
	}
	t.Setenv("SOVREL_DEBUG", "")
	t.Setenv("SOVREL_LOG_LEVEL", "debug")
	if !newRunLog(io.Discard).debug {
		t.Fatal("SOVREL_LOG_LEVEL did not enable debug output")
	}
	var logs bytes.Buffer
	if err := Run(context.Background(), []string{"unknown"}, io.Discard, &logs); err == nil {
		t.Fatal("unknown command was accepted")
	}
	if strings.Count(logs.String(), "ERRO[") != 1 || !strings.Contains(logs.String(), "unknown command") {
		t.Fatalf("error was not logged once: %q", logs.String())
	}
}

func TestDebugFlagsKeepSnapshotJSONOnStdout(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "note"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "secret")
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFixture(secret, key, 0600); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(dir, "public")
	if err := vault.Keygen(filepath.Join(dir, "private"), public); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config.yaml")
	contents := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\nbackups:\n  - name: documents\n    roots: [{name: notes, path: %q}]\n", filepath.Join(dir, "repo"), filepath.Join(dir, "cache"), filepath.Join(dir, "vault"), secret, public, source)
	if err := writePrivateFixture(config, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), []string{"--config", config, "init"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	for run, args := range [][]string{
		{"--config", config, "--debug", "backup", "--all"},
		{"--config", config, "backup", "--all", "--debug"},
	} {
		var stdout, stderr bytes.Buffer
		if err := Run(context.Background(), args, &stdout, &stderr); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		var report struct{ Job, Snapshot string }
		if err := json.Unmarshal([]byte(strings.SplitN(stdout.String(), "\n", 2)[0]), &report); err != nil || report.Job != "documents" || report.Snapshot == "" {
			t.Fatalf("snapshot JSON changed: %q, %v", stdout.String(), err)
		}
		logs := stderr.String()
		summary := []string{"reused 0 B (dedup 0%)", "reused 5 B (dedup 100%)"}[run]
		for _, want := range []string{"Scanning files and backing up documents", "Saving restore point for documents", summary, "INFO[", "DEBU[", "Remote cache index:", "Publishing snapshot manifest", "Backup documents: 100%", "Backup completed successfully."} {
			if !strings.Contains(logs, want) {
				t.Fatalf("missing %q in %q", want, logs)
			}
		}
	}
	// Rebuild the local cache from the disposable repository to exercise
	// the final index count even when synchronization takes under a second.
	if err := os.Rename(filepath.Join(dir, "cache"), filepath.Join(dir, "previous-cache")); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if err := Run(context.Background(), []string{"--config", config, "backup", "--all"}, io.Discard, &stderr); err != nil {
		t.Fatal(err)
	}
	remaining := stderr.String()
	for _, phase := range []string{"shared deduplication cache", "Synchronizing backup indexes for documents (0/1)", "Backup indexes synchronized for documents (1/1)", "Scanning files and backing up documents", "Saving restore point for documents", "reused 5 B (dedup 100%)", "Snapshot saved:"} {
		_, after, found := strings.Cut(remaining, phase)
		if !found {
			t.Fatalf("missing or misplaced %q in %s", phase, stderr.String())
		}
		remaining = after
	}
	if strings.Contains(stderr.String(), "DEBU[") || !strings.Contains(stderr.String(), "INFO[") {
		t.Fatalf("normal logging is wrong: %q", stderr.String())
	}
}

func TestDebugLogClearsProgressLine(t *testing.T) {
	var output bytes.Buffer
	p := newBackupProgress(&output, "documents", 2, 1024)
	p.terminal = true
	p.update(model.Stats{ProcessedBytes: 512, CurrentPath: "large.sql.gz"})
	l := newRunLog(&output)
	l.debug = true
	l.progress = p
	l.debugf("verified pack")
	p.finish(true, model.Stats{Files: 2, ProcessedBytes: 1024})
	got := output.String()
	if !strings.Contains(got, "\r\033[2KDEBU[") || !strings.Contains(got, "100%") {
		t.Fatalf("log and progress collided: %q", got)
	}
}

func TestBackupCacheCleanupLog(t *testing.T) {
	path, _, _ := folderFixture(t, "default")
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "note"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	folderCommand(t, path, "init")
	folderCommand(t, path, "source", "add", src)
	folderCommand(t, path, "backup", "--all")
	cfg, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	dbs, err := filepath.Glob(filepath.Join(cfg.CacheDir, "*", "repo-*", "index.db"))
	if err != nil || len(dbs) != 1 {
		t.Fatal(err, dbs)
	}
	db, err := sql.Open("sqlite", dbs[0])
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("INSERT INTO packs(id) VALUES(?)", strings.Repeat("a", 64))
	if e := db.Close(); e != nil || err != nil {
		t.Fatal(e, err)
	}
	out := folderCommand(t, path, "backup", "--all")
	for _, line := range []string{"0/1 obsolete pack references removed (0.0%)", "1/1 obsolete pack references removed (100.0%)", "Scanning files and backing up", "Snapshot saved:"} {
		if !strings.Contains(out, line) {
			t.Fatalf("missing %q in %s", line, out)
		}
	}
}
