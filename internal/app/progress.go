package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"sovrel.local/sovrel/internal/durable"
	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
)

type OperationPhase string

const (
	PhaseConnect      OperationPhase = "Connecting to destination"
	PhasePrepare      OperationPhase = "Preparing sources"
	PhaseCache        OperationPhase = "Synchronizing backup indexes"
	PhaseBackup       OperationPhase = "Backing up and checking uploads"
	PhaseCommit       OperationPhase = "Saving restore point"
	PhaseSaved        OperationPhase = "Restore point saved"
	PhaseRestoreCheck OperationPhase = "Checking restore destination"
	PhaseRestore      OperationPhase = "Restoring files"
	PhaseVerify       OperationPhase = "Verifying repository"
	PhaseRetention    OperationPhase = "Checking retention"
	PhaseCleanup      OperationPhase = "Removing expired backups"
)

// OperationProgress accompanies, but does not change, the CLI's logs and JSON.
// Counts refer to the current phase and job. A zero total is indeterminate.
// Restore additionally reports bytes to track progress within each file.
type OperationProgress struct {
	forecast              *fleet.Forecast
	fileSeconds           int64
	estimatedFiles        int64
	networkBackoff        bool
	s3IndexMS             int64
	consoleCode           string
	consoleCount          int64
	consoleFailure        bool
	consoleTotal          int
	Phase                 OperationPhase
	Job                   string
	Stats                 model.Stats
	Done, Total           int64
	BytesDone, BytesTotal int64
	Estimated             bool
	Snapshot              model.Snapshot
	sourceKind            string
	Notice                string
}

type progressObserverKey struct{}

func WithOperationProgress(ctx context.Context, observer func(OperationProgress)) context.Context {
	return context.WithValue(ctx, progressObserverKey{}, observer)
}

func reportOperation(ctx context.Context, event OperationProgress) {
	if observer, ok := ctx.Value(progressObserverKey{}).(func(OperationProgress)); ok && observer != nil {
		observer(event)
	}
}

type backupProgress struct {
	history                              forecastHistory
	forecast                             backupForecast
	sampleAt                             time.Time
	sampleFiles, sampleBytes, sampleSent int64
	speeds                               string
	feed                                 *cliFeed
	sql                                  *sqlMeter
	notify                               func(model.Stats)
	sink                                 string
	out                                  io.Writer
	job                                  string
	start                                time.Time
	last                                 time.Time
	files                                int64
	bytes                                int64
	terminalMode
	overall              bool
	single, announcedETA bool
	before, after        int64
	approx, scanned      bool
	lineActive           bool
	redact               func(string) string
	logLine              func(string, ...any)
}

type progressEstimate struct {
	Scope    string        `json:"scope,omitempty"`
	Pending  bool          `json:"pending,omitempty"`
	Duration time.Duration `json:"elapsed_ns,omitempty"`
	Files    int64         `json:"files"`
	Bytes    int64         `json:"bytes"`
}

func progressEstimatePath(cacheDir, job string) string {
	return filepath.Join(cacheDir, "progress-"+job+".json")
}

func loadProgressEstimate(cacheDir, job string) (int64, int64) {
	e := readEstimate(cacheDir, job)
	return e.Files, e.Bytes
}
func readEstimate(cacheDir, job string) progressEstimate {
	data, err := readDaemonStateFile(progressEstimatePath(cacheDir, job))
	var e progressEstimate
	if err != nil || len(data) > 1024 || json.Unmarshal(data, &e) != nil || e.Files < 0 || e.Bytes < 0 || e.Duration < 0 || e.Pending && (e.Files != 0 || e.Bytes != 0) {
		return progressEstimate{}
	}
	return e
}

func saveProgressEstimate(cacheDir, job string, files, bytes int64, elapsed time.Duration) error {
	return writeProgressEstimate(cacheDir, job, progressEstimate{Duration: elapsed, Files: files, Bytes: bytes})
}

