package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // Keep the Paris schedule fixture portable on systems without zoneinfo.

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
)

func TestMissingPlanStatus(t *testing.T) {
	dir := t.TempDir()
	layout := setupLayout{config: filepath.Join(dir, "config.yaml"), vault: filepath.Join(dir, "vault.json"), public: filepath.Join(dir, "recovery-public.json")}
	var out bytes.Buffer
	check := func(config, want string) {
		t.Helper()
		out.Reset()
		err := missingPlanStatus(layout, config, &out, os.ErrNotExist)
		if want == "" {
			if !errors.Is(err, os.ErrNotExist) || out.Len() != 0 {
				t.Fatalf("lost missing-file error: %v / %q", err, out.String())
			}
		} else if err != nil || !strings.Contains(out.String(), want) {
			t.Fatalf("expected %q, got %v / %q", want, err, out.String())
		}
	}
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(name, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check(layout.config, "")
	write(layout.public)
	check(filepath.Join(dir, "other.yaml"), "")
	check(layout.config, "daemon=unconfigured\nplans=0")
	write(layout.vault)
	check(layout.config, "")
	write(layout.config + ".removed")
	check(layout.config, "daemon=no_default_plan\nplans=0")
	other := filepath.Join(plansRoot(layout.config), "music")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(other, "config.yaml"))
	check(layout.config, "daemon=no_default_plan\nplans=1")
	write(layout.config)
	check(layout.config, "")
}

func TestDaemonStatusReadableAcrossPrivilegeBoundary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file permissions are tested here; Windows uses directory ACLs")
	}
	cache := t.TempDir()
	if err := os.Chmod(cache, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := daemonLock(cache)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := saveDaemonState(cache, daemonState{PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{daemonLockPath(cache), daemonStatePath(cache)} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0044 != 0044 {
			t.Fatalf("agent status file %s cannot be read by the desktop user: %s", path, info.Mode())
		}
	}
	if err := os.Chmod(daemonLockPath(cache), 0444); err != nil {
		t.Fatal(err)
	}
	running, err := daemonRunning(cache)
	if err != nil || !running {
		t.Fatalf("desktop status cannot probe an agent-owned read-only lock: running=%t err=%v", running, err)
	}
}

func TestDaemonStatusStaysPrivateInPublicCache(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file permissions are tested here")
	}
	cache := t.TempDir()
	if err := os.Chmod(cache, 0755); err != nil {
		t.Fatal(err)
	}
	lock, err := daemonLock(cache)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := saveDaemonState(cache, daemonState{LastError: "private source path"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{daemonLockPath(cache), daemonStatePath(cache)} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("agent status file %s is exposed through a public cache: %s", path, info.Mode())
		}
	}
}

func TestDaemonLockRejectsSymlinkAndHardlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix inode and symlink behavior is tested here")
	}
	cache := t.TempDir()
	other := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(other, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	lockPath := daemonLockPath(cache)
	if err := os.Symlink(other, lockPath); err != nil {
		t.Fatal(err)
	}
	if lock, err := daemonLock(cache); err == nil {
		lock.Close()
		t.Fatal("followed a symbolic link for the daemon lock")
	}
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, lockPath); err != nil {
		t.Fatal(err)
	}
	if lock, err := daemonLock(cache); err == nil {
		lock.Close()
		t.Fatal("accepted a hard link for the daemon lock")
	}
	info, err := os.Stat(other)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("changed linked file permissions: %v, %v", info, err)
	}
}

