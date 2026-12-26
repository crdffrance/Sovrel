package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/model"
)

func TestRetrySeriesPersistsAndCaps(t *testing.T) {
	now := time.Now().UTC()
	s := daemonState{LastError: "raw local message"}
	for i, minutes := range []int{15, 30, 60, 120, 120} {
		s.LastAttempt = now.Add(time.Duration(i) * time.Hour)
		s.Retry.record("network", s.LastAttempt)
		s.Next = plannedBackup(s.LastAttempt, s, Config{BackupInterval: "6h"})
		if s.Next.Sub(s.LastAttempt) != time.Duration(minutes)*time.Minute {
			t.Fatalf("%d: %v", i, s.Next)
		}
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		s = daemonState{}
		if err = json.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		r := s.retryStatus()
		if r == nil || r.Attempts != i+1 || !r.Since.Equal(now) || !r.Next.Equal(s.Next) {
			t.Fatalf("%+v", r)
		}
		b, _ = json.Marshal(r)
		if strings.Contains(string(b), "raw local") {
			t.Fatal("unfiltered error")
		}
	}
	s.Retry.record("space", s.LastAttempt)
	if s.Retry.Attempts != 1 || s.Retry.delay() != daemonRetry {
		t.Fatal(s.Retry)
	}
	s.Running = "backup"
	if s.retryStatus() != nil {
		t.Fatal("advertised a running job as waiting")
	}
	s.Running = ""
	s.Retry.Reason = "/private/path"
	if s.retryStatus() != nil {
		t.Fatal("unfiltered diagnostic")
	}
	s.Retry.record("dns", now)
	r := &fleet.Report{Plans: []fleet.Status{{Live: &fleet.LiveStatus{Ops: &fleet.Operations{Retry: s.retryStatus(), Terminal: true}}}}}
	if !stripRetries(r) || stripRetries(r) || !r.Plans[0].Live.Ops.Terminal {
		t.Fatal("compatibility fallback")
	}
}

func TestRetryDestinationReturn(t *testing.T) {
	now := time.Now()
	c := Config{BackupInterval: "6h", VerifyInterval: "7d", PruneInterval: "7d", CleanupPaused: true}
	c.Repository.LocalPath = filepath.Join(t.TempDir(), "absent")
	c.Repository.Prefix = "path/prefix"
	s := daemonState{LastAttempt: now, LastError: "failed"}
	s.Retry.record("destination", now)
	s.Verify.Retry.record("header", now)
	s.Prune.Retry.record("header", now)
	c.PauseUntil = now.Add(time.Hour)
	s.wakeDestination(c, now)
	if s.Retry.Absent {
		t.Fatal("paused plan was probed")
	}
	c.PauseUntil = time.Time{}
	s.wakeDestination(c, now)
	if !s.Retry.Absent || !s.Verify.Retry.Absent || s.Prune.Retry.Absent {
		t.Fatal("failed tasks not tracked independently")
	}
	if _, err := os.Stat(c.Repository.LocalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("probe created a missing volume")
	}
	marker := filepath.Join(c.Repository.LocalPath, c.Repository.Prefix, "repo", "recovery-v1")
	if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
		t.Fatal(err)
	}
	s.wakeDestination(c, now)
	if s.Retry.Returned {
		t.Fatal("empty volume treated as a repository")
	}
	if err := os.WriteFile(marker, []byte("presence is a hint only"), 0600); err != nil {
		t.Fatal(err)
	}
	c.CleanupPaused = false
	s.wakeDestination(c, now)
	if !s.Retry.Returned || !s.Verify.Retry.Returned || s.Prune.Retry.Returned || plannedBackup(now, s, c).After(now) {
		t.Fatal("incorrect wake-up")
	}
	s.Retry.record("destination", now)
	s.wakeDestination(c, now)
	if s.Retry.Returned || s.Retry.delay() != 30*time.Minute {
		t.Fatal("repeated wake without an absence")
	}
	c.BackupInterval = "off"
	if !plannedBackup(now, s, c).IsZero() {
		t.Fatal("disabled task restarted")
	}
}

