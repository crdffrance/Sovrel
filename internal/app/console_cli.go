package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/model"
)

// Only the command-line entry point marks manual work. A daemon can itself
// run under the CLI, so scheduled invocations must also be excluded.
type cliInvocation struct{}

func RunCLI(ctx context.Context, args []string, out, log io.Writer) error {
	return Run(context.WithValue(ctx, cliInvocation{}, true), args, out, log)
}

// A bounded set of independent journals avoids overwriting either the daemon
// state or another invocation (including a busy-repository failure). Locks
// concern telemetry only. A reporting error never prevents the operation.
const cliSlots = 4

type cliJournal struct {
	Owner, Plan string
	Active      *fleet.Event
	Updated     time.Time
	Current     string
	Progress    *AgentBackupProgress
	Events      []fleet.Event
}
type cliObserver struct {
	mu     sync.Mutex
	closed bool
	state  daemonState
	record cliJournal
	prior  []fleet.Event
	path   string
	lock   *os.File
	rate   TransferRate
	feed   *cliFeed
	host   string
	last   time.Time
}

func cliSlot(cache string, n int) string {
	return filepath.Join(cache, fmt.Sprintf("cli-report-%d", n))
}

func (r *cliJournal) interrupted() {
	if r.Active == nil {
		return
	}
	ev := *r.Active
	ev.Result = "failed"
	ev.DurationMS = max(0, r.Updated.Sub(ev.At).Milliseconds())
	ev.Trace.Add(r.Updated, "interrupted", "", 0)
	ev.Trace.Add(r.Updated, "failed", "", 0)
	r.append(ev)
}
func (r *cliJournal) append(ev fleet.Event) {
	r.Active = nil
	r.Current = ""
	r.Progress = nil
	r.Events = append(r.Events, ev)
	if len(r.Events) > 16 {
		r.Events = r.Events[len(r.Events)-16:]
	}
	s := daemonState{ConsoleEvents: r.Events}
	s.trimConsoleRecords()
}
func startCLIReport(ctx context.Context, base, path string, c Config, task string, jobs []model.Job, journal *runLog) (context.Context, *cliObserver) {
	if ctx.Value(cliInvocation{}) != true || isScheduledTask(ctx) || journal.feed != nil {
		return ctx, nil
	}
	if !fleet.ValidTask(task) {
		return ctx, nil
	}
	base, e := filepath.Abs(base)
	if e != nil {
		return ctx, nil
	}
	path, e = filepath.Abs(path)
	if e != nil {
		return ctx, nil
	}
	// Also support --config /.../plans/name/config.yaml.
	if base == path && filepath.Base(path) == "config.yaml" && filepath.Base(filepath.Dir(filepath.Dir(path))) == "plans" {
		candidate := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(path))), "config.yaml")
		if _, e := os.Lstat(path + ".connection"); os.IsNotExist(e) {
			base = candidate
		}
	}
	if checkSystemAgentPlanAccess(base, path) != nil {
		return ctx, nil
	}
	now := time.Now().UTC()
	o := &cliObserver{host: c.Host}
	var target cliTarget
	if _, err := os.Lstat(base + ".connection"); os.IsNotExist(err) {
		if filepath.Base(base) != "config.yaml" {
			return ctx, nil
		}
		// No journal or terminal history is created before consent. The
		// sender polls even when a long scan produces no progress callbacks.
		target = cliTarget{base: base, task: task, at: now, late: func() cliTarget {
			o.mu.Lock()
			defer o.mu.Unlock()
			if o.closed || checkSystemAgentPlanAccess(base, path) != nil || !o.open(base, path, c, task, jobs, now) {
				return cliTarget{}
			}
			return o.state.terminal
		}}
	} else {
		if !o.open(base, path, c, task, jobs, now) {
			return ctx, nil
		}
		target = o.state.terminal
	}
	o.feed = attachCLI(context.WithValue(ctx, terminalKey{}, target))
	journal.feed = o.feed
	parent := ctx
	return WithOperationProgress(ctx, func(p OperationProgress) {
		o.progress(p)
		reportOperation(parent, p)
	}), o
}