func TestDaemonStateRejectsSpecialAndOversizeFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix no-follow state reads are tested here")
	}
	cache := t.TempDir()
	path := daemonStatePath(cache)
	if err := os.Symlink("/dev/zero", path); err != nil {
		t.Fatal(err)
	}
	if _, err := readDaemonState(cache); err == nil {
		t.Fatal("followed an agent state symlink")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxDaemonRecordSize+1); err != nil {
		t.Fatal(err)
	}
	if _, err := readDaemonState(cache); err == nil {
		t.Fatal("read an oversized agent state")
	}
}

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
	for _, p := range []string{configFile, secret} {
		if err := privatefile.Restrict(p, 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(ctx context.Context, args ...string) error {
		return Run(ctx, append([]string{"--config", configFile}, args...), io.Discard, io.Discard)
	}
	if err := run(t.Context(), "init"); err != nil {
		t.Fatal(err)
	}
	lock, err := daemonLock(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	var status bytes.Buffer
	if err := Run(t.Context(), []string{"--config", configFile, "daemon", "status"}, &status, io.Discard); err != nil {
		lock.Close()
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status.String(), "daemon=starting\n") || strings.Contains(status.String(), "pid=") {
		t.Fatalf("agent claimed to be running before writing its PID: %s", status.String())
	}
	status.Reset()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	transferring := make(chan struct{})
	resume := make(chan struct{})
	ctx = WithOperationProgress(ctx, func(p OperationProgress) {
		if p.Phase == PhaseBackup && p.Done == 0 && p.Total == 0 && !p.Estimated {
			select {
			case <-transferring:
				return
			default:
				close(transferring)
			}
			select {
			case <-resume:
			case <-ctx.Done():
			}
		}
	})
	go func() { done <- run(ctx, "daemon", "run") }()
	select {
	case <-transferring:
	case err := <-done:
		t.Fatalf("daemon exited before reporting progress: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("daemon did not report progress for its initial backup")
	}
	plan, err := ReadDesktopPlan(configFile)
	if err != nil || !plan.AgentRunning || plan.ActiveTask != "backup" || plan.BackupProgress == nil ||
		plan.BackupProgress.Phase != PhaseBackup || plan.BackupProgress.Total != 0 || plan.BackupProgress.Estimated {
		t.Fatalf("desktop did not read the running backup: %+v, %v", plan, err)
	}
	close(resume)
	deadline := time.After(10 * time.Second)
	for {
		state, err := readDaemonState(cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		if !state.LastSuccess.IsZero() {
			if state.Running != "" || state.BackupProgress != nil {
				t.Fatalf("completed backup left progress in state: %+v", state)
			}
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
	if err := Run(t.Context(), []string{"--config", configFile, "daemon", "status"}, &status, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status.String(), "daemon=running") || !strings.Contains(status.String(), "agent_account="+agentIdentity()+"\n") || !strings.Contains(status.String(), "last_success=") || !strings.Contains(status.String(), "next_backup=") {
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
	runDaemonRetryTest(t, false)
}

func TestDaemonRetriesReturnedRepository(t *testing.T) {
	runDaemonRetryTest(t, true)
}

func runDaemonRetryTest(t *testing.T, detached bool) {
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
	if err := privatefile.Restrict(secret, 0600); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(dir, "public")
	if err := vault.Keygen(filepath.Join(dir, "private"), public); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(dir, "cache")
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: daemon-retry\nsource_snapshots: off\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\nbackup_interval: 6h\nbackups:\n  - path: %q\n", filepath.Join(dir, "repo"), cacheDir, filepath.Join(dir, "vault"), secret, public, source)
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(ctx context.Context, args ...string) error {
		return Run(ctx, append([]string{"--config", configFile}, args...), io.Discard, io.Discard)
	}
	if err := run(t.Context(), "init"); err != nil {
		t.Fatal(err)
	}
	repo, away := filepath.Join(dir, "repo"), filepath.Join(dir, "detached")
	if detached {
		if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("reconnect"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(repo, away); err != nil {
			t.Fatal(err)
		}
	} else if err := os.Remove(source); err != nil {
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
	deadline := time.After(30 * time.Second)
	returned := false
	for {
		state, err := readDaemonState(cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		if returned && !state.LastSuccess.IsZero() {
			if state.LastError != "" || state.retryStatus() != nil || state.Retry.Attempts != 0 || state.completion().IsZero() {
				t.Fatal("retry still visible after successful return")
			}
			return
		}
		if !returned && state.LastError != "" && !state.Next.IsZero() {
			if detached {
				if r := state.retryStatus(); r == nil || r.Reason != "destination" || !state.Retry.Absent {
					t.Fatalf("missing destination not identified: %+v", r)
				}
				if _, err := os.Lstat(repo); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("repository recreated without its volume")
				}
				if err := os.Rename(away, repo); err != nil {
					t.Fatal(err)
				}
				returned = true
				continue
			}
			remaining := time.Until(state.Next)
			if remaining < 14*time.Minute || remaining > daemonRetry {
				t.Fatalf("retry should be 15 minutes after failure, got %s", remaining)
			}
			if err := os.Mkdir(source, 0700); err != nil {
				t.Fatal(err)
			}
			if err := run(t.Context(), "backup", "--dry-run", "--all"); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(manualBackupPath(cacheDir)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("dry run wrote a backup completion marker: %v", err)
			}
			if err := run(t.Context(), "backup", "--all"); err != nil {
				t.Fatal(err)
			}
			plan, err := ReadDesktopPlan(configFile)
			if err != nil || plan.BackupError != "" || plan.NextBackupIsRetry || plan.LastSuccess.IsZero() ||
				!plan.LastScheduledSuccess.IsZero() || !plan.NextBackup.Equal(plan.LastSuccess.Add(6*time.Hour)) {
				t.Fatalf("manual backup left an incorrect scheduled retry: %+v, %v", plan, err)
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

func TestAgentScheduleCommandAndIntervals(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(file, []byte(fmt.Sprintf("# retain this comment\nhost: test\ncache_dir: %q\nbackups: []\n", filepath.Join(dir, "cache"))), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(file, 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	args := []string{"--config", file, "agent", "schedule", "--backup", "6h", "--verify", "24h", "--prune", "7d", "--time", "03:15"}
	if err := Run(t.Context(), args, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(file)
	if err != nil || c.BackupInterval != "6h" || c.VerifyInterval != "24h" || c.PruneInterval != "7d" || c.BackupTime != "03:15" {
		t.Fatalf("schedule not saved: %+v, %v", c, err)
	}
	encoded, err := os.ReadFile(file)
	if err != nil || !bytes.Contains(encoded, []byte("retain this comment")) {
		t.Fatal("schedule edit removed YAML comment")
	}
	if err := Run(t.Context(), []string{"--config", file, "agent", "schedule", "--prune", "0d"}, io.Discard, io.Discard); err == nil {
		t.Fatal("invalid interval accepted")
	}
	unchanged, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(encoded, unchanged) {
		t.Fatal("invalid schedule changed configuration")
	}
	if got, err := parseScheduleInterval("7d"); err != nil || got != 7*24*time.Hour {
		t.Fatalf("day interval: %v, %v", got, err)
	}
	if got := plannedBackup(time.Now(), daemonState{}, Config{BackupInterval: "off"}); !got.IsZero() {
		t.Fatal("disabled backup was scheduled")
	}
	now := time.Now()
	first := plannedMaintenance(now, taskState{}, "7d")
	restarted := plannedMaintenance(now.Add(2*time.Hour), first, "7d")
	if !restarted.Next.Equal(first.Next) {
		t.Fatal("agent restart postponed the first retention run")
	}
}

func TestAgentReloadsScheduleWhileIdle(t *testing.T) {
	dir := t.TempDir()
	config, cache, vaultPath := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "cache"), filepath.Join(dir, "vault.json")
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vaultPath, []byte("initialized"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(fmt.Sprintf("host: test\ncache_dir: %q\nlocal_vault: %q\nbackup_interval: 12h\nbackups:\n  - name: test\n    roots:\n      - name: source\n        path: %q\n", cache, vaultPath, dir)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(config, 0600); err != nil {
		t.Fatal(err)
	}
	last := time.Now().Add(-time.Hour)
	if err := saveDaemonState(cache, daemonState{LastSuccess: last}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runDaemon(ctx, config, io.Discard, io.Discard) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("agent failed: %v", err)
		}
	})
	waitFor := func(next time.Time) daemonState {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			state, err := readDaemonState(cache)
			if err != nil {
				t.Fatal(err)
			}
			if state.PID != 0 && state.Next.Equal(next) {
				return state
			}
			if time.Now().After(deadline) {
				t.Fatalf("agent did not apply schedule; next=%v, want %v", state.Next, next)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	started := waitFor(last.Add(12 * time.Hour)).Started
	for _, change := range []struct {
		interval string
		next     time.Time
	}{{"6h", last.Add(6 * time.Hour)}, {"off", time.Time{}}, {"24h", last.Add(24 * time.Hour)}} {
		if err := runDaemonSchedule(config, []string{"--backup", change.interval}, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		state, err := ReadDesktopPlan(config)
		if err != nil || !state.AgentRunning || !state.NextBackup.Equal(change.next) {
			t.Fatalf("desktop shows stale schedule after %s: %v, %v", change.interval, state.NextBackup, err)
		}
		if got := waitFor(change.next).Started; !got.Equal(started) {
			t.Fatal("agent restarted after changing the schedule")
		}
	}
}

func TestScheduledBackupStatusShowsRetry(t *testing.T) {
	now := time.Date(2026, 12, 11, 9, 33, 0, 0, time.Local)
	last := now.Add(-6 * time.Minute)
	state := daemonState{PID: 1, LastSuccess: last, LastAttempt: now.Add(-time.Minute), Next: last.Add(6 * time.Hour)}
	for _, cadence := range []string{"6h", "daily"} {
		config := Config{BackupInterval: cadence, BackupTime: "02:15"}
		next, retry := scheduledBackupStatus(now, state, config)
		if !retry || !next.Equal(now.Add(14*time.Minute)) {
			t.Fatalf("%s: retry=%v next=%v", cadence, retry, next)
		}
	}
	state.LastCancelled = now
	if next, retry := scheduledBackupStatus(now, state, Config{BackupInterval: "6h"}); retry || !next.Equal(now.Add(6*time.Hour)) {
		t.Fatalf("cancelled backup remained a retry: retry=%v next=%v", retry, next)
	}
	finished := now.Add(time.Second)
	recordDaemonDeferral(&state, "backup", finished, "repository in use")
	if state.LastError != "" || state.BackupDeferred == "" {
		t.Fatalf("contention was recorded as a failure: %+v", state)
	}
	if next, retry := scheduledBackupStatus(finished, state, Config{BackupInterval: "6h"}); !retry || !next.Equal(finished.Add(daemonRetry)) {
		t.Fatalf("contention did not schedule a retry: retry=%v next=%v", retry, next)
	}
}

func TestAgentDetectsExecutableReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.exe")
	if err := os.WriteFile(path, []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	initial := agentBinaryInfo(path)
	if initial == nil || agentBinaryReplaced(path, initial) {
		t.Fatal("original executable identity was not retained")
	}
	if err := os.Rename(path, path+".previous"); err != nil {
		t.Fatal(err)
	}
	if agentBinaryReplaced(path, initial) {
		t.Fatal("temporary absence during the swap should not trigger restart")
	}
	if err := os.WriteFile(path, []byte("two"), 0600); err != nil {
		t.Fatal(err)
	}
	if !agentBinaryReplaced(path, initial) {
		t.Fatal("replacement executable was not detected")
	}
}

func TestAgentMaintenanceOnlyConfiguration(t *testing.T) {
	if err := validateAgentTasks(Config{BackupInterval: "off", VerifyInterval: "24h"}); err != nil {
		t.Fatalf("verification-only agent rejected: %v", err)
	}
	if err := validateAgentTasks(Config{BackupInterval: "off", PruneInterval: "7d"}); err != nil {
		t.Fatalf("retention-only agent rejected: %v", err)
	}
	if err := validateAgentTasks(Config{BackupInterval: "off"}); err != nil {
		t.Fatalf("an idle agent cannot wait for scheduling to resume: %v", err)
	}
	if err := validateAgentTasks(Config{}); err == nil {
		t.Fatal("scheduled backup without a source was accepted")
	}
}

func TestAgentRunsScheduledVerifyAndPrune(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	if err := os.Mkdir(path("source"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path("source/note.txt"), []byte("retained snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path("secret"), key, 0600); err != nil {
		t.Fatal(err)
	}
	if err := vault.Keygen(path("private"), path("public")); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("host: agent-test\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\nbackup_interval: off\nverify_interval: 1m\nprune_interval: 1m\nrestore_drill: full\nbackups:\n  - path: %q\n", path("repo"), path("cache"), path("vault"), path("secret"), path("public"), path("source"))
	if err := os.WriteFile(path("config.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"secret", "config.yaml"} {
		if err := privatefile.Restrict(path(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var log bytes.Buffer
	run := func(ctx context.Context, args ...string) error {
		return Run(ctx, append([]string{"--config", path("config.yaml")}, args...), io.Discard, &log)
	}
	if err := run(t.Context(), "init"); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), "backup", "--all"); err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(-time.Second)
	state := daemonState{Verify: taskState{Next: due, Period: "1m"}, Prune: taskState{Next: due, Period: "1m"}}
	if err := saveDaemonState(path("cache"), state); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, "agent", "run") }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("agent shutdown: %v", err)
			}
			if !strings.Contains(log.String(), "Restore test passed") || !strings.Contains(log.String(), "Restore drill passed") {
				t.Errorf("scheduled restore test was not reported: %s", log.String())
			}
		case <-time.After(5 * time.Second):
			t.Error("agent did not stop")
		}
	}()
	deadline := time.After(10 * time.Second)
	for {
		current, err := readDaemonState(path("cache"))
		if err != nil {
			t.Fatal(err)
		}
		if !current.Verify.LastSuccess.IsZero() && !current.Prune.LastSuccess.IsZero() {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("agent exited before maintenance: %v", err)
		case <-deadline:
			t.Fatalf("maintenance did not complete: verify=%s prune=%s errors=%q/%q", current.Verify.LastSuccess, current.Prune.LastSuccess, current.Verify.LastError, current.Prune.LastError)
		case <-time.After(20 * time.Millisecond):
		}
	}
	var snapshots bytes.Buffer
	if err := Run(t.Context(), []string{"--config", path("config.yaml"), "snapshots"}, &snapshots, io.Discard); err != nil || snapshots.Len() == 0 {
		t.Fatalf("prune lost the retained snapshot: %v", err)
	}
}

func TestCaptureAgeAfterRestart(t *testing.T) {
	for _, manual := range []bool{false, true} {
		dir := t.TempDir()
		now := time.Now().UTC()
		var captured time.Time
		ctx := context.WithValue(t.Context(), captureKey{}, &captured)
		recordCapture(ctx, now.Add(-72*time.Hour))
		recordCapture(ctx, now.Add(-time.Hour))
		var state daemonState
		if manual {
			if e := saveManualCapture(dir, now, captured); e != nil {
				t.Fatal(e)
			}
			state = state.withManualBackup(dir)
		} else {
			state.LastSuccess = now
			state.complete(now, captured)
			if e := saveDaemonState(dir, state); e != nil {
				t.Fatal(e)
			}
			var e error
			state, e = readDaemonState(dir)
			if e != nil {
				t.Fatal(e)
			}
		}
		if !state.LastSuccess.Equal(now) || !state.LastComplete.Equal(captured) || !ProtectionOverdue(now, "daily", "48h", state.LastComplete, time.Time{}) {
			t.Fatal(state)
		}
	}
}

func TestCleanupDoesNotMaskRecovery(t *testing.T) {
	for _, c := range []Config{{RestoreDrill: "sample", CheckRecoveryPhrase: true}, {RestoreDrill: "full"}, {RestoreDrill: "sample"}} {
		var state daemonState
		now := time.Now()
		state.recordCleanup(c, now)
		if !state.Prune.LastSuccess.Equal(now) || state.Verify.LastSuccess.IsZero() != (c.CheckRecoveryPhrase || c.RestoreDrill != "sample") {
			t.Fatal(c)
		}
		state.Verify = taskState{LastError: "failed"}
		state.recordCleanup(c, now)
		if state.Verify.LastError == "" || !state.Verify.LastSuccess.IsZero() {
			t.Fatal("cleanup masked verification failure")
		}
	}
}

func TestScheduledRepositoryBusyDefersWithoutHidingFailures(t *testing.T) {
	now := time.Now()
	for _, task := range []string{"backup", "verify", "prune"} {
		t.Run(task, func(t *testing.T) {
			state := daemonState{LastError: "backup failed", Verify: taskState{LastError: "verification failed"}, Prune: taskState{LastError: "cleanup failed"}}
			rememberCycle(&state, "backup", now.Add(-time.Hour), now.Add(-time.Minute), nil)
			state.ActiveRun = &fleet.Run{Task: task, At: now}
			err := fmt.Errorf("scheduled task: %w", ErrRepositoryBusy)
			finishScheduledCycle(&state, task, now, now, err)
			recordDaemonDeferral(&state, task, now, "repository in use")
			if len(state.ConsoleEvents) != 1 || state.ConsoleEvents[0].Result != "complete" || state.ActiveRun != nil {
				t.Fatalf("false failure or active run: %+v", state)
			}
			if state.Verify.LastError != "verification failed" || state.LastError != "backup failed" || state.Prune.LastError != "cleanup failed" {
				t.Fatal("deferral erased previous failure")
			}
			if task == "verify" {
				state.recordCleanup(Config{RestoreDrill: "sample"}, now.Add(time.Minute))
				if !state.Verify.LastSuccess.IsZero() || !plannedMaintenance(now, state.Verify, "7d").Next.Equal(now.Add(daemonRetry)) {
					t.Fatal("cleanup replaced retry")
				}
			}
			finishScheduledCycle(&state, task, now, now, errors.New("real failure"))
			if len(state.ConsoleEvents) != 2 || state.ConsoleEvents[1].Result != "failed" {
				t.Fatal("missing failure")
			}
		})
	}
}

func TestBackupWriterCoordination(t *testing.T) {
	dir := t.TempDir()
	scheduled := context.WithValue(t.Context(), scheduledTaskKey{}, true)
	agent, err := daemonLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	if err := saveDaemonState(dir, daemonState{PID: os.Getpid(), Running: "backup"}); err != nil {
		t.Fatal(err)
	}
	if _, err := reserveBackup(t.Context(), dir); !errors.Is(err, ErrRepositoryBusy) || !strings.Contains(err.Error(), "agent is already") {
		t.Fatal(err)
	}
	writer, err := reserveBackup(scheduled, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	for _, ctx := range []context.Context{t.Context(), scheduled} {
		if _, err := reserveBackup(ctx, dir); !errors.Is(err, ErrRepositoryBusy) {
			t.Fatal(err)
		}
	}
	other, err := reserveBackup(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other.Close()
	writer.Close()
	agent.Close()
	// Stale status and the leftover lock file do not block a future backup.
	next, err := reserveBackup(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
}

func TestDuplicatePathBackupStopsBeforeScan(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	config := filepath.Join(dir, "config.yaml")
	source := filepath.Join(dir, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	original := []byte(fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nbackups: [{name: docs, path: %q, alias: docs}]\n", filepath.Join(dir, "remote"), cache, source))
	if err := os.WriteFile(config, original, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := reserveBackup(t.Context(), cache)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var log bytes.Buffer
	args := []string{"--config", config, "backup", "files", "--path", source}
	if err = Run(t.Context(), args, io.Discard, &log); !errors.Is(err, ErrRepositoryBusy) || strings.Contains(log.String(), "Indexing") {
		t.Fatal(err, log.String())
	}
	f.Close()
	// A running pre-upgrade agent only has daemon.lock and its persisted state.
	agent, err := daemonLock(cache)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	if err := saveDaemonState(cache, daemonState{PID: os.Getpid(), Running: "backup"}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range [][]string{args, {"--config", config, "backup", "--all"}, {"--config", config, "backup", "docs"}} {
		log.Reset()
		err = Run(t.Context(), cmd, io.Discard, &log)
		if !errors.Is(err, ErrRepositoryBusy) || !strings.Contains(err.Error(), "agent is already") || strings.Contains(err.Error(), "repository locked") || strings.Contains(log.String(), "Checking repository") || strings.Contains(log.String(), "Indexing") {
			t.Fatalf("%v: %v %s", cmd, err, log.String())
		}
	}
	if data, e := os.ReadFile(config); e != nil || !bytes.Equal(data, original) {
		t.Fatal("changed config", e)
	}
	if err = Run(t.Context(), append(args, "--dry-run"), io.Discard, &log); err != nil {
		t.Fatal(err)
	}
}
