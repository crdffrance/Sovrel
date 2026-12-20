package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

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
	var progress []app.OperationProgress
	s := &Service{onProgress: func(p app.OperationProgress) { progress = append(progress, p) }}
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
	// The first pass has no estimate. It reports processed bytes on save
	// and the next backup can use that size without scanning ahead.
	if !slices.ContainsFunc(progress, func(p app.OperationProgress) bool {
		return p.Phase == app.PhaseBackup && p.Total == 0 && !p.Estimated
	}) || !slices.ContainsFunc(progress, func(p app.OperationProgress) bool {
		return p.Phase == app.PhaseSaved && p.Stats.ProcessedBytes == int64(len("first version"))
	}) {
		t.Fatal("missing single-pass progress or saved size")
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
	if p := progress[len(progress)-1]; p.Phase != app.PhaseRestore || p.BytesDone != int64(len("first version")) || p.BytesTotal != p.BytesDone {
		t.Fatalf("desktop restore progress: %+v", p)
	}
	if got, err := os.ReadFile(path("restored/documents/note.txt")); err != nil || string(got) != "first version" {
		t.Fatalf("restored file: %q, %v", got, err)
	}
	if _, err := s.runAt(t.Context(), config, "restore", documentSnapshot, "--path", "documents/note.txt", "--save-as", path("restored/documents/note.txt"), "--keep-both"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path("restored/documents/note (restored 1).txt")); err != nil || string(got) != "first version" {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("second version"), 0600); err != nil {
		t.Fatal(err)
	}
	// Advance this plan past its next daily backup without waiting overnight.
	last := time.Now().AddDate(0, 0, -2).UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(path("cache/last-manual-backup"), []byte(last), 0600); err != nil {
		t.Fatal(err)
	}
	testDesktopScheduledBackup(t, s, config)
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
		if _, err := s.RestoreOffline(offline, point.ID, "documents/note.txt", path("offline-restored")); err != nil {
			t.Fatal(err)
		}
		if p := progress[len(progress)-1]; p.Phase != app.PhaseRestore || p.BytesDone != int64(len("second version")) || p.BytesTotal != p.BytesDone {
			t.Fatalf("offline restore progress: %+v", p)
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

func testDesktopScheduledBackup(t *testing.T, s *Service, config string) {
	t.Helper()
	if _, err := s.Schedule("1m", "off", "off", "02:15"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	running, resume := make(chan struct{}), make(chan struct{})
	agentDone := make(chan error, 1)
	defer func() {
		cancel()
		select {
		case err := <-agentDone:
			if err != nil {
				t.Errorf("stop test agent: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("test agent did not stop")
		}
	}()
	agentCtx := app.WithOperationProgress(ctx, func(p app.OperationProgress) {
		if p.Phase != app.PhaseBackup || p.Total <= 0 {
			return
		}
		select {
		case <-running:
			return
		default:
			close(running)
		}
		select {
		case <-ctx.Done():
		case <-resume:
		}
	})
	go func() {
		agentDone <- app.Run(agentCtx, []string{"--config", config, "agent", "run"}, io.Discard, io.Discard)
	}()
	select {
	case <-running:
	case <-time.After(20 * time.Second):
		t.Fatal("test agent did not publish its initial backup progress")
	}
	// Start the desktop monitor after the independent agent has begun writing
	// progress, as happens when a user opens the app mid-backup.
	u := testDesktop(t)
	u.service.onAgentStatus = u.onAgentStatus
	u.dispatch(func() {
		// Render the selected plan, then let the monitor supply its agent state.
		data := u.service.Overview()
		data.ActiveTask, data.BackupProgress = "", nil
		u.renderOverview(data)
	})
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		u.service.monitorAgent(ctx)
	}()
	defer func() {
		cancel()
		<-monitorDone
	}()
	waitDesktop(t, u, func() bool {
		return !u.scheduledPanel.Hidden && !u.scheduledProgress.Hidden && u.backupButton.Disabled()
	})
	close(resume)
	waitDesktop(t, u, func() bool {
		return u.scheduledPanel.Hidden && !u.overview.LastSuccess.IsZero() && len(u.results) > 0 && u.results[0].Outcome == "Completed"
	})
}