func (o *cliObserver) open(base, path string, c Config, task string, jobs []model.Job, now time.Time) bool {
	s := &o.state
	s.beginReport(base, path, c, task, now, len(jobs), 0)
	if s.ActiveRun == nil {
		return false
	}
	s.Live.Origin = "cli"
	if (task == "backup" || task == "dry-run") && len(jobs) <= fleet.MaxJobs {
		for _, j := range jobs {
			if id := s.traceJobs[j.Name]; id != "" {
				s.ActiveRun.Selected = append(s.ActiveRun.Selected, id)
			}
		}
		if len(jobs) == 1 {
			s.Live.Source = s.traceJobs[jobs[0].Name]
		} else if len(jobs) > 1 && len(jobs) < len(c.Jobs) {
			// A subset such as "backup files --all" on a mixed plan is
			// not evidence of recovery for a previous whole-plan failure.
			s.Live.Source = "batch"
		}
	}
	if err := os.MkdirAll(c.CacheDir, 0700); err != nil {
		return false
	}
	for i := 0; i < cliSlots; i++ {
		slot := cliSlot(c.CacheDir, i)
		f, e := openOperationLock(c.CacheDir, filepath.Base(slot)+".lock", 0600)
		if e != nil {
			continue
		}
		if filelock.Lock(f) != nil {
			f.Close()
			continue
		}
		o.lock = f
		o.path = slot + ".json"
		var prev cliJournal
		if privateRead(o.path, &prev) == nil && prev.Owner == s.terminal.owner && prev.Plan == s.terminal.plan {
			prev.interrupted()
			o.record.Events = prev.Events
		}
		o.record.Owner, o.record.Plan = s.terminal.owner, s.terminal.plan
		o.record.Active = &fleet.Event{Task: task, Origin: "cli", Source: s.Live.Source, At: now, Trace: s.ActiveRun}
		o.record.Updated = now
		if privateWrite(o.path, o.record) != nil {
			f.Close()
			o.lock = nil
			o.record.Active = nil
			return false
		}
		// Use the same winner for the single terminal stream and heartbeat.
		// An older status query can hold slot zero while a backup runs.
		visible := fleet.Status{Name: o.record.Plan, Live: &fleet.LiveStatus{Ops: &fleet.Operations{}}}
		mergeCLI(c.CacheDir, o.record.Owner, &visible)
		if task == "backup" {
			o.prior = visible.Events
		}
		if prior, _ := readDaemonState(c.CacheDir); prior.Running != "" || visible.Task != task || !visible.Live.Started.Equal(now) {
			s.terminal = cliTarget{}
		}
		return true
	}
	return false
}

func (o *cliObserver) progress(p OperationProgress) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.record.Active == nil {
		return
	}
	now := time.Now().UTC()
	s := &o.state
	// Store only opaque job IDs in the journal. Job names and arbitrary
	// paths/SQL strings from the engine are never published.
	s.traceProgress(p, now)
	if p.Phase == PhaseSaved {
		s.cycleUploaded += p.Stats.UploadedBytes
		s.recordConsolePoint(p)
		o.record.Active.Uploaded = s.cycleUploaded
		o.record.Active.Points = s.cyclePoints
		o.record.Active.PointCount = s.cyclePointCount
	}
	o.rate.Update(p, now)
	prev := s.BackupProgress
	if p.consoleCode == "" && p.Phase != "" {
		if prev != nil && prev.Phase == p.Phase && prev.Job == p.Job && !(prev.Done == 0 && (p.Done > 0 || p.BytesDone > 0)) && now.Sub(o.last) < time.Second && p.Phase != PhaseSaved && (p.Total == 0 || p.Done != p.Total) {
			return
		}
		done, total, files := p.Done, p.Total, p.Stats.Files
		if p.Phase == PhaseRestore {
			done, total, files = p.BytesDone, p.BytesTotal, p.Done
			s.ActiveRun.Bytes = done
		}
		if p.Phase == PhaseSaved {
			done = p.Stats.ProcessedBytes
		}
		b := AgentBackupProgress{
			ForecastAt: now, Forecast: p.forecast, FileMetrics: fileMetrics(p),
			Phase: p.Phase, Done: done, Total: total, Files: files, Uploaded: p.Stats.UploadedBytes, Estimated: p.Estimated,
			Reused: p.Stats.ReusedBytes, Saved: p.Stats.SavedBytes, SQLExported: p.Stats.SQLExportedBytes, Speed: o.rate.Speed(),
		}
		o.record.Progress = &b
		memory := b
		memory.Job = p.Job
		s.BackupProgress = &memory
		o.record.Current = s.traceJobs[p.Job]
		if o.record.Current == "" && s.ActiveRun.Task == "restore" {
			o.record.Current = s.Live.Source
		}
		if p.Phase == PhaseRestore && o.feed != nil {
			o.feed.emit("INFO", "restore-progress", "", readableBytes(done), readableBytes(total), fmt.Sprint(files))
		}
		o.last = now
	}
	o.record.Updated = now
	_ = privateWrite(o.path, o.record)
}
func (o *cliObserver) restoreSource(host, job string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if host == o.host && o.record.Active != nil {
		o.state.Live.Source = o.state.traceJobs[job]
		o.record.Active.Source = o.state.Live.Source
	}
}

