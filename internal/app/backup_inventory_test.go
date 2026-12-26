package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func TestInventorySurvivesInterrupt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fresh bool
		at    OperationPhase
	}{
		{"before-first-walk", false, PhaseBackup},
		{"after-explicit-scan", true, PhaseBackup},
		{"before-publication", false, PhaseCommit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, _, _ := folderFixture(t, "default")
			src := t.TempDir()
			if err := os.WriteFile(filepath.Join(src, "note"), []byte("hello"), 0600); err != nil {
				t.Fatal(err)
			}
			folderCommand(t, config, "init")
			folderCommand(t, config, "source", "add", src)
			args := []string{"--config", config, "backup", "--all"}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx = WithOperationProgress(ctx, func(e OperationProgress) {
				if e.Phase == tc.at {
					cancel()
				}
			})
			var out, log bytes.Buffer
			first := args
			if tc.fresh {
				first = append(first, "--estimate")
			}
			err := Run(ctx, first, &out, &log)
			if !errors.Is(err, context.Canceled) || out.Len() != 0 || strings.Contains(log.String(), "Snapshot saved:") {
				t.Fatalf("cancel: %v / %s / %s", err, out.String(), log.String())
			}
			for attempt := 0; attempt < 2; attempt++ {
				out.Reset()
				log.Reset()
				if err := Run(t.Context(), args, &out, &log); err != nil {
					t.Fatalf("retry %d: %v %s", attempt, err, log.String())
				}
				var report struct {
					Snapshot string
					Stats    model.Stats
				}
				if json.Unmarshal(out.Bytes(), &report) != nil || report.Snapshot == "" || report.Stats.Files != 1 {
					t.Fatal(out.String())
				}
				rebuild := tc.at == PhaseBackup && !tc.fresh && attempt == 0
				if strings.Contains(log.String(), "Counting files in the background") != rebuild || strings.Contains(log.String(), "Indexing sources for") {
					t.Fatal(log.String())
				}
				if !rebuild && (!strings.Contains(log.String(), "Using previous inventory") || !strings.Contains(log.String(), "/ ~5 B")) {
					t.Fatal(log.String())
				}
				if attempt == 1 && report.Stats.ReusedBytes != 5 {
					t.Fatal(report.Stats)
				}
			}
		})
	}
}

func TestInventoryRebuildAndScope(t *testing.T) {
	src, cache := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "data"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	job := model.Job{Name: "test", Roots: []model.Root{{Name: "src", Path: src}}}
	opt := model.Options{CacheDir: cache, Host: "unit", Workers: 2}
	log := newRunLog(io.Discard)
	inv := newFileInventory(cache, job, opt, log)
	p := newBackupProgress(io.Discard, job.Name, 0, 0)
	log.progress = p
	stop := inv.rebuild(t.Context(), opt, job, p)
	defer stop()
	deadline := time.Now().Add(5 * time.Second)
	for {
		log.mu.Lock()
		p.update(model.Stats{})
		ready := p.bytes == 5 && p.files == 1 && p.approx
		log.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background inventory did not reach running job")
		}
		time.Sleep(time.Millisecond)
	}
	stop()
	if err := os.Rename(src, src+"-gone"); err != nil {
		t.Fatal(err)
	}
	defer os.Rename(src+"-gone", src)
	if e := inv.prepare(t.Context(), opt, job, true); e.Bytes != 5 || e.Files != 1 {
		t.Fatalf("failed refresh lost good counts: %+v", e)
	}
	job.Roots[0].Exclude = []string{"data"}
	next := newFileInventory(cache, job, opt, log)
	if e := next.prepare(t.Context(), opt, job, false); e.Bytes != 0 || e.Files != 0 {
		t.Fatal("reused old selection", e)
	}
	if e := readEstimate(cache, job.Name); !e.Pending || e.Scope != next.scope {
		t.Fatal(e)
	}
}

func TestInventoryLegacyAndInvalid(t *testing.T) {
	cache := t.TempDir()
	path := progressEstimatePath(cache, "test")
	for _, bad := range []string{"{", `{"files":-1,"bytes":42}`, `{"pending":true,"files":1,"bytes":2}`, strings.Repeat("x", 1025)} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if got := readEstimate(cache, "test"); got != (progressEstimate{}) {
			t.Fatal(got)
		}
	}
	if err := os.WriteFile(path, []byte(`{"files":12,"bytes":1234,"elapsed_ns":42}`), 0600); err != nil {
		t.Fatal(err)
	}
	j := model.Job{Name: "test"}
	opt := model.Options{}
	if got := newFileInventory(cache, j, opt, newRunLog(io.Discard)).prepare(t.Context(), opt, j, false); got.Files != 12 || got.Bytes != 1234 {
		t.Fatal(got)
	}
}

