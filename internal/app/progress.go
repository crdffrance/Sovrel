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
	approx     bool
	lineActive bool
	redact     func(string) string
	logLine    func(string, ...any)
}

type progressEstimate struct {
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
	if err != nil || len(data) > 1024 || json.Unmarshal(data, &e) != nil || e.Files < 0 || e.Bytes < 0 || e.Duration < 0 {
		return progressEstimate{}
	}
	return e
}

func saveProgressEstimate(cacheDir, job string, files, bytes int64, elapsed time.Duration) error {
	if files < 0 || bytes < 0 {
		return errors.New("negative progress estimate")
	}
	data, err := json.Marshal(progressEstimate{Duration: elapsed, Files: files, Bytes: bytes})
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
	return os.Rename(tmp.Name(), progressEstimatePath(cacheDir, job))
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

func (p *backupProgress) update(st model.Stats) {
	p.feed.progress(p, st)
	if p.sql != nil {
		p.sql.latest = st
	}
	interval := 30 * time.Second
	if p.terminal {
		interval = 250 * time.Millisecond
	} else if live, ok := p.out.(interface{ LiveProgress() bool }); ok && live.LiveProgress() {
		interval = 250 * time.Millisecond
	}
	if !p.last.IsZero() && time.Since(p.last) < interval {
		return
	}
	p.last = time.Now()
	progress := readableBytes(st.ProcessedBytes)
	percent := -1
	if p.bytes > 0 {
		percent = int(math.Min(99, float64(st.ProcessedBytes)*100/float64(p.bytes)))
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
	if p.terminal {
		bar := "[<=>]"
		percentage := " -- "
		if percent >= 0 {
			filled := percent * 18 / 100
			bar = "[" + strings.Repeat("=", filled) + ">" + strings.Repeat(" ", 17-filled) + "]"
			percentage = fmt.Sprintf("%3d%%", percent)
		}
		label := ""
		if st.PackWait > 0 {
			label = "  processing pack " + st.PackWait.Truncate(time.Second).String()
		} else if st.CurrentPath != "" {
			path := st.CurrentPath
			if p.redact != nil {
				path = p.redact(path)
			}
			label = "  " + shortPath(path, 20)
		}
		fmt.Fprintf(p.out, "\r\033[2K%s  %s  %s  sent %s (%s)%s", p.colors.paint(cyan, bar+" "+percentage), progress, files, readableBytes(st.UploadedBytes), rate, label)
		p.lineActive = true
		return
	}
	if percent >= 0 {
		if p.logLine != nil {
			p.logLine("Backup %s: %d%%  %s  %s  uploaded %s (%s)", p.job, percent, progress, files, readableBytes(st.UploadedBytes), rate)
		} else {
			fmt.Fprintf(p.out, "Backup %s: %d%%  %s  %s  uploaded %s (%s)\n", p.job, percent, progress, files, readableBytes(st.UploadedBytes), rate)
		}
	} else {
		if p.logLine != nil {
			p.logLine("Backup %s: %s processed  %s  uploaded %s (%s)", p.job, progress, files, readableBytes(st.UploadedBytes), rate)
		} else {
			fmt.Fprintf(p.out, "Backup %s: %s processed  %s  uploaded %s (%s)\n", p.job, progress, files, readableBytes(st.UploadedBytes), rate)
		}
	}
}

func (p *backupProgress) finish(success bool, st model.Stats) {
	if p.terminal && success {
		style := green
		if st.SkippedLockedFiles > 0 || st.SkippedSourceEntries > 0 {
			style = yellow
		}
		bar := p.colors.paint(style, "["+strings.Repeat("=", 18)+"] 100%")
		fmt.Fprintf(p.out, "\r\033[2K%s  %s  %d file%s  sent %s\n", bar, readableBytes(st.ProcessedBytes), st.Files, pluralSuffix(st.Files), readableBytes(st.UploadedBytes))
	} else if success {
		if p.logLine != nil {
			p.logLine("Backup %s: 100%%  %s processed  %d file%s  uploaded %s", p.job, readableBytes(st.ProcessedBytes), st.Files, pluralSuffix(st.Files), readableBytes(st.UploadedBytes))
		} else {
			fmt.Fprintf(p.out, "Backup %s: 100%%  %s processed  %d file%s  uploaded %s\n", p.job, readableBytes(st.ProcessedBytes), st.Files, pluralSuffix(st.Files), readableBytes(st.UploadedBytes))
		}
	} else if p.lineActive {
		fmt.Fprint(p.out, "\r\033[2K")
	}
	p.lineActive = false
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
