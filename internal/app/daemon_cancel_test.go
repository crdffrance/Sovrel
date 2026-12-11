package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/vault"
)

func TestCancelScheduledBackupKeepsItsScheduleAndPreviousSnapshot(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config.yaml")
	t.Setenv("SOVREL_CONFIG", config)
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(source, "note.txt")
	if err := os.WriteFile(file, []byte("existing backup"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := SetupDesktop(t.Context(), DesktopSetup{
		Host: "cancel-test", Source: source, RepositoryType: "local", LocalPath: filepath.Join(root, "repository"),
		Encryption: vault.EncryptionOff,
	}); err != nil {
		t.Fatal(err)
	}
	run := func(ctx context.Context, out io.Writer, args ...string) error {
		return Run(ctx, append([]string{"--config", config}, args...), out, io.Discard)
	}
	if err := run(t.Context(), io.Discard, "agent", "schedule", "--backup", "1h"); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), io.Discard, "backup", "--all"); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveManualBackup(c.CacheDir, time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var snapshots bytes.Buffer
	if err := run(t.Context(), &snapshots, "snapshots"); err != nil || snapshots.Len() == 0 {
		t.Fatalf("previous snapshot: %s (%v)", &snapshots, err)
	}
	previous := snapshots.String()
	if err := os.WriteFile(file, []byte("scheduled version that's cancelled"), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, resume := make(chan struct{}), make(chan struct{})
	ctx = WithOperationProgress(ctx, func(p OperationProgress) {
		if p.Phase == PhaseBackup {
			select {
			case <-started:
				return
			default:
				close(started)
				select {
				case <-resume:
				case <-ctx.Done():
				}
			}
		}
	})
	done := make(chan error, 1)
	go func() { done <- run(ctx, io.Discard, "daemon", "run") }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("the agent stopped before backup: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("the scheduled backup did not start")
	}
	state, err := ReadDesktopPlan(config)
	if err != nil || state.BackupID == "" || state.ActiveTask != "backup" {
		t.Fatalf("no scheduled backup identifier: %+v (%v)", state, err)
	}
	if err := RequestScheduledBackupCancellation(config, "OTHERBACKUP"); err == nil {
		t.Fatal("the agent accepted a cancellation for a different backup")
	}
	if err := RequestScheduledBackupCancellation(config, state.BackupID); err != nil {
		t.Fatal(err)
	}

	wait := func(condition func() bool) {
		t.Helper()
		deadline := time.After(8 * time.Second)
		for !condition() {
			select {
			case err := <-done:
				t.Fatalf("the agent stopped during cancellation: %v", err)
			case <-deadline:
				t.Fatal("the agent did not process the cancellation")
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	// The watcher removes the request only after cancelling the backup context.
	wait(func() bool {
		_, err := os.Lstat(filepath.Join(c.CacheDir, backupCancellationName(state.BackupID)))
		return errors.Is(err, os.ErrNotExist)
	})
	close(resume)
	wait(func() bool {
		after, err := readDaemonState(c.CacheDir)
		return err == nil && after.Running == "" && after.BackupID == "" &&
			after.BackupProgress == nil && after.LastError == "" && !after.LastCancelled.IsZero() &&
			time.Until(after.Next) > 59*time.Minute
	})
	if running, err := daemonRunning(c.CacheDir); err != nil || !running {
		t.Fatalf("the agent is no longer active: %v", err)
	}
	snapshots.Reset()
	if err := run(t.Context(), &snapshots, "snapshots"); err != nil || snapshots.String() != previous {
		t.Fatalf("cancellation changed the committed snapshots: %s (%v)", &snapshots, err)
	}
	oldID := strings.SplitN(previous, "\t", 2)[0]
	dest := filepath.Join(root, "restore")
	if err := run(t.Context(), io.Discard, "restore", oldID, "--to", dest); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "source", "note.txt"))
	if err != nil || string(got) != "existing backup" {
		t.Fatalf("previous backup could not be restored: %q (%v)", got, err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not stop when the test ended")
	}
}
