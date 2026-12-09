package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
)

// Exercise the same service methods used by the desktop controls, with only
// disposable local sources, state and repository data.
func TestDesktopServiceBackupRestoreJourney(t *testing.T) {
	root := t.TempDir()
	path := func(name string) string { return filepath.Join(root, name) }
	config := path("config.yaml")
	source := path("documents")
	second := path("photos")
	for _, dir := range []string{source, second} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("first version"), 0600); err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path("secret"), secret, 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(path("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := vault.Keygen(path("private.json"), path("recovery-public.json")); err != nil {
		t.Fatal(err)
	}
	contents := fmt.Sprintf("host: journey-test\nrepository: {local_path: %q}\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\ncache_dir: %q\nbackups: []\n", path("repository"), path("vault.json"), path("secret"), path("recovery-public.json"), path("cache"))
	if err := os.WriteFile(config, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(config, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOVREL_CONFIG", config)
	s := &Service{}
	if _, err := s.run(context.Background(), "init"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDirectory(source); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDirectory(second); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BackupNow(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(true); err != nil {
		t.Fatal(err)
	}
	overview := s.Overview()
	if overview.NeedsSetup || overview.Error != "" || len(parseSources(overview.Sources)) != 2 || !strings.Contains(overview.Snapshots, "\t") {
		t.Fatalf("desktop overview after backup: %+v", overview)
	}
	var documentJob string
	for _, row := range parseSources(overview.Sources) {
		if row.path == source {
			documentJob = row.name
		}
	}
	var documentSnapshot string
	for _, line := range strings.Split(overview.Snapshots, "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) == 4 && parts[3] == documentJob {
			documentSnapshot = parts[0]
			break
		}
	}
	if documentSnapshot == "" {
		t.Fatalf("documents restore point missing: %s", overview.Snapshots)
	}
	if _, err := s.Restore(documentSnapshot, "", path("restored")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path("restored/documents/note.txt")); err != nil || string(got) != "first version" {
		t.Fatalf("restored file: %q, %v", got, err)
	}
	if _, err := s.Schedule("off", "7d", "off", "02:15"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RemoveDirectory(second); err != nil {
		t.Fatal(err)
	}
	overview = s.Overview()
	if overview.Error != "" || len(parseSources(overview.Sources)) != 1 || !strings.Contains(overview.Snapshots, "\t") {
		t.Fatalf("desktop overview after removing a folder: %+v", overview)
	}
	if _, err := s.RemoveDirectory(source); err != nil {
		t.Fatal(err)
	}
	var notices int
	s.onNotify = func(string, string) error { notices++; return nil }
	s.setNotificationOptions(notificationOptions{Enabled: true, BackupFailures: false})
	if _, err := s.BackupNow(); err == nil || notices != 0 {
		t.Fatalf("disabled backup alerts: err=%v notices=%d", err, notices)
	}
	if _, err := s.Restore("missing-snapshot", "", path("missing-restore")); err == nil || notices != 0 {
		t.Fatalf("disabled restore alerts: err=%v notices=%d", err, notices)
	}
	s.setNotificationOptions(notificationOptions{Enabled: true, BackupFailures: true})
	if _, err := s.BackupNow(); err == nil || notices != 1 {
		t.Fatalf("backup failure should send one alert: err=%v notices=%d", err, notices)
	}
	if _, err := s.Restore("missing-snapshot", "", path("missing-restore")); err == nil || notices != 2 {
		t.Fatalf("restore failure should send one alert: err=%v notices=%d", err, notices)
	}
}
