package app

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/privatefile"
)

func TestProtectionAgeLimit(t *testing.T) {
	for _, test := range []struct {
		backup, configured string
		want               time.Duration
	}{
		{"daily", "", 48 * time.Hour},
		{"6h", "auto", 12 * time.Hour},
		{"off", "auto", 0},
		{"off", "7d", 7 * 24 * time.Hour},
		{"6h", "off", 0},
	} {
		if got := ProtectionAgeLimit(test.backup, test.configured); got != test.want {
			t.Errorf("%q, %q: got %s, want %s", test.backup, test.configured, got, test.want)
		}
	}
}

func TestProtectionAgeScheduleIsSaved(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "config.yaml")
	if err := os.WriteFile(file, []byte("host: test\ncache_dir: "+filepath.Join(root, "cache")+"\nbackup_interval: 6h\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(file, 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runDaemonSchedule(file, []string{"--protection-max-age", "7d"}, &output, &output); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(file)
	if err != nil || c.ProtectionMaxAge != "7d" {
		t.Fatalf("schedule: %q, %v", c.ProtectionMaxAge, err)
	}
}

func TestProtectionHistorySurvivesPartialBackup(t *testing.T) {
	cache := t.TempDir()
	now := time.Now()
	old := now.Add(-15 * time.Hour)
	if err := saveDaemonState(cache, daemonState{LastComplete: old, LastSuccess: now, SkippedLockedFiles: 1}); err != nil {
		t.Fatal(err)
	}
	s, err := readDaemonState(cache)
	if err != nil || !s.LastComplete.Equal(old) || !s.LastPartial.Equal(now) {
		t.Fatal(s, err)
	}
	if !ProtectionOverdue(now, "6h", "auto", s.LastComplete, now) || !ProtectionOverdue(now, "6h", "auto", time.Time{}, old) {
		t.Fatal("partial or missing first backup hid overdue protection")
	}
	if err := saveManualBackup(cache, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	s = s.withManualBackup(cache)
	if !s.LastComplete.Equal(now.Add(-time.Hour)) || s.SkippedLockedFiles != 1 {
		t.Fatal("manual history was lost", s)
	}
	if err := saveManualPartial(cache, now, PartialBackupError{SkippedSourceEntries: 2}); err != nil {
		t.Fatal(err)
	}
	s = daemonState{}.withManualBackup(cache)
	if !s.LastComplete.Equal(now.Add(-time.Hour)) || !s.LastPartial.Equal(now) || s.SkippedSourceEntries != 2 {
		t.Fatal(s)
	}
}

func TestManualPartialPreservesAgentCadence(t *testing.T) {
	cache := t.TempDir()
	now := time.Now()
	if err := saveManualPartial(cache, now, PartialBackupError{SkippedLockedFiles: 1}); err != nil {
		t.Fatal(err)
	}
	c := Config{BackupInterval: "1h"}
	state := daemonState{}.withManualBackup(cache)
	if plannedBackup(now, state, c).After(now) {
		t.Fatal("manual partial postponed initial scheduled backup")
	}
	last := now.Add(-40 * time.Minute)
	state = daemonState{LastSuccess: last, LastPartial: last}.withManualBackup(cache)
	if next := plannedBackup(now, state, c); !next.Equal(last.Add(time.Hour)) {
		t.Fatal(next)
	}
	if err := saveManualBackup(cache, now.Add(-25*time.Minute)); err != nil {
		t.Fatal(err)
	}
	state = daemonState{LastSuccess: last}.withManualBackup(cache)
	if next := plannedBackup(now, state, c); !next.Equal(now.Add(35 * time.Minute)) {
		t.Fatal(next)
	}
	if state.SkippedLockedFiles != 1 || !state.LastPartial.Equal(now) {
		t.Fatal("lost partial warning")
	}
}
