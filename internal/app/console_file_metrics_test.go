package app

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/model"
)

func TestFileMetricsLive(t *testing.T) {
	ctx, base, c := manualFixture(t)
	a, err := readConnection(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(c.CacheDir, 0700); err != nil {
		t.Fatal(err)
	}
	progress := OperationProgress{Job: "confidential", Phase: PhaseBackup, Done: 800, forecast: &fleet.Forecast{Done: 800, NewBytes: 30},
		Stats: model.Stats{CurrentPath: "private-path", Files: 12, CacheHitFiles: 8, SourceReadFiles: 3, DiskBusyPercent: 68,
			ReusedBytes: 770, ReadBytes: 120, UploadedBytes: 10, MetadataBytes: 23}}
	check := func(p fleet.Status) {
		t.Helper()
		data, err := json.Marshal(p)
		if err != nil || bytes.Contains(data, []byte("private-path")) {
			t.Fatal("source file leaked", err)
		}
		if p.Live == nil || p.Live.Ops == nil || p.Live.Ops.FileMetrics == nil {
			t.Fatal("file telemetry missing")
		}
		ops := p.Live.Ops
		if ops.Reused != 770 || ops.Forecast == nil || ops.Forecast.NewBytes != 30 || *ops.FileMetrics != (fleet.FileMetrics{
			CacheHitFiles: 8, SourceReadFiles: 3, DiskBusyPercent: 68, ReadBytes: 120, MetadataBytes: 23}) {
			t.Fatalf("wrong counters: %s", data)
		}
	}

	var s daemonState
	s.Running = "backup"
	reportOperation(observeDaemonBackup(ctx, c.CacheDir, &s, newRunLog(io.Discard)), progress)
	saved, err := readDaemonState(c.CacheDir)
	if err != nil || saved.BackupProgress == nil {
		t.Fatal("missing scheduled progress", err)
	}
	op := saved.BackupProgress.Operation()
	if op.Stats.SourceReadFiles != 3 || op.Stats.CacheHitFiles != 8 || op.Stats.ReadBytes != 120 || op.Stats.MetadataBytes != 23 {
		t.Fatalf("incomplete sample: %+v", op)
	}
	scheduled := fleet.Status{Name: "default", Task: "backup"}
	liveReport(base, a, c, saved, &scheduled)
	check(scheduled)

	run, o := startCLIReport(ctx, base, base, c, "backup", c.Jobs, newRunLog(io.Discard))
	if o == nil {
		t.Fatal("no CLI observer")
	}
	defer o.finish(nil)
	reportOperation(run, progress)
	check(manualProjection(c, "test"))
	reportOperation(run, OperationProgress{Job: "confidential", Phase: PhaseCache})
	if manualProjection(c, "test").Live.Ops.FileMetrics != nil {
		t.Fatal("stale metrics after phase change")
	}
}

func TestFileMetricsFreshness(t *testing.T) {
	now := time.Now()
	b := AgentBackupProgress{Phase: PhaseBackup, ForecastAt: now, Forecast: &fleet.Forecast{}, FileMetrics: &fleet.FileMetrics{ReadBytes: 8, DiskBusyPercent: 100}}
	for _, offset := range []time.Duration{-time.Second, transferIdleTimeout, time.Hour} {
		if m := b.fileMetricsAt(now.Add(offset)); m == nil || m.ReadBytes != 8 || m.DiskBusyPercent != 0 {
			t.Fatal("stale sample", m)
		}
	}
	if b.fileMetricsAt(now).DiskBusyPercent != 100 {
		t.Fatal("sample mutated")
	}
	b.FileMetrics.DiskBusyPercent = 101
	if b.fileMetricsAt(now) != nil {
		t.Fatal("invalid counters included")
	}
	if fileMetrics(OperationProgress{Phase: PhaseBackup}) != nil || fileMetrics(OperationProgress{Phase: PhaseRestore, forecast: &fleet.Forecast{}}) != nil {
		t.Fatal("unexpected file metrics outside file backup")
	}
}
