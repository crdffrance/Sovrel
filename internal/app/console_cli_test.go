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
	"testing/synctest"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
)

func manualFixture(t *testing.T) (context.Context, string, Config) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "config.yaml")
	a := connection{Enrollment: fleet.Enrollment{ID: "test"}, Plans: []string{"default"}, Seed: make([]byte, 32)}
	if err := privateWrite(base+".connection", a); err != nil {
		t.Fatal(err)
	}
	return context.WithValue(context.Background(), cliInvocation{}, true), base, Config{CacheDir: filepath.Join(dir, "cache"), Host: "example", Jobs: []model.Job{{Name: "confidential", Path: filepath.Join(dir, "confidential")}}}
}

func manualProjection(c Config, owner string) fleet.Status {
	p := fleet.Status{Name: "default", Live: &fleet.LiveStatus{Ready: true, Ops: &fleet.Operations{}}}
	mergeCLI(c.CacheDir, owner, &p)
	return p
}

func TestCLIReportManual(t *testing.T) {
	ctx, base, c := manualFixture(t)
	for _, other := range []context.Context{context.Background(), context.WithValue(ctx, scheduledTaskKey{}, true)} {
		if _, x := startCLIReport(other, base, base, c, "backup", c.Jobs, newRunLog(io.Discard)); x != nil {
			t.Fatal("captured non-CLI or daemon")
		}
	}
	if _, x := startCLIReport(ctx, base+".other", base+".other", c, "backup", c.Jobs, newRunLog(io.Discard)); x != nil {
		t.Fatal("captured unpaired")
	}
	ctx, o := startCLIReport(ctx, base, base, c, "backup", c.Jobs, newRunLog(io.Discard))
	if o == nil {
		t.Fatal("missing report")
	}
	id := o.state.traceJobs["confidential"]
	reportOperation(ctx, OperationProgress{Job: "confidential", Phase: PhaseBackup, Total: 100})
	reportOperation(ctx, OperationProgress{Job: "confidential", Phase: PhaseBackup, Done: 42, Total: 100, Stats: model.Stats{UploadedBytes: 23, CurrentPath: "confidential"}})
	p := manualProjection(c, "test")
	if p.Task != "backup" || p.Live.Origin != "cli" || p.Done != 42 || p.Total != 100 || p.Uploaded != 23 || !fleet.JobID(id) || p.Live.Current != id || p.Live.Source != id || p.Live.Ready || !p.Live.Ops.Run.Valid() {
		t.Fatalf("bad live report %+v", p)
	}
	if manualProjection(c, "other").Task != "" {
		t.Fatal("unpaired data")
	}
	p.Task = "verify"
	p.Live.Origin = "local"
	mergeCLI(c.CacheDir, "test", &p)
	if p.Task != "verify" || p.Live.Origin != "local" {
		t.Fatal("replaced automatic run")
	}
	_, other := startCLIReport(ctx, base, base, c, "verify", nil, newRunLog(io.Discard))
	if other == nil || other.path == o.path {
		t.Fatal("concurrent journals")
	}
	other.finish(ErrRepositoryBusy)
	if q := manualProjection(c, "test"); q.Task != "backup" || len(q.Events) != 1 || q.Events[0].Result != "failed" {
		t.Fatalf("busy projection %+v", q)
	}
	snap := strings.Repeat("a", 64)
	reportOperation(ctx, OperationProgress{Job: "confidential", Phase: PhaseSaved, Stats: model.Stats{ProcessedBytes: 100, UploadedBytes: 50}, Snapshot: model.Snapshot{ID: snap, Created: time.Now(), SkippedLockedFiles: 1}, sourceKind: "files"})
	o.finish(PartialBackupError{SkippedLockedFiles: 1})
	p = manualProjection(c, "test")
	if p.Task != "" || len(p.Events) != 2 {
		t.Fatal("not finalized")
	}
	ev := p.Events[0]
	if ev.Origin != "cli" || ev.Result != "partial" || ev.PointCount != 1 || ev.Points[0].ID != snap || ev.Points[0].Skipped != 1 || ev.Uploaded != 50 || !ev.Trace.Valid() {
		t.Fatalf("bad outcome %+v", ev)
	}
	if raw, err := os.ReadFile(o.path); err != nil || strings.Contains(string(raw), "confidential") {
		t.Fatal("unsafe report", err)
	}
	if len(manualProjection(c, "other").Events) != 0 {
		t.Fatal("history crossed identities")
	}
}

