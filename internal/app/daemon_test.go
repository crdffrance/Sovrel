package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/vault"
)

func TestNextDaemonBackup(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 1, 0, 0, 0, zone)
	today := time.Date(2026, 12, 7, 2, 15, 0, 0, zone)
	tomorrow := time.Date(2026, 12, 8, 2, 15, 0, 0, zone)
	for _, tc := range []struct {
		name  string
		now   time.Time
		state daemonState
		want  time.Time
	}{
		{"first start", now, daemonState{}, now},
		{"success today", now, daemonState{LastSuccess: now.Add(-time.Hour)}, tomorrow},
		{"success yesterday before schedule", now, daemonState{LastSuccess: now.AddDate(0, 0, -1)}, today},
		{"missed previous day", now, daemonState{LastSuccess: now.AddDate(0, 0, -2)}, now},
		{"missed today", today.Add(time.Hour), daemonState{LastSuccess: now.AddDate(0, 0, -1)}, today.Add(time.Hour)},
		{"retry failure", now, daemonState{LastAttempt: now.Add(-time.Minute)}, now.Add(14 * time.Minute)},
		{"spring clock change", time.Date(2026, 3, 28, 12, 0, 0, 0, zone), daemonState{LastSuccess: time.Date(2026, 3, 28, 2, 15, 0, 0, zone)}, time.Date(2026, 3, 29, 3, 15, 0, 0, zone)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextDaemonBackup(tc.now, tc.state, "02:15"); !got.Equal(tc.want) {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestDaemonRunsBackupAndStopsCleanly(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("scheduled content"), 0600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "secret")
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, key, 0600); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(dir, "public")
	if err := vault.Keygen(filepath.Join(dir, "private"), public); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(dir, "cache")
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: daemon-test\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\nbackup_time: '02:15'\nbackups:\n  - path: %q\n", filepath.Join(dir, "repo"), cacheDir, filepath.Join(dir, "vault"), secret, public, source)
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(ctx context.Context, args ...string) error {
		return Run(ctx, append([]string{"--config", configFile}, args...), io.Discard, io.Discard)
	}
	if err := run(t.Context(), "init"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, "daemon", "run") }()
	deadline := time.After(10 * time.Second)
	for {
		state, err := readDaemonState(cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		if !state.LastSuccess.IsZero() {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("daemon exited before backup: %v", err)
		case <-deadline:
			t.Fatal("daemon did not complete its initial backup")
		case <-time.After(20 * time.Millisecond):
		}
	}
	var status bytes.Buffer
	if err := Run(t.Context(), []string{"--config", configFile, "daemon", "status"}, &status, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status.String(), "daemon=running") || !strings.Contains(status.String(), "last_success=") || !strings.Contains(status.String(), "next_backup=") {
		t.Fatalf("unexpected daemon status: %s", status.String())
	}
	if err := run(t.Context(), "daemon", "run"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second daemon was accepted: %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not stop after cancellation")
	}
	status.Reset()
	if err := Run(t.Context(), []string{"--config", configFile, "daemon", "status"}, &status, io.Discard); err != nil || !strings.Contains(status.String(), "daemon=stopped") {
		t.Fatalf("daemon still active: %v %s", err, status.String())
	}
	var snapshots bytes.Buffer
	if err := Run(t.Context(), []string{"--config", configFile, "snapshots"}, &snapshots, io.Discard); err != nil {
		t.Fatal(err)
	}
	id := strings.SplitN(snapshots.String(), "\t", 2)[0]
	if len(id) != 64 {
		t.Fatalf("no scheduled snapshot: %s", snapshots.String())
	}
	dest := filepath.Join(dir, "restored")
	if err := run(t.Context(), "restore", id, "--to", dest); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "source", "note.txt"))
	if err != nil || string(got) != "scheduled content" {
		t.Fatalf("scheduled backup did not restore: %q, %v", got, err)
	}
}

func TestInvalidBackupTime(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(file, []byte("host: test\ncache_dir: /tmp/sovrel-cache\nbackup_time: '25:00'\nbackups: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(file); err == nil || !strings.Contains(err.Error(), "backup_time") {
		t.Fatalf("invalid backup time was accepted: %v", err)
	}
}

func TestDaemonRetriesFromFailureCompletion(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "secret")
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, key, 0600); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(dir, "public")
	if err := vault.Keygen(filepath.Join(dir, "private"), public); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(dir, "cache")
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: daemon-retry\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\nbackups:\n  - path: %q\n", filepath.Join(dir, "repo"), cacheDir, filepath.Join(dir, "vault"), secret, public, source)
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(ctx context.Context, args ...string) error {
		return Run(ctx, append([]string{"--config", configFile}, args...), io.Discard, io.Discard)
	}
	if err := run(t.Context(), "init"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, "daemon", "run") }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("daemon shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop")
		}
	}()
	deadline := time.After(10 * time.Second)
	for {
		state, err := readDaemonState(cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		if state.LastError != "" && !state.Next.IsZero() {
			remaining := time.Until(state.Next)
			if remaining < 14*time.Minute || remaining > daemonRetry {
				t.Fatalf("retry should be 15 minutes after failure, got %s", remaining)
			}
			return
		}
		select {
		case err := <-done:
			t.Fatalf("daemon exited after backup failure: %v", err)
		case <-deadline:
			t.Fatal("daemon did not schedule a retry")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