func (o *cliObserver) finish(err error) {
	o.mu.Lock()
	o.closed = true
	if o.lock == nil {
		o.mu.Unlock()
		o.feed.finish(err)
		return
	}
	s := &o.state
	now := time.Now().UTC()
	rememberCycle(s, s.ActiveRun.Task, s.ActiveRun.At, now, err)
	o.record.append(s.ConsoleEvents[0])
	o.record.Updated = now
	_ = privateWrite(o.path, o.record)
	o.lock.Close()
	o.mu.Unlock()
	if o.feed != nil {
		o.feed.finish(err)
		// The CLI exits immediately after Run. Allow a short final flush,
		// always after releasing the repository lock.
		select {
		case <-o.feed.sent:
		case <-time.After(400 * time.Millisecond):
		}
	}
}

// Do not let a later command reuse a lower-numbered slot and displace
// the active stream. Only a read-only status check yields to another task.
func preferCLI(candidate, current *fleet.Event) bool {
	if (candidate.Task == "status") != (current.Task == "status") {
		return candidate.Task != "status"
	}
	return candidate.At.Before(current.At)
}

func mergeCLI(cache, owner string, p *fleet.Status) { mergeCLIRecords(cache, owner, p, nil) }
func mergeCLIRecords(cache, owner string, p *fleet.Status, afterRead func()) {
	if p.Live == nil || p.Live.Ops == nil {
		return
	}
	var current *cliJournal
	for i := 0; i < cliSlots; i++ {
		slot := cliSlot(cache, i)
		var r cliJournal
		if privateRead(slot+".json", &r) != nil || r.Owner != owner || r.Plan != p.Name {
			continue
		}
		if r.Active != nil {
			if afterRead != nil {
				afterRead()
			}
			f, e := openOperationLock(cache, filepath.Base(slot)+".lock", 0600)
			if e != nil {
				continue
			}
			e = filelock.Lock(f)
			if e == nil {
				// A writer may have committed between the first read and lock.
				var final cliJournal
				e = privateRead(slot+".json", &final)
				f.Close()
				if e != nil || final.Owner != owner || final.Plan != p.Name {
					continue
				}
				r = final
				r.interrupted()
			} else {
				f.Close()
			}
			if errors.Is(e, filelock.ErrBusy) && (current == nil || preferCLI(r.Active, current.Active)) {
				current = &r
			}
		}
		p.Events = append(p.Events, r.Events...)
	}
	if len(p.Events) > 32 {
		slices.SortFunc(p.Events, func(a, b fleet.Event) int { return a.At.Compare(b.At) })
		p.Events = p.Events[len(p.Events)-32:]
	}
	if current == nil || p.Task != "" {
		return
	}
	ev := current.Active
	l := p.Live
	// Keep the plan's existing readiness during a non-locking status read.
	if ev.Task != "status" {
		l.Ready = false
	}
	l.Started, l.Origin, l.Source, l.Current = ev.At, "cli", ev.Source, current.Current
	l.Ops.Run = ev.Trace
	p.Task = ev.Task
	if b := current.Progress; b != nil {
		l.Phase, l.Files, l.Estimated = string(b.Phase), b.Files, b.Estimated
		now := time.Now()
		p.Done, p.Total, p.Uploaded, p.BytesPerSecond = b.Done, b.Total, b.Uploaded, int64(b.Speed.At(now))
		l.Ops.Forecast = b.forecastAt(now)
		l.Ops.FileMetrics = b.fileMetricsAt(now)
		l.Ops.Reused, l.Ops.Saved, l.Ops.SQLExported = max(0, b.Reused), max(0, b.Saved), max(0, b.SQLExported)
	}
}