func TestRetryResourceCategories(t *testing.T) {
	dir := t.TempDir()
	c := Config{Jobs: []model.Job{{Name: "tree", Roots: []model.Root{{Path: dir}}}, {Name: "db", Database: &model.Database{}}}}
	if isSQLJob(c, "tree") || isSQLJob(c, "unknown") || !isSQLJob(c, "db") || drillMillis(time.Nanosecond) != 1 || drillMillis(0) != 0 {
		t.Fatal("misleading proof")
	}
	for _, item := range []struct {
		err  error
		want string
	}{
		{&os.PathError{Path: filepath.Join(dir, "missing"), Err: os.ErrNotExist}, "source"},
		{&os.PathError{Path: dir + "2", Err: os.ErrNotExist}, "missing"},
		{identifyMissing(os.ErrNotExist, "vault"), "vault"},
		{identifyMissing(os.ErrPermission, "vault"), "denied"},
	} {
		if got := scheduledCause(c, fmt.Errorf("outer: %w", item.err)); got != item.want {
			t.Errorf("%s != %s", got, item.want)
		}
	}
}

func TestTransferMetricsFreshness(t *testing.T) {
	now := time.Now()
	p := OperationProgress{Phase: PhaseBackup, forecast: &fleet.Forecast{}, estimatedFiles: 50, fileSeconds: 11, networkBackoff: true,
		Stats: model.Stats{FileStart: 100, FileSize: 1000, ProcessedBytes: 500, PendingPackBytes: 600, VerifiedBytes: 45, PackWait: 20 * time.Second, IOPressure: true, MemoryPressure: true}}
	m := fileMetrics(p)
	if m == nil || !m.Valid() || m.EstimatedFiles != 50 || m.CurrentBytes != 400 || m.FileETA != 11 || !m.NetworkBackoff || m.WaitingSeconds != 20 {
		t.Fatal(m)
	}
	a := AgentBackupProgress{Phase: PhaseBackup, Forecast: p.forecast, ForecastAt: now, FileMetrics: m}
	old := a.fileMetricsAt(now.Add(transferIdleTimeout))
	if old.NetworkBackoff || old.MemoryPressure || old.IOPressure || old.WaitingSeconds != 0 || old.FileETA != 0 || old.CheckedBytes != 45 || !m.NetworkBackoff {
		t.Fatal(old)
	}
	p.Stats.ProcessedBytes = 1100
	if fileMetrics(p).FileETA != 0 {
		t.Fatal("ETA after end of file")
	}
}

func TestIdleStateWriteCoalescing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows always refreshes native permissions")
	}
	dir := t.TempDir()
	path := daemonStatePath(dir)
	s := daemonState{LastError: "a"}
	save := func(at time.Time) os.FileInfo {
		t.Helper()
		if err := savePolledState(dir, s, at); err != nil {
			t.Fatal(err)
		}
		st, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	original := save(time.Now())
	for i := range 15 {
		if !os.SameFile(original, save(original.ModTime().Add(time.Duration(i)*2*time.Second))) {
			t.Fatal("unnecessary durable write")
		}
	}
	refreshed := save(original.ModTime().Add(time.Second * 30))
	if os.SameFile(original, refreshed) {
		t.Fatal("idle heartbeat not refreshed")
	}
	s.LastError = "b"
	if os.SameFile(refreshed, save(refreshed.ModTime())) {
		t.Fatal("lost equal-length transition")
	}
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if save(time.Now()).Mode().Perm()&0022 != 0 {
		t.Fatal("incorrect permissions retained")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	save(time.Now())
	s.Running = "backup"
	active := save(time.Now())
	if os.SameFile(active, save(active.ModTime())) {
		t.Fatal("active record not refreshed")
	}
}
