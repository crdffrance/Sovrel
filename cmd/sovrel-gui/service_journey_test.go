package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"sovrel.local/sovrel/internal/app"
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
	if overview.NeedsSetup || overview.Error != "" || len(overview.Sources) != 2 {
		t.Fatalf("desktop overview after backup: %+v", overview)
	}
	var documentJob string
	for _, row := range overview.Sources {
		if row.Path == source {
			documentJob = row.Job
		}
	}
	var documentSnapshot string
	history := app.DesktopHistory{ConfigPath: config}
	points, err := history.Snapshots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, point := range points {
		if point.Job == documentJob {
			documentSnapshot = point.ID
			break
		}
	}
	if documentSnapshot == "" {
		t.Fatal("documents restore point missing")
	}
	entries, err := history.Entries(t.Context(), documentSnapshot)
	if err != nil || len(entries) != 2 {
		t.Fatalf("snapshot entries: %v, %v", entries, err)
	}
	if _, err := s.Restore(documentSnapshot, "", path("restored")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path("restored/documents/note.txt")); err != nil || string(got) != "first version" {
		t.Fatalf("restored file: %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("second version"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BackupNow(); err != nil {
		t.Fatal(err)
	}
	recovered, err := vault.Load(path("vault.json"), path("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path("fingerprint.txt"), []byte(recovered.Fingerprint()), 0600); err != nil {
		t.Fatal(err)
	}
	// This access deliberately has no configuration, local vault or cache.
	offline := app.DesktopHistory{Recovery: &app.DesktopSetup{RepositoryType: "local", LocalPath: path("repository"), RecoveryKit: root}}
	points, err = offline.Snapshots(t.Context())
	if err != nil || len(points) != 4 {
		t.Fatalf("offline history: %d points, %v", len(points), err)
	}
	for _, point := range points {
		if point.Job != documentJob || point.ID == documentSnapshot {
			continue
		}
		if err := offline.RestoreOffline(t.Context(), point.ID, "documents/note.txt", path("offline-restored"), nil); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(path("offline-restored/documents/note.txt")); err != nil || string(got) != "second version" {
		t.Fatalf("offline restored file: %q, %v", got, err)
	}
	if _, err := s.Schedule("off", "7d", "off", "02:15"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RemoveDirectory(second); err != nil {
		t.Fatal(err)
	}
	overview = s.Overview()
	if overview.Error != "" || len(overview.Sources) != 1 {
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