func writeProgressEstimate(cacheDir, job string, e progressEstimate) error {
	if e.Files < 0 || e.Bytes < 0 {
		return errors.New("negative progress estimate")
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(cacheDir, ".progress-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = publishDaemonState(tmp.Name(), progressEstimatePath(cacheDir, job)); err != nil {
		return err
	}
	dir, err := os.Open(cacheDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return durable.SyncDirectory(dir)
}

func newBackupProgress(out io.Writer, job string, files, bytes int64) *backupProgress {
	p := &backupProgress{out: out, job: job, start: time.Now(), files: files, bytes: bytes}
	p.terminalMode = modeFor(out)
	return p
}

func readableBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	v := float64(n)
	for _, unit := range units {
		v /= 1024
		if v < 1024 || unit == "TiB" {
			return fmt.Sprintf("%.1f %s", v, unit)
		}
	}
	return fmt.Sprintf("%d B", n)
}

func pluralSuffix(n int64) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func shortPath(path string, width int) string {
	name := []rune(filepath.Base(path))
	for i, r := range name {
		if unicode.IsControl(r) {
			name[i] = '?'
		}
	}
	if len(name) <= width {
		return string(name)
	}
	return "…" + string(name[len(name)-width+1:])
}

// Keep a recent window so cache reuse and compression cannot be mistaken
// for a slow upload. No fabricated throughput during waits or retries.
func (p *backupProgress) rates(now time.Time, st model.Stats) string {
	if p.sampleAt.IsZero() {
		p.sampleAt = p.start
	}
	elapsed := now.Sub(p.sampleAt)
	if elapsed >= time.Second {
		seconds := elapsed.Seconds()
		perSec := func(delta int64) string { return readableBytes(int64(float64(max(0, delta))/seconds)) + "/s" }
		p.speeds = fmt.Sprintf("%.0f files/s · processed %s · sent %s", float64(max(0, st.Files-p.sampleFiles))/seconds, perSec(st.ProcessedBytes-p.sampleBytes), perSec(st.UploadedBytes-p.sampleSent))
		p.sampleAt, p.sampleFiles, p.sampleBytes, p.sampleSent = now, st.Files, st.ProcessedBytes, st.UploadedBytes
	}
	if p.speeds == "" {
		return "measuring"
	}
	return p.speeds
}

// Use classified source bytes. ProcessedBytes can roll back on a retry,
// and UploadedBytes reflects compression and completed transfers only.
func reuseSummary(st model.Stats) string {
	rate := "--"
	switch {
	case st.ReusedBytes == 0 && st.NewBytes > 0:
		rate = "0%"
	case st.ReusedBytes > 0 && st.NewBytes == 0:
		rate = "100%"
	case st.ReusedBytes > 0 && st.NewBytes > 0:
		pct := 100 * float64(st.ReusedBytes) / (float64(st.ReusedBytes) + float64(st.NewBytes))
		// Reserve 100% for actual full reuse, even with very large backups.
		if pct < 0.1 {
			rate = "<0.1%"
		} else if pct > 99.9 {
			rate = ">99.9%"
		} else {
			rate = fmt.Sprintf("%.1f%%", pct)
		}
	}
	return fmt.Sprintf("reused %s (dedup %s)", readableBytes(st.ReusedBytes), rate)
}

func sourceReadSummary(st model.Stats) string {
	total := st.CacheHitFiles + st.SourceReadFiles
	if total == 0 {
		return ""
	}
	pct := 100 * float64(st.CacheHitFiles) / float64(total)
	ratio := fmt.Sprintf("%.1f%%", pct)
	if st.SourceReadFiles > 0 && pct > 99.9 {
		ratio = ">99.9%"
	}
	details := fmt.Sprintf("cache %d/%d (%s)  read %d file%s (%s)  metadata sent %s", st.CacheHitFiles, total, ratio, st.SourceReadFiles, pluralSuffix(st.SourceReadFiles), readableBytes(st.ReadBytes), readableBytes(st.MetadataBytes))
	if st.DiscardedBytes > 0 {
		details += fmt.Sprintf("  discarded %s", readableBytes(st.DiscardedBytes))
	}
	if st.DiskBusyPercent > 0 {
		details += fmt.Sprintf("  shared disk %d%% busy", st.DiskBusyPercent)
	}
	return details
}

func (p *backupProgress) log(format string, args ...any) {
	if p.logLine != nil {
		p.logLine(format, args...)
	} else {
		fmt.Fprintf(p.out, format+"\n", args...)
	}
}

func (p *backupProgress) update(st model.Stats) {
	if p.sql != nil {
		p.sql.latest = st
	} else {
		_, _, byFiles := p.work(st)
		now := time.Now()
		p.observeWork(st, now, byFiles)
	}
	p.feed.progress(p, st)
	interval := 30 * time.Second
	if p.terminal {
		interval = 250 * time.Millisecond
	} else if live, ok := p.out.(interface{ LiveProgress() bool }); ok && live.LiveProgress() {
		interval = 250 * time.Millisecond
	}
	if p.sql == nil && !p.announcedETA && p.forecast.perSecond > 0 && p.project(st, time.Now()).ETASeconds > 0 {
		p.announcedETA = true
		p.last = time.Time{}
	}
	if !p.last.IsZero() && time.Since(p.last) < interval {
		return
	}
	p.last = time.Now()
	progress := readableBytes(st.ProcessedBytes)
	if p.bytes > 0 {
		if p.approx {
			progress += " / ~" + readableBytes(p.bytes)
		} else {
			progress += " / " + readableBytes(p.bytes)
		}
	}
	if p.sql != nil && !p.sql.start.IsZero() {
		p.renderSQL(st)
		return
	}
	files := fmt.Sprintf("%d file%s", st.Files, pluralSuffix(st.Files))
	if p.files > 0 {
		if p.approx {
			files = fmt.Sprintf("%d/~%d file%s", st.Files, p.files, pluralSuffix(p.files))
		} else {
			files = fmt.Sprintf("%d/%d file%s", st.Files, p.files, pluralSuffix(p.files))
		}
	}
	rate := p.rates(p.last, st)
	phase := "Backing up"
	if p.scanned {
		phase = "Finalizing backup"
	}
	if st.PackWait > 0 {
		phase = "processing pack " + st.PackWait.Truncate(time.Second).String()
	}
	if !p.terminal {
		if _, label := p.projection(st, p.last); label != "" {
			phase += " " + label
		}
		if detail := sourceReadSummary(st); detail != "" {
			rate += " · " + detail
		}
		p.log("Backup %s: %s  %s processed  %s  %s  uploaded %s (%s)", p.job, phase, progress, files, reuseSummary(st), readableBytes(st.UploadedBytes), rate)
		return
	}
	columns := 0
	if f, ok := p.out.(*os.File); ok {
		columns = terminalColumns(f)
	}
	line := p.liveLine(st, columns, phase, progress, files, rate)
	fmt.Fprintf(p.out, "\r\033[2K%s", line)
	p.lineActive = true
}

// On narrower terminals shorten the bar and totals first. Keep the phase
// and reuse counters together, then use remaining space for rates and path.
func (p *backupProgress) liveLine(st model.Stats, columns int, phase, progress, files, rate string) string {
	percent, pct := p.projection(st, p.last)
	bar := "[<=>]"
	if percent >= 0 {
		filled := percent * 18 / 100
		bar = "[" + strings.Repeat("=", filled) + ">" + strings.Repeat(" ", 17-filled) + "] " + pct
	} else if pct != "" {
		bar += " " + pct
	}
	metrics := reuseSummary(st) + "  sent " + readableBytes(st.UploadedBytes)
	body := phase + "  " + progress + "  " + files + "  " + metrics
	fits := func(n int) bool { return columns <= 0 || len(bar)+1+n < columns }
	if !fits(len(body)) {
		bar = pct
		body = fmt.Sprintf("%s  %s  %d file%s  %s", phase, readableBytes(st.ProcessedBytes), st.Files, pluralSuffix(st.Files), metrics)
		if !fits(len(body)) {
			body = phase + "  " + metrics
		}
		if !fits(len(body)) {
			body = phase + "  " + reuseSummary(st)
		}
		if !fits(len(body)) {
			body = phase
		}
	}
	for _, speed := range strings.Split(rate, " · ") {
		if !fits(len(body) + 2 + len(speed)) {
			break
		}
		body += "  " + speed
	}
	if detail := sourceReadSummary(st); detail != "" {
		for _, piece := range strings.Split(detail, "  ") {
			if !fits(len(body) + 2 + len(piece)) {
				break
			}
			body += "  " + piece
		}
	}
	if st.PackWait == 0 && st.CurrentPath != "" {
		path := st.CurrentPath
		if p.redact != nil {
			path = p.redact(path)
		}
		label := shortPath(path, 20)
		if fits(len(body) + 2 + len(label)) {
			body += "  " + label
		}
	}
	if bar == "" {
		return p.colors.paint(cyan, phase) + strings.TrimPrefix(body, phase)
	}
	return p.colors.paint(cyan, bar) + " " + body
}

const backupFinishedLog = "Backup %s: 100%%  %s processed  %d file%s  uploaded %s  %s"

func (p *backupProgress) finish(success bool, st model.Stats) {
	if p.terminal && success {
		style := green
		if st.SkippedLockedFiles > 0 || st.SkippedSourceEntries > 0 {
			style = yellow
		}
		bar := p.colors.paint(style, "["+strings.Repeat("=", 18)+"] 100%")
		fmt.Fprintf(p.out, "\r\033[2K%s  %s  %d file%s  %s  sent %s\n", bar, readableBytes(st.ProcessedBytes), st.Files, pluralSuffix(st.Files), reuseSummary(st), readableBytes(st.UploadedBytes))
	} else if success {
		p.log(backupFinishedLog, p.job, readableBytes(st.ProcessedBytes), st.Files, pluralSuffix(st.Files), readableBytes(st.UploadedBytes), reuseSummary(st))
	} else if p.lineActive {
		fmt.Fprint(p.out, "\r\033[2K")
	}
	p.lineActive = false
	if st.UploadTime >= time.Second && st.UploadedBytes > 0 {
		p.log("Transfers · %s content per active write second · %s verified", readableBytes(int64(float64(st.UploadedBytes)/st.UploadTime.Seconds())), readableBytes(st.VerifiedBytes))
	}
	if st.DiscardedBytes > 0 {
		p.log("Discarded reads · %s processed on rejected attempts · %s held back before upload (uncompressed)", readableBytes(st.DiscardedBytes), readableBytes(st.WithheldBytes))
	}
	if detail := sourceReadSummary(st); success && detail != "" {
		p.log("Source files · %s", detail)
	}
}

func fileProgressLog(ctx context.Context, journal *runLog, phase OperationPhase, label, unit string) func(done, total int) {
	return logFileProgress(journal, label, unit, func(done, total int) {
		reportOperation(ctx, OperationProgress{Phase: phase, Done: int64(done), Total: int64(total)})
	})
}

func logFileProgress(journal *runLog, label, unit string, notify func(done, total int)) func(int, int) {
	last := time.Time{}
	previous := -1
	interval := 5 * time.Second
	if live, ok := journal.out.(interface{ LiveProgress() bool }); ok && live.LiveProgress() {
		interval = 250 * time.Millisecond
	}
	return func(done, total int) {
		percent := 100
		if total > 0 {
			percent = int(math.Min(100, float64(done)*100/float64(total)))
		}
		if percent == previous && done >= total {
			return
		}
		if done < total && !last.IsZero() && time.Since(last) < interval {
			return
		}
		last = time.Now()
		previous = percent
		if notify != nil {
			notify(done, total)
		}
		if label != "" {
			journal.info("%s: %d%% (%d/%d %s)", label, percent, done, total, unit)
		}
	}
}

func drillProgress(ctx context.Context) context.Context {
	observer, _ := ctx.Value(progressObserverKey{}).(func(OperationProgress))
	if observer == nil {
		return ctx
	}
	reportOperation(ctx, OperationProgress{Phase: "Loading restore points…"})
	return maint.WithDrillProgress(ctx, func(job string) func(maint.RestoreProgress) {
		observer(OperationProgress{Phase: PhaseRestoreCheck, Job: job})
		return observeRestore(WithOperationProgress(ctx, func(p OperationProgress) {
			p.Job = job
			observer(p)
		}), nil)
	})
}

func observeRestore(ctx context.Context, journal *runLog) func(maint.RestoreProgress) {
	var log, check func(int, int)
	if journal != nil {
		check = logFileProgress(journal, string(PhaseRestoreCheck), "entries", nil)
		log = logFileProgress(journal, "Restore", "files", nil)
	}
	lastFiles := 0
	return func(p maint.RestoreProgress) {
		if p.Checking {
			reportOperation(ctx, OperationProgress{Phase: PhaseRestoreCheck, Done: int64(p.Checked), Total: int64(p.ToCheck)})
			if check != nil {
				check(p.Checked, p.ToCheck)
			}
			return
		}
		if p.Notice != "" {
			if journal != nil {
				journal.warn("%s", p.Notice)
			} else {
				reportOperation(ctx, OperationProgress{Phase: PhaseRestore, Notice: p.Notice})
			}
			return
		}
		reportOperation(ctx, OperationProgress{Phase: PhaseRestore, Done: int64(p.FilesDone), Total: int64(p.FilesTotal), BytesDone: p.BytesDone, BytesTotal: p.BytesTotal})
		if log != nil && (p.FilesDone > lastFiles || p.FilesTotal == 0) {
			lastFiles = p.FilesDone
			log(p.FilesDone, p.FilesTotal)
		}
	}
}
