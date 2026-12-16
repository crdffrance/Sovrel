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
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type interruptedSQLStore struct {
	store.Store
}

var errTestInterruptedUpload = errors.New("test repository connection lost")

func (s interruptedSQLStore) PutNew(ctx context.Context, key string, data []byte) error {
	if strings.HasPrefix(key, "commits/") {
		return errTestInterruptedUpload
	}
	return s.Store.PutNew(ctx, key, data)
}

func TestSQLResumeFromCompletedExportAfterConnectionLoss(t *testing.T) {
	t.Run("manual", func(t *testing.T) { testSQLRetry(t, false) })
	t.Run("scheduled", func(t *testing.T) { testSQLRetry(t, true) })
}
func testSQLRetry(t *testing.T, scheduled bool) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX SQL client fixtures")
	}
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	body := bytes.Repeat([]byte("INSERT INTO qa VALUES ('isolated fixture');\n"), 50000)
	dump := filepath.Join(dir, "fixture.sql")
	if err := os.WriteFile(dump, body, 0600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "client-runs")
	t.Setenv("SOVREL_TEST_SQL_DUMP", dump)
	t.Setenv("SOVREL_TEST_SQL_CALLS", marker)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for name, script := range map[string]string{
		"mariadb":      "exit 0",
		"mariadb-dump": "printf 'export\\n' >> \"$SOVREL_TEST_SQL_CALLS\"\ncat \"$SOVREL_TEST_SQL_DUMP\"",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	secret, identity := filepath.Join(dir, "secret"), filepath.Join(dir, "vault")
	private, public := filepath.Join(dir, "private"), filepath.Join(dir, "public")
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, key, 0600); err != nil {
		t.Fatal(err)
	}
	if err := vault.Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	s, err := store.New(t.Context(), store.Config{LocalPath: filepath.Join(dir, "repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(io.Closer).Close()
	// The local stage must remain encrypted even for a plaintext repository.
	v, err := vault.InitWithCipher(t.Context(), s, identity, secret, public, false, vault.EncryptionOff)
	if err != nil {
		t.Fatal(err)
	}
	job := model.Job{Name: "db", Database: &model.Database{Engine: "mariadb", Name: "qa", Consistency: model.SQLBestEffort}}
	config := filepath.Join(dir, "config.yaml")
	configText := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nencryption: off\nbackups: [{name: db, database: {name: qa, engine: mariadb, consistency: best-effort}}]\n", filepath.Join(dir, "repo"), cache, identity, secret)
	if err := os.WriteFile(config, []byte(configText), 0600); err != nil {
		t.Fatal(err)
	}
	opt := model.Options{Workers: 2, Host: "test", CacheDir: filepath.Join(cache, v.Fingerprint()), Compression: "auto"}
	if err := os.Mkdir(opt.CacheDir, 0700); err != nil {
		t.Fatal(err)
	}
	journal := &runLog{out: io.Discard}
	if _, stats, err := runSQLBackup(t.Context(), interruptedSQLStore{s}, v, opt, job, false, journal); !errors.Is(err, errTestInterruptedUpload) || stats.UploadedBytes == 0 {
		t.Fatalf("expected interruption after upload: %+v %v", stats, err)
	}
	if visible, err := engine.ListSnapshots(t.Context(), s, v); err != nil || len(visible) != 0 {
		t.Fatalf("failed attempt published a snapshot: %v %v", visible, err)
	}
	staged, err := filepath.Glob(filepath.Join(opt.CacheDir, "sql-*.pending"))
	if err != nil || len(staged) != 1 {
		t.Fatalf("completed stage was lost: %v %v", staged, err)
	}
	stagedData, err := os.ReadFile(staged[0])
	if err != nil || bytes.Contains(stagedData, []byte("isolated fixture")) {
		t.Fatalf("SQL stage is readable in plaintext or unavailable: %v", err)
	}
	var out, logs bytes.Buffer
	ctx := t.Context()
	args := []string{"--config", config, "backup", "db"}
	if scheduled {
		ctx = context.WithValue(ctx, scheduledTaskKey{}, true)
	} else {
		args = append(args, "--resume-sql")
	}
	if err := Run(ctx, args, &out, &logs); err != nil {
		t.Fatalf("resume through CLI: %v, %s", err, logs.String())
	}
	var report struct {
		Snapshot string
		Stats    model.Stats
	}
	if err := json.NewDecoder(&out).Decode(&report); err != nil ||
		report.Stats.UploadedBytes != 0 || report.Stats.ReusedBytes != int64(len(body)) {
		t.Fatalf("resume did not reuse uploaded data: %+v %v", report, err)
	}
	if !strings.Contains(logs.String(), "Resuming SQL backup") {
		t.Fatalf("resume did not report original capture: %s", logs.String())
	}
	if calls, err := os.ReadFile(marker); err != nil || string(calls) != "export\n" {
		t.Fatalf("SQL client reran during resume: %q %v", calls, err)
	}
	if _, err := os.Stat(staged[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("committed stage was not removed: %v", err)
	}
	if err := maint.Verify(t.Context(), s, v, filepath.Join(dir, "verify"), 30, true); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "restore")
	if err := maint.Restore(t.Context(), s, v, report.Snapshot, "", dest); err != nil {
		t.Fatal(err)
	}
	if restored, err := os.ReadFile(filepath.Join(dest, "db.sql")); err != nil || !bytes.Equal(restored, body) {
		t.Fatalf("resumed export did not restore byte for byte: %v", err)
	}
}