func TestCLIReportRestoreAndInterruption(t *testing.T) {
	ctx, base, c := manualFixture(t)
	run, o := startCLIReport(ctx, base, base, c, "restore", nil, newRunLog(io.Discard))
	if o == nil {
		t.Fatal("no restore")
	}
	o.restoreSource("another", "confidential")
	if o.record.Active.Source != "" {
		t.Fatal("foreign job")
	}
	o.restoreSource(c.Host, "confidential")
	reportOperation(run, OperationProgress{Phase: PhaseRestore, BytesDone: 300, BytesTotal: 600, Done: 2, Total: 6})
	p := manualProjection(c, "test")
	if p.Task != "restore" || p.Done != 300 || p.Total != 600 || p.Live.Files != 2 || p.Live.Current == "" || !p.Live.Ops.Run.Valid() {
		t.Fatalf("restore %+v", p)
	}
	o.finish(maint.PartialRestoreError{OmittedMetadata: 1})
	_, k := startCLIReport(ctx, base, base, c, "preview", nil, newRunLog(io.Discard))
	if k == nil {
		t.Fatal("no preview")
	}
	k.feed.finish(context.Canceled)
	<-k.feed.sent
	k.lock.Close() // simulate loss of the process before it could finish
	p = manualProjection(c, "test")
	if p.Task != "" || len(p.Events) != 2 || p.Events[0].Result != "partial" || p.Events[1].Result != "failed" || !p.Events[1].Trace.Valid() {
		t.Fatalf("stale report %+v", p)
	}
	_, last := startCLIReport(ctx, base, base, c, "prune", nil, newRunLog(io.Discard))
	last.progress(OperationProgress{Phase: PhaseRetention})
	last.finish(errors.New("confidential"))
	p = manualProjection(c, "test")
	if len(p.Events) != 3 || !p.Events[2].Trace.Valid() {
		t.Fatal("lost history")
	}
	r := fleet.Report{Plans: []fleet.Status{p}}
	if !stripCLIExtensions(&r) || stripCLIExtensions(&r) || len(r.Plans[0].Events) != 1 || r.Plans[0].Events[0].Task != "prune" || r.Plans[0].Events[0].Trace != nil {
		t.Fatal("legacy fallback")
	}
	if len(manualProjection(c, "test").Events) != 3 {
		t.Fatal("modified original history")
	}
}

func TestCLIProgressDuringBlockedWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unblock := make(chan struct{})
		got := make(chan int64, 4)
		samples := &cliSamples{emit: func(st model.Stats) {
			got <- st.ProcessedBytes
			<-unblock
		}}
		samples.update(model.Stats{ProcessedBytes: 1})
		if n := <-got; n != 1 {
			t.Fatal(n)
		}
		for i := int64(2); i <= 128; i++ {
			samples.update(model.Stats{ProcessedBytes: i})
		}
		time.Sleep(3 * time.Second)
		if len(got) != 0 {
			t.Fatal("concurrent writers")
		}
		unblock <- struct{}{}
		if n := <-got; n != 128 {
			t.Fatal(n)
		}
		samples.update(model.Stats{ProcessedBytes: 129})
		done := make(chan struct{})
		go func() { samples.stop(); close(done) }()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("stop returned during write")
		default:
		}
		close(unblock)
		<-done
		samples.update(model.Stats{ProcessedBytes: 130})
		time.Sleep(2 * time.Second)
		if len(got) != 0 {
			t.Fatal("late transfer replaced commit")
		}
	})
}