// A pre-CLI console rejects unfamiliar tasks and trace codes for the whole
// heartbeat. Retry without those entries, keeping supported operations and
// the busy flag. Local journals remain intact for a subsequent upgrade.
func stripCLIExtensions(report *fleet.Report) bool {
	changed := false
	extraTask := func(task string) bool {
		return task != "backup" && task != "verify" && task != "prune"
	}
	extended := func(r *fleet.Run) bool {
		if r == nil {
			return false
		}
		if extraTask(r.Task) {
			return true
		}
		for _, line := range r.Lines {
			switch line.Code {
			case "restore", "destination", "retention":
				return true
			}
		}
		return false
	}
	for i := range report.Plans {
		p := &report.Plans[i]
		if l := p.Live; l != nil && l.Ops != nil && extended(l.Ops.Run) {
			l.Ops.Run = nil
			changed = true
		}
		events := make([]fleet.Event, 0, len(p.Events))
		for _, ev := range p.Events {
			if extraTask(ev.Task) {
				changed = true
				continue
			}
			if extended(ev.Trace) {
				ev.Trace = nil
				changed = true
			}
			events = append(events, ev)
		}
		p.Events = events
	}
	return changed
}

// Coalesce frequent callbacks without losing the last reading before a long
// upload. A leading-edge throttle alone can show zero until upload finishes.
// stop waits for a pending emission so it can never overwrite the next phase.
type cliSamples struct {
	mu      sync.Mutex
	latest  model.Stats
	emit    func(model.Stats)
	timer   *time.Timer
	writing bool
	dirty   bool
	pending sync.WaitGroup
}

func (s *cliSamples) update(st model.Stats) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.emit == nil {
		return
	}
	s.latest = st
	s.dirty = true
	s.scheduleLocked()
}

func (s *cliSamples) scheduleLocked() {
	if s.dirty && s.emit != nil && s.timer == nil && !s.writing {
		s.timer = time.AfterFunc(time.Second, s.flush)
	}
}

func (s *cliSamples) flush() {
	s.mu.Lock()
	s.timer = nil
	if s.emit == nil || !s.dirty || s.writing {
		s.mu.Unlock()
		return
	}
	emit, latest := s.emit, s.latest
	s.writing, s.dirty = true, false
	s.pending.Add(1)
	s.mu.Unlock()

	// A durable console write may wait for a journal commit. Let backup
	// callbacks replace the one queued sample without waiting for disk I/O.
	emit(latest)

	s.mu.Lock()
	s.writing = false
	s.scheduleLocked()
	s.mu.Unlock()
	s.pending.Done()
}

func (s *cliSamples) stop() {
	s.mu.Lock()
	if s.timer != nil {
		s.timer.Stop()
	}
	s.emit = nil
	s.mu.Unlock()
	// No new writer can start after emit is cleared.
	s.pending.Wait()
}

// Older clients did not persist pending inventories. Use the local journal
// solely to request a count, never to infer totals from a partial transfer.
func (o *cliObserver) interruptedInventory(job string) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	id := o.state.traceJobs[job]
	if id == "" {
		return false
	}
	// A concurrent status query may have occupied a different slot on
	// either attempt. Use the latest matching event from the merged journal.
	var latest *fleet.Event
	for i := range o.prior {
		ev := &o.prior[i]
		if ev.Task != "backup" || !(ev.Source == id || ev.Trace != nil && slices.Contains(ev.Trace.Selected, id)) {
			continue
		}
		if latest == nil || ev.At.After(latest.At) {
			latest = ev
		}
	}
	if latest == nil || latest.Result != "failed" || latest.Trace == nil {
		return false
	}
	for _, line := range latest.Trace.Lines {
		if line.Code == "interrupted" {
			return true
		}
	}
	return false
}

// A console supporting forecasts but not file counters can keep its
// progress display, including ETA and deduplication.
func stripFileMetrics(report *fleet.Report) bool {
	changed := false
	for _, p := range report.Plans {
		if l := p.Live; l != nil && l.Ops != nil && l.Ops.FileMetrics != nil {
			l.Ops.FileMetrics = nil
			changed = true
		}
	}
	return changed
}

// Older consoles strictly decode reports. Drop only the projection on
// retry, retaining permissions, live counters and update acknowledgments.
func stripForecasts(report *fleet.Report) bool {
	changed := false
	for _, p := range report.Plans {
		if l := p.Live; l != nil && l.Ops != nil && l.Ops.Forecast != nil {
			l.Ops.Forecast = nil
			changed = true
		}
	}
	return changed
}

// Retain the original file metrics on strict, older consoles.
func stripDiscardedReads(report *fleet.Report) bool {
	changed := false
	for _, p := range report.Plans {
		if l := p.Live; l != nil && l.Ops != nil && l.Ops.FileMetrics != nil {
			m := *l.Ops.FileMetrics
			if m.DiscardedBytes != 0 || m.WithheldBytes != 0 {
				m.DiscardedBytes, m.WithheldBytes = 0, 0
				l.Ops.FileMetrics = &m
				changed = true
			}
		}
	}
	return changed
}
