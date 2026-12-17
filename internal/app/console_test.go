package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/fleet"
)

func TestConsoleBoundaries(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	file := filepath.Join(base, "profile", "config.yaml")
	dir := filepath.Join(base, "data")
	if err := os.MkdirAll(filepath.Join(dir, "photos"), 0700); err != nil {
		t.Fatal(err)
	}
	c := Config{BackupInterval: "daily", BackupTime: "03:10", VerifyInterval: "48h"}
	root, e := allowTree(file, c, dir)
	if e != nil {
		t.Fatal(e)
	}
	m := managedPlan{Binding: binding(c), Plan: "default", Agent: "a", Active: localSettings(c), Roots: map[string]allowedTree{"data": root}}
	settings := fleet.Settings{Backup: "6h", Verify: "24h", DailyTime: "02:00", Folders: []string{"data/photos"}}
	if e = m.validate(file, c, settings); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{"data/..", "data/../secret", "data/./photos", "data//etc", "data", "other/photos", "data/C:\\windows", "data/none", "data/."} {
		v := settings
		v.Folders = []string{bad}
		if m.validate(file, c, v) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, bad := range []string{"off", "1m", "90d", "0", "now", ""} {
		v := settings
		v.Backup = bad
		if m.validate(file, c, v) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	v := settings
	v.Verify = "off"
	if m.validate(file, c, v) == nil {
		t.Error("allowed disabling verification")
	}
	now := time.Now()
	p := fleet.Policy{Agent: "a", Plan: "default", Expires: now.Add(time.Hour), Revision: 1, Settings: settings}
	if e = m.stage(file, c, p, now); e != nil {
		t.Fatal(e)
	}
	if m.stage(file, c, p, now) == nil || m.promote(file, c, "backup", now.Add(-time.Minute), now) || m.Active.Backup != "daily" {
		t.Fatal("replay or immediate activation")
	}
	start := now.Add(time.Minute)
	if !m.promote(file, c, "backup", start, start.Add(time.Minute)) || m.Active.Verify != "48h" || m.Status != "pending" {
		t.Fatal("mixed activation")
	}
	if !m.promote(file, c, "verify", start, start.Add(time.Minute)) || m.Status != "applied" {
		t.Fatal("lost verification")
	}
	midnight := time.Date(2026, 1, 1, 23, 59, 0, 0, time.Local)
	daily := Config{BackupInterval: "daily", BackupTime: "00:01", consoleNotBefore: midnight.Add(time.Hour)}
	if next := plannedBackup(midnight, daemonState{LastSuccess: midnight}, daily); next.Before(daily.consoleNotBefore) {
		t.Fatal("daily schedule allowed an immediate backup")
	}
	if err := os.Rename(filepath.Join(dir, "photos"), filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "photos"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, e = m.sources(file, c, m.Active.Folders, m.IDs); e == nil {
		t.Error("accepted a replaced directory")
	}
	if os.Symlink(base, filepath.Join(dir, "escape")) == nil {
		v := settings
		v.Folders = []string{"data/escape/profile"}
		if m.validate(file, c, v) == nil {
			t.Error("followed symlink")
		}
	}
}