func TestCLIReportsLatestSampleBeforeIdle(t *testing.T) {
	got := make(chan int64, 2)
	samples := &cliSamples{emit: func(st model.Stats) { got <- st.ProcessedBytes }}
	for i := range 128 {
		samples.update(model.Stats{ProcessedBytes: int64(i)})
	}
	select {
	case done := <-got:
		if done != 127 {
			t.Fatal(done)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("missing last reading")
	}
	samples.update(model.Stats{ProcessedBytes: 129})
	samples.stop()
	samples.flush()
	if len(got) != 0 {
		t.Fatal("late transfer replaced commit")
	}
}

func TestCLIReportConcurrentAndBounded(t *testing.T) {
	ctx, base, c := manualFixture(t)
	for i := range 20 {
		_, o := startCLIReport(ctx, base, base, c, "verify", nil, newRunLog(io.Discard))
		if o == nil {
			t.Fatal("unavailable slot")
		}
		if i == 0 {
			done := make(chan struct{})
			go func() {
				defer close(done)
				for j := range 100 {
					o.progress(OperationProgress{Phase: PhaseVerify, Done: int64(j), Total: 100})
				}
			}()
			for range 20 {
				_ = manualProjection(c, "test")
			}
			<-done
		}
		o.finish(nil)
	}
	p := manualProjection(c, "test")
	if len(p.Events) != 16 || p.Task != "" {
		t.Fatal("unexpected history length or stale state")
	}
	if _, err := os.Stat(daemonStatePath(c.CacheDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("modified scheduler state")
	}
}

func TestCLICommitDuringProjection(t *testing.T) {
	ctx, base, c := manualFixture(t)
	_, op := startCLIReport(ctx, base, base, c, "restore", nil, newRunLog(io.Discard))
	if op == nil {
		t.Fatal("missing reporter")
	}
	p := fleet.Status{Name: "default", Live: &fleet.LiveStatus{Ready: true, Ops: &fleet.Operations{}}}
	mergeCLIRecords(c.CacheDir, "test", &p, func() { op.finish(nil) })
	if len(p.Events) != 1 || p.Events[0].Result != "complete" {
		t.Fatal(p.Events)
	}
}

func TestCLIStatusKeepsReadinessAndYieldsToBackup(t *testing.T) {
	ctx, base, c := manualFixture(t)
	start := func(task string) *cliObserver {
		_, o := startCLIReport(ctx, base, base, c, task, c.Jobs, newRunLog(io.Discard))
		if o == nil {
			t.Fatal(task)
		}
		return o
	}
	status := start("status")
	defer status.finish(nil)
	if p := manualProjection(c, "test"); p.Task != "status" || !p.Live.Ready || p.Live.Origin != "cli" {
		t.Fatal(p)
	}
	paused := fleet.Status{Name: "default", Live: &fleet.LiveStatus{Ops: &fleet.Operations{}}}
	mergeCLI(c.CacheDir, "test", &paused)
	if paused.Live.Ready {
		t.Fatal("status enabled paused plan")
	}
	backup := start("backup")
	p := manualProjection(c, "test")
	backup.finish(nil)
	if p.Task != "backup" || p.Live.Ready {
		t.Fatal("status masked backup")
	}
	if backup.feed == nil || !backup.feed.target.at.Equal(p.Live.Started) {
		t.Fatal("live backup has no matching CLI stream during a status query")
	}
	if p := manualProjection(c, "test"); p.Task != "status" || !p.Live.Ready {
		t.Fatal(p)
	}
}

func TestCLIStatusSlotReuseDoesNotDisplaceBackup(t *testing.T) {
	ctx, base, c := manualFixture(t)
	start := func(task string) *cliObserver {
		_, o := startCLIReport(ctx, base, base, c, task, c.Jobs, newRunLog(io.Discard))
		if o == nil {
			t.Fatal("no CLI observer", task)
		}
		return o
	}
	query := start("status")
	backup := start("backup")
	defer backup.finish(nil)
	query.finish(nil)
	for _, task := range []string{"status", "verify"} {
		other := start(task)
		p := manualProjection(c, "test")
		other.finish(ErrRepositoryBusy)
		if other.feed != nil || backup.feed == nil || p.Task != "backup" || !p.Live.Started.Equal(backup.feed.target.at) {
			t.Fatalf("%s in a released slot displaced the backup stream", task)
		}
	}
}

func TestCLIStatusOnlyYieldsForReadyBackup(t *testing.T) {
	ready := &fleet.LiveStatus{Ready: true, Origin: "cli"}
	for _, tc := range []struct {
		task string
		live *fleet.LiveStatus
		busy bool
	}{
		{"status", ready, false},
		{"backup", ready, true},
		{"status", nil, true},
		{"status", &fleet.LiveStatus{Origin: "cli"}, true},
		{"status", &fleet.LiveStatus{Ready: true, Origin: "local"}, true},
	} {
		p := fleet.Status{Task: tc.task, Live: tc.live}
		busy := blocksImmediateBackup(p)
		if busy != tc.busy {
			t.Fatalf("unexpected busy flag for %s %#v", tc.task, tc.live)
		}
		r := fleet.Report{Version: "v0.4.10", Plans: []fleet.Status{p}, Update: &fleet.UpdateStatus{Policy: "stable", Grant: strings.Repeat("a", 32), Busy: busy}}
		if r.CanUpdate() {
			t.Fatal("update permitted during", tc.task)
		}
	}
}

func TestCLIObserverSinglePass(t *testing.T) {
	path, _, _ := folderFixture(t, "default")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "record"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	folderCommand(t, path, "init")
	folderCommand(t, path, "source", "add", dir)
	for run, explicit := range []bool{false, false, true} {
		var log bytes.Buffer
		args := []string{"--config", path, "backup", "--all"}
		if explicit {
			args = append(args, "--estimate")
		}
		saved := false
		var estimate int64 = -1
		ctx := WithOperationProgress(t.Context(), func(p OperationProgress) {
			if p.Phase == PhaseBackup {
				estimate = p.Total
			}
			if p.Phase == PhaseSaved {
				saved = true
			}
		})
		if err := RunCLI(ctx, args, io.Discard, &log); err != nil {
			t.Fatal(err, log.String())
		}
		if estimate != []int64{0, 5, 5}[run] {
			t.Fatalf("run %d: unexpected total %d", run, estimate)
		}
		if !saved || strings.Contains(log.String(), "Indexing sources") != explicit {
			t.Fatal(log.String())
		}
	}
}

func TestCLISelectionDoesNotClaimWholePlanRecovery(t *testing.T) {
	ctx, base, c := manualFixture(t)
	c.Jobs = append(c.Jobs, model.Job{Name: "second"}, model.Job{Name: "database"})
	for i, scope := range []string{"batch", ""} {
		jobs := c.Jobs[:2+i]
		run, observer := startCLIReport(ctx, base, base, c, "backup", jobs, newRunLog(io.Discard))
		if observer == nil {
			t.Fatal("missing reporter")
		}
		reportOperation(run, OperationProgress{Job: jobs[0].Name, Phase: PhaseCache, Done: 12, Total: 41})
		p := manualProjection(c, "test")
		observer.finish(nil)
		events := manualProjection(c, "test").Events
		if p.Live.Source != scope || p.Live.Phase != string(PhaseCache) || p.Done != 12 || p.Total != 41 || p.BytesPerSecond != 0 || len(events) != i+1 || events[i].Source != scope || len(events[i].Trace.Selected) != len(jobs) {
			t.Fatalf("incorrect live or completed CLI scope %q: %+v %+v", scope, p, events)
		}
	}
}

func TestCLIProjectedCountersAndCompatibility(t *testing.T) {
	ctx, base, c := manualFixture(t)
	ctx, o := startCLIReport(ctx, base, base, c, "backup", c.Jobs, newRunLog(io.Discard))
	if o == nil {
		t.Fatal("missing reporter")
	}
	defer o.finish(nil)
	p := newBackupProgress(io.Discard, "confidential", 20, 200)
	now := time.Now()
	p.start = now.Add(-10 * time.Second)
	p.before, p.after, p.overall = 100, 100, true
	st := model.Stats{ProcessedBytes: 100, ReusedBytes: 60, NewBytes: 40, PendingPackBytes: 20}
	p.forecast.sample(now, p.start, 80, false)
	f := p.project(st, now)
	reportOperation(ctx, OperationProgress{Job: "confidential", Phase: PhaseBackup, Done: 100, Total: 200, Stats: st, forecast: &f})
	live := manualProjection(c, "test")
	actual := live.Live.Ops.Forecast
	if actual == nil || actual.Done != 200 || actual.Total != 400 || !actual.Overall || actual.ETASeconds != 28 || actual.NewBytes != 40 || live.Live.Ops.Reused != 60 {
		t.Fatalf("%+v", actual)
	}
	r := fleet.Report{Plans: []fleet.Status{live}}
	if !stripForecasts(&r) || stripForecasts(&r) || r.Plans[0].Done != 100 || r.Plans[0].Live.Ops.Run == nil {
		t.Fatal("legacy fallback")
	}
}

func TestForecastDoesNotOutliveProgress(t *testing.T) {
	now := time.Now()
	b := AgentBackupProgress{ForecastAt: now, Forecast: &fleet.Forecast{Done: 7, Total: 40, ETASeconds: 2, ByFiles: true}}
	for _, delay := range []time.Duration{-time.Second, transferIdleTimeout, time.Minute} {
		if f := b.forecastAt(now.Add(delay)); f.ETASeconds != 0 || f.Done != 7 || f.Total != 40 {
			t.Fatal(f)
		}
	}
	if b.forecastAt(now).ETASeconds != 2 {
		t.Fatal("original sample modified")
	}
}
