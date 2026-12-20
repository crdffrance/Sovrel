package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

func TestConsoleInventoryProjection(t *testing.T) {
	secret := "NEVER-EXPOSE"
	c := Config{CacheDir: t.TempDir(), Repository: store.Config{Bucket: secret, Endpoint: secret, SecretAccessKey: secret}, Replica: &store.Config{LocalPath: secret}, Retention: &maint.RetentionTiers{Daily: 7, Weekly: 4, Monthly: 12}, Jobs: []model.Job{{Path: secret, Name: secret}, {Database: &model.Database{Engine: "postgresql", Name: secret, DefaultsFile: secret}}}}
	p := fleet.Status{Inventory: consoleInventory(c)}
	if i := p.Inventory; i.PostgreSQL != 1 || i.Files != 1 || i.Storage != "S3" || i.Replica != "local" || i.Monthly != 12 {
		t.Fatal("inventory projection")
	}
	var state daemonState
	now := time.Now()
	for n := 0; n < 20; n++ {
		state.recordConsolePoint(OperationProgress{Job: secret, sourceKind: "files", Snapshot: model.Snapshot{ID: strings.Repeat("b", 64), Created: now, ChangeAlert: secret, Job: secret, Host: secret, SkippedSourcePaths: []string{secret}}, Stats: model.Stats{CurrentPath: secret, Files: 2, ProcessedBytes: 500}})
	}
	rememberCycle(&state, "backup", now, now.Add(time.Second), nil)
	p.Events = state.ConsoleEvents
	e := p.Events[0]
	if e.PointCount != 20 || len(e.Points) != fleet.MaxPoints || !e.Points[0].Alert || e.Points[0].Bytes != 500 {
		t.Fatal("incorrect snapshot projection")
	}
	raw, err := json.Marshal(p)
	if err != nil || strings.Contains(string(raw), secret) {
		t.Fatal("unexpected private data")
	}
	var r fleet.Report
	for n := 0; n < 64; n++ {
		cp := p
		cp.Events = nil
		for j := 0; j < 16; j++ {
			cp.Events = append(cp.Events, e)
		}
		r.Plans = append(r.Plans, cp)
	}
	boundConsoleReport(&r)
	raw, err = json.Marshal(r)
	if err != nil || len(raw) > 1<<20 || len(r.Plans[0].Events[0].Points) > 0 || len(p.Events[0].Points) != fleet.MaxPoints {
		t.Fatal("heartbeat exceeded cap or local state altered")
	}
}

func TestConsoleLatestPartialCounters(t *testing.T) {
	dir := t.TempDir()
	file := dir + "/agent.yaml"
	c := Config{CacheDir: dir, Jobs: []model.Job{{Name: "files", Path: dir}}}
	m := managedPlan{Plan: "default", Active: fleet.Settings{Backup: "daily"}}
	a := connection{ID: "test", ObserveOnly: true}
	now := time.Now()
	old := now.Add(-time.Hour)
	if err := saveDaemonState(dir, daemonState{PID: 1, LastPartial: old, LastSuccess: old, SkippedSourceEntries: 7}); err != nil {
		t.Fatal(err)
	}
	if err := saveManualPartial(dir, now, PartialBackupError{SkippedSourceEntries: 1}); err != nil {
		t.Fatal(err)
	}
	p, err := collectStatus(file, file, c, m, a)
	if err != nil || p.Live == nil || p.Live.Ops == nil || p.Issue != "partial" || p.Live.Ops.Skipped != 1 || !p.LastPartial.Equal(now) {
		t.Fatal("different manual result and counters", err)
	}
	if err := saveManualBackup(dir, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	p, err = collectStatus(file, file, c, m, a)
	if err != nil || p.Live == nil || p.Live.Ops == nil || p.Issue == "partial" || p.Live.Ops.Skipped != 0 {
		t.Fatal("stale omission count", err)
	}
}

func TestPartialCauseSurvivesManualAndScheduledReport(t *testing.T) {
	for _, tc := range []struct {
		p    PartialBackupError
		want string
	}{
		{PartialBackupError{SkippedSourceEntries: 1, Transient: 1}, "info"},
		{PartialBackupError{SkippedLockedFiles: 1, SkippedSourceEntries: 1, Transient: 1}, "locked"},
		{PartialBackupError{SkippedLockedFiles: 1, SkippedSourceEntries: 2, Transient: 1, Denied: 1}, "access"},
		{PartialBackupError{SkippedSourceEntries: 2, Transient: 1}, "other"},
	} {
		dir := t.TempDir()
		now := time.Now()
		if err := saveManualPartial(dir, now, tc.p); err != nil {
			t.Fatal(err)
		}
		s := daemonState{}.withManualBackup(dir)
		if s.Omission != tc.want || !s.LastComplete.IsZero() {
			t.Fatal(tc, s.Omission)
		}
		rememberCycle(&s, "backup", now, now.Add(time.Minute), tc.p)
		if e := s.ConsoleEvents[0]; e.Result != "partial" || e.Omission != tc.want {
			t.Fatal(tc, e)
		}
	}
}