func TestInventoryMigrationFromOlderCLI(t *testing.T) {
	path, _, _ := folderFixture(t, "default")
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "data"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	folderCommand(t, path, "init")
	folderCommand(t, path, "source", "add", src)
	c, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	_, old := startCLIReport(context.WithValue(t.Context(), cliInvocation{}, true), path, path, c, "backup", c.Jobs, newRunLog(io.Discard))
	if old == nil {
		t.Fatal("missing reporter")
	}
	old.finish(context.Canceled)
	// The previous run might have shared the cache with another CLI command.
	if err = os.Rename(old.path, cliSlot(c.CacheDir, 1)+".json"); err != nil {
		t.Fatal(err)
	}
	// pre-0.4.14 has no progress file. A fresh metadata walk must not
	// block the retry or treat old processed bytes as a complete estimate.
	if got := folderCommand(t, path, "backup", "--all"); !strings.Contains(got, "Counting files in the background") || !strings.Contains(got, "Snapshot saved:") {
		t.Fatal(got)
	}
	if got := folderCommand(t, path, "backup", "--all"); !strings.Contains(got, "Using previous inventory") || strings.Contains(got, "Counting files in the background") {
		t.Fatal(got)
	}
}

func TestLocalStatusWithoutDestination(t *testing.T) {
	path, _, _ := folderFixture(t, "default")
	c, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(c.CacheDir, 0700); err != nil {
		t.Fatal(err)
	}
	got := folderCommand(t, path, "status", "--local")
	if !strings.Contains(got, "repository_checked=false") || !strings.Contains(got, "daemon=") {
		t.Fatal(got)
	}
	if _, err := os.Stat(c.Repository.LocalPath); !os.IsNotExist(err) {
		t.Fatal("opened destination", err)
	}
	if err := RunCLI(t.Context(), []string{"--config", path, "status"}, io.Discard, io.Discard); err == nil {
		t.Fatal("live status must fail")
	}
}

// The same directory can shrink or grow between a cached estimate and
// the actual walk. The last transfer sample must describe the files in
// this run, even if it follows another sample inside the rate limit.
func TestInventoryChangedTree(t *testing.T) {
	config, _, _ := folderFixture(t, "default")
	src := t.TempDir()
	folderCommand(t, config, "init")
	folderCommand(t, config, "source", "add", src)
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(src, name), []byte("hello"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("one")
	write("two")
	folderCommand(t, config, "backup", "--all")
	check := func(want int64) {
		t.Helper()
		var latest OperationProgress
		var committing bool
		ctx := WithOperationProgress(t.Context(), func(e OperationProgress) {
			switch e.Phase {
			case PhaseBackup:
				if committing {
					t.Error("late transfer sample")
				}
				latest = e
			case PhaseCommit:
				committing = true
			}
		})
		var out, log bytes.Buffer
		if err := Run(ctx, []string{"--config", config, "backup", "--all"}, &out, &log); err != nil {
			t.Fatal(err, log.String())
		}
		m := fileMetrics(latest)
		if !committing || m == nil || m.EstimatedFiles != want || latest.Stats.Files != want ||
			latest.Total != want*5 || latest.Done != latest.Total || latest.forecast.ETASeconds != 0 {
			t.Fatalf("want %d: last transfer %+v, metrics %+v, log %s", want, latest, m, log.String())
		}
		if !strings.Contains(log.String(), "previous estimate:") || !strings.Contains(log.String(), "Snapshot saved:") {
			t.Fatal(log.String())
		}
		var report struct {
			Snapshot string
			Stats    model.Stats
		}
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.Snapshot == "" ||
			report.Stats.Files != want || report.Stats.NewBytes+report.Stats.ReusedBytes != 5*want {
			t.Fatal(err, out.String())
		}
	}
	if err := os.Remove(filepath.Join(src, "two")); err != nil {
		t.Fatal(err)
	}
	check(1)
	write("two")
	write("three")
	check(3)
}

func TestInventoryFinalProjection(t *testing.T) {
	now := time.Now()
	for _, st := range []model.Stats{
		{Files: 28000000, ProcessedBytes: 240 << 30, PendingChunks: 200, PendingPackBytes: 1048576},
		{Files: 47000000, ProcessedBytes: 590 << 30},
		{},
		{Files: 120, ProcessedBytes: 500, SkippedSourceEntries: 1},
		{Files: 99, ProcessedBytes: 700, SkippedLockedFiles: 1},
	} {
		p := newBackupProgress(io.Discard, "test", 44000000, 512<<30)
		p.single, p.approx = true, true
		p.start = now.Add(-time.Hour)
		p.forecast = backupForecast{at: now, perSecond: 1000, byFiles: true}
		partial := st.SkippedSourceEntries+st.SkippedLockedFiles > 0
		changed := p.finishWalk(st)
		if changed == partial || !p.scanned {
			t.Fatal("wrong reconciliation", st)
		}
		if partial && (p.files != 44000000 || p.bytes != 512<<30 || !p.approx) {
			t.Fatal("lost complete reference", st)
		}
		if !partial && (p.files != st.Files || p.bytes != st.ProcessedBytes || p.approx) {
			t.Fatal("lost actual totals", st)
		}
		if f := p.project(st, now); f.ETASeconds != 0 {
			t.Fatal("stale ETA", f)
		}
		if pc, label := p.projection(st, now); pc >= 100 || strings.Contains(label, "100%") || strings.Contains(label, "estimate exceeded") {
			t.Fatal(pc, label)
		}
	}
}
