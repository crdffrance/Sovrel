package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/privatefile"
)

const daemonRetry = 15 * time.Minute
const daemonConfigPoll = time.Second

// Report the service identity from the worker, never from the CLI that
// reads the status. The latter may be running under a different account.
func agentIdentity() string {
	if runtime.GOOS != "windows" && os.Geteuid() == 0 {
		return "root"
	}
	account, err := user.Current()
	if err != nil {
		return "unknown"
	}
	if runtime.GOOS == "windows" && account.Uid == "S-1-5-18" {
		return "LocalSystem"
	}
	return account.Username
}

type daemonState struct {
	Retry           retrySeries `json:"retry,omitzero"`
	ActiveRun       *fleet.Run  `json:"active_run,omitempty"`
	traceJobs       map[string]string
	terminal        cliTarget
	Live            liveState `json:"console_live,omitzero"`
	cyclePoints     []fleet.Point
	cyclePointCount int
	cycleUploaded   int64         // bytes across completed jobs in the current scheduled backup
	ConsoleEvents   []fleet.Event `json:"console_events,omitempty"`
	WatchCursor     string        `json:"watch_cursor,omitempty"`
	PendingChanges  time.Time     `json:"pending_changes,omitempty"`
	// A manual partial point updates the displayed result only. Preserve the
	// previous agent cadence, including any retry already due.
	beforeManualPartial  *time.Time
	ProtectionSince      time.Time            `json:"protection_since"`
	CompletedAt          time.Time            `json:"completed_at,omitempty"`
	LastComplete         time.Time            `json:"last_complete"`
	LastPartial          time.Time            `json:"last_partial"`
	Account              string               `json:"account,omitempty"`
	PID                  int                  `json:"pid"`
	Version              string               `json:"version,omitempty"`
	Started              time.Time            `json:"started,omitempty"`
	Next                 time.Time            `json:"next_backup,omitempty"`
	LastAttempt          time.Time            `json:"last_attempt,omitempty"`
	LastSuccess          time.Time            `json:"last_success,omitempty"`
	LastCancelled        time.Time            `json:"last_cancelled,omitempty"`
	LastError            string               `json:"last_error,omitempty"`
	BackupDeferred       string               `json:"backup_deferred,omitempty"`
	SkippedLockedFiles   int64                `json:"skipped_locked_files,omitempty"`
	Omission             string               `json:"omission,omitempty"`
	SkippedSourceEntries int64                `json:"skipped_source_entries,omitempty"`
	Running              string               `json:"running,omitempty"`
	BackupID             string               `json:"backup_id,omitempty"`
	BackupProgress       *AgentBackupProgress `json:"backup_progress,omitempty"`
	Verify               taskState            `json:"verify,omitempty"`
	Prune                taskState            `json:"prune,omitempty"`
}

type taskState struct {
	Retry       retrySeries `json:"retry,omitzero"`
	Next        time.Time   `json:"next,omitempty"`
	LastAttempt time.Time   `json:"last_attempt,omitempty"`
	LastSuccess time.Time   `json:"last_success,omitempty"`
	LastError   string      `json:"last_error,omitempty"`
	Period      string      `json:"period,omitempty"`
}

func daemonStatePath(cacheDir string) string { return filepath.Join(cacheDir, "daemon-state.json") }
func daemonLockPath(cacheDir string) string  { return filepath.Join(cacheDir, "daemon.lock") }

func daemonStatusMode(cacheDir string) (os.FileMode, error) {
	info, err := os.Stat(cacheDir)
	if err != nil {
		return 0, err
	}
	// Error messages in state can contain source paths. Share them with the
	// desktop user only when the parent directory is already private.
	if info.Mode().Perm()&0077 != 0 {
		return 0600, nil
	}
	return 0644, nil
}

func readDaemonState(cacheDir string) (daemonState, error) {
	var state daemonState
	data, err := readDaemonStateFile(daemonStatePath(cacheDir))
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, fmt.Errorf("read daemon state: %w", err)
	}
	// Infer the last known outcome when upgrading a pre-split state.
	if state.SkippedLockedFiles+state.SkippedSourceEntries > 0 {
		if state.LastSuccess.After(state.LastPartial) {
			state.LastPartial = state.LastSuccess
		}
	} else if state.CompletedAt.IsZero() && state.LastSuccess.After(state.LastComplete) {
		state.LastComplete = state.LastSuccess
	}
	return state, nil
}

func saveDaemonState(cacheDir string, state daemonState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return saveAgentRecord(cacheDir, daemonStatePath(cacheDir), data)
}

// Enrolled agents poll every two seconds. Avoid a durable replacement
// of the same idle record on each poll. Transitions and active progress
// still use the ordinary synchronous writer. Refresh at least every 30s.
func savePolledState(cacheDir string, state daemonState, now time.Time) error {
	if state.Running != "" || runtime.GOOS == "windows" {
		return saveDaemonState(cacheDir, state)
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	path := daemonStatePath(cacheDir)
	if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() && st.Size() == int64(len(data)) {
		age := now.Sub(st.ModTime())
		if age >= 0 && age < 30*time.Second {
			mode, err := daemonStatusMode(cacheDir)
			if err != nil {
				return err
			}
			if st.Mode().Perm() == mode {
				if old, err := readDaemonStateFile(path); err == nil && bytes.Equal(data, old) {
					return nil
				}
			}
		}
	}
	return saveAgentRecord(cacheDir, path, data)
}

func saveAgentRecord(cacheDir, path string, data []byte) error {
	mode, err := daemonStatusMode(cacheDir)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(cacheDir, ".daemon-state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = privatefile.ApplyDirectoryACL(tmp.Name(), cacheDir); err != nil {
		tmp.Close()
		return err
	}
	// The desktop app and the privileged agent use the same private cache
	// directory on macOS. Its owner must be able to read agent status.
	if err = tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return publishDaemonState(tmp.Name(), path)
}

func manualBackupPath(cacheDir string) string { return filepath.Join(cacheDir, "last-manual-backup") }

type captureKey struct{}

func recordCapture(ctx context.Context, t time.Time) {
	if dst, _ := ctx.Value(captureKey{}).(*time.Time); dst != nil && !t.IsZero() && (dst.IsZero() || t.Before(*dst)) {
		*dst = t
	}
}
func (s daemonState) completion() time.Time {
	if !s.CompletedAt.IsZero() {
		return s.CompletedAt
	}
	return s.LastComplete
}
func (s *daemonState) complete(finished, captured time.Time) {
	s.CompletedAt = finished
	s.LastComplete = finished
	if !captured.IsZero() && captured.Before(finished) {
		s.LastComplete = captured
	}
}
func saveManualCapture(dir string, when, captured time.Time) error {
	if captured.IsZero() || !captured.Before(when) {
		return saveManualBackup(dir, when)
	}
	return saveAgentRecord(dir, manualBackupPath(dir), []byte(when.UTC().Format(time.RFC3339Nano)+" "+captured.UTC().Format(time.RFC3339Nano)))
}
func saveManualBackup(cacheDir string, when time.Time) error {
	return saveAgentRecord(cacheDir, manualBackupPath(cacheDir), []byte(when.UTC().Format(time.RFC3339Nano)))
}

type partialRecord struct {
	Omission             string
	When                 time.Time
	SkippedLockedFiles   int64
	SkippedSourceEntries int64
}

func saveManualPartial(cacheDir string, when time.Time, p PartialBackupError) error {
	data, err := json.Marshal(partialRecord{p.omission(), when.UTC(), p.SkippedLockedFiles, p.SkippedSourceEntries})
	if err != nil {
		return err
	}
	return saveAgentRecord(cacheDir, filepath.Join(cacheDir, "last-manual-partial"), data)
}

func (s daemonState) withManualBackup(cacheDir string) daemonState {
	var p partialRecord
	if data, err := readDaemonStateFile(filepath.Join(cacheDir, "last-manual-partial")); err == nil && json.Unmarshal(data, &p) == nil && p.When.After(s.LastPartial) {
		s.LastPartial = p.When
		if p.When.After(s.LastSuccess) {
			previous := s.LastSuccess
			s.beforeManualPartial = &previous
			s.LastSuccess = p.When
			s.Omission = p.Omission
			s.SkippedLockedFiles, s.SkippedSourceEntries = p.SkippedLockedFiles, p.SkippedSourceEntries
			if p.When.After(s.LastAttempt) {
				s.LastError, s.BackupDeferred = "", ""
			}
		}
	}
	data, err := readDaemonStateFile(manualBackupPath(cacheDir))
	if err != nil {
		return s
	}
	stamp, source, has := strings.Cut(string(data), " ")
	manual, err := time.Parse(time.RFC3339Nano, stamp)
	var captured time.Time
	if has {
		var e error
		captured, e = time.Parse(time.RFC3339Nano, source)
		if e != nil {
			return s
		}
	}
	if err == nil && manual.After(s.completion()) {
		s.complete(manual, captured)
	}
	if err == nil && manual.After(s.LastSuccess) {
		s.LastSuccess = manual
		s.Omission = ""
		s.SkippedLockedFiles, s.SkippedSourceEntries = 0, 0
		if manual.After(s.LastAttempt) {
			s.LastError, s.BackupDeferred = "", ""
		}
	}
	return s
}

func daemonLock(cacheDir string) (*os.File, error) {
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return nil, err
	}
	mode, err := daemonStatusMode(cacheDir)
	if err != nil {
		return nil, err
	}
	file, err := openDaemonLockFile(cacheDir, mode)
	if err != nil {
		return nil, err
	}
	if err := privatefile.ApplyDirectoryACL(file.Name(), cacheDir); err != nil {
		file.Close()
		return nil, err
	}
	if err := file.Chmod(mode); err != nil {
		file.Close()
		return nil, err
	}
	if err := filelock.Lock(file); err != nil {
		file.Close()
		if errors.Is(err, filelock.ErrBusy) {
			return nil, errors.New("daemon is already running for this cache directory")
		}
		return nil, err
	}
	return file, nil
}

func daemonRunning(cacheDir string) (bool, error) {
	file, err := os.Open(daemonLockPath(cacheDir))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer file.Close()
	if err := filelock.ProbeShared(file); err != nil {
		if errors.Is(err, filelock.ErrBusy) {
			return true, nil
		}
		return false, err
	}
	_ = filelock.Unlock(file)
	return false, nil
}

func dailyAt(now time.Time, clock string) time.Time {
	hour := int(clock[0]-'0')*10 + int(clock[1]-'0')
	minute := int(clock[3]-'0')*10 + int(clock[4]-'0')
	return time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
}

func sameDay(a, b time.Time) bool {
	a = a.In(b.Location())
	return a.Year() == b.Year() && a.YearDay() == b.YearDay()
}

func (s daemonState) lastHandledBackup() time.Time {
	last := s.LastSuccess
	if s.beforeManualPartial != nil {
		last = *s.beforeManualPartial
		if s.completion().After(last) {
			last = s.completion()
		}
	}
	if s.LastCancelled.After(last) {
		return s.LastCancelled
	}
	return last
}

func nextDaemonBackup(now time.Time, state daemonState, backupTime string) time.Time {
	last := state.lastHandledBackup()
	if state.LastAttempt.After(last) {
		retry := state.LastAttempt.Add(state.Retry.delay())
		if now.Before(retry) {
			return retry
		}
		return now
	}
	if last.IsZero() {
		return now
	}
	if sameDay(last, now) || last.After(now) {
		return dailyAt(now.AddDate(0, 0, 1), backupTime)
	}
	today := dailyAt(now, backupTime)
	yesterday := now.AddDate(0, 0, -1)
	if sameDay(last, yesterday) && now.Before(today) {
		return today
	}
	return now // catch up after a missed backup
}

func plannedBackup(now time.Time, state daemonState, c Config) time.Time {
	if c.BackupInterval == "off" {
		return time.Time{}
	}
	if c.BackupInterval == "" || c.BackupInterval == "daily" {
		next := nextDaemonBackup(now, state, c.BackupTime)
		if next.Before(c.consoleNotBefore) {
			return c.consoleNotBefore
		}
		return next
	}
	interval, _ := parseScheduleInterval(c.BackupInterval) // validated by readConfig
	last := state.lastHandledBackup()
	if state.LastAttempt.After(last) {
		return state.LastAttempt.Add(state.Retry.delay())
	}
	if last.IsZero() {
		return now
	}
	next := last.Add(interval)
	if next.Before(c.consoleNotBefore) {
		return c.consoleNotBefore
	}
	return next
}

// Compute against the current configuration even if the agent has not yet
// published a fresh state file after a schedule edit.
func (state *daemonState) recordCleanup(c Config, finished time.Time) {
	state.Prune.LastSuccess, state.Prune.LastError = finished, ""
	// Sampling does not exercise phrase recovery or clear an earlier failure.
	if c.RestoreDrill == "sample" && !c.CheckRecoveryPhrase && state.Verify.LastError == "" {
		state.Verify.LastSuccess = finished
	}
}
func scheduledBackupStatus(now time.Time, state daemonState, c Config) (next time.Time, retry bool) {
	if state.PID == 0 || state.Running == "backup" || backupScheduleLabel(c) == "off" {
		return time.Time{}, false
	}
	next = plannedBackup(now, state, c)
	if next.Equal(now) && !state.Next.IsZero() && !state.Next.After(now) {
		next = state.Next // Keep an already-due time stable across status reads.
	}
	if c.PauseUntil.After(now) && c.PauseUntil.After(next) {
		return c.PauseUntil, false
	}
	return next, state.LastAttempt.After(state.lastHandledBackup())
}

func plannedMaintenance(now time.Time, state taskState, period string) taskState {
	interval, _ := parseScheduleInterval(period) // validated by readConfig
	if interval == 0 {
		state.Next = time.Time{}
		state.Period = period
		return state
	}
	if state.LastAttempt.After(state.LastSuccess) {
		state.Next = state.LastAttempt.Add(state.Retry.delay())
	} else if !state.LastSuccess.IsZero() {
		state.Next = state.LastSuccess.Add(interval)
	} else if state.Next.IsZero() || state.Period != period {
		state.Next = now.Add(interval)
	}
	state.Period = period
	return state
}

func nextDaemonTask(state daemonState) (string, time.Time) {
	name, next := "", time.Time{}
	for _, candidate := range []struct {
		name string
		next time.Time
	}{
		{"backup", state.Next}, {"verify", state.Verify.Next}, {"prune", state.Prune.Next},
	} {
		if candidate.next.IsZero() {
			continue
		}
		if next.IsZero() || candidate.next.Before(next) {
			name, next = candidate.name, candidate.next
		}
	}
	return name, next
}

// Only the local scheduler retries a busy repository. Keep a deferred
// attempt out of the completed event stream, also after a daemon restart.
// A CLI or console-triggered one-shot operation still reports its failure.
func finishScheduledCycle(state *daemonState, task string, started, finished time.Time, err error) {
	if errors.Is(err, ErrRepositoryBusy) {
		state.ActiveRun = nil
		return
	}
	rememberCycle(state, task, started, finished, err)
}

func recordDaemonDeferral(state *daemonState, task string, when time.Time, reason string) {
	switch task {
	case "backup":
		state.LastAttempt, state.BackupDeferred = when, reason
	case "verify":
		state.Verify.LastAttempt = when
	case "prune":
		state.Prune.LastAttempt = when
	}
}

func validateAgentTasks(c Config) error {
	if len(c.Jobs) == 0 && backupScheduleLabel(c) != "off" {
		return errors.New("configure at least one backup before starting the agent, or set backup_interval: off")
	}
	return nil
}

func configFileChanged(path string, previous os.FileInfo) bool {
	current, err := os.Stat(path)
	if err != nil {
		return previous != nil
	}
	return previous == nil || !os.SameFile(previous, current) || !previous.ModTime().Equal(current.ModTime()) || previous.Size() != current.Size()
}

func waitDaemonConfig(ctx context.Context, drain <-chan struct{}, path string, previous os.FileInfo, wait time.Duration) {
	deadline := time.Now().Round(0).Add(wait)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	poll := time.NewTicker(daemonConfigPoll)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-drain:
			return
		case <-liveSignal(path):
			return
		case <-timer.C:
			return
		case <-poll.C:
			if time.Now().Round(0).After(deadline) || configFileChanged(path, previous) {
				return
			}
		}
	}
}

func runDaemon(ctx context.Context, configPath string, out, log io.Writer) error {
	return runDaemonUntilRestart(ctx, nil, nil, configPath, out, log)
}

type scheduledTaskKey struct{}

func isScheduledTask(ctx context.Context) bool {
	return ctx.Value(scheduledTaskKey{}) != nil
}

func runDaemonUntilRestart(ctx context.Context, drain <-chan struct{}, slots chan struct{}, configPath string, out, log io.Writer) error {
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	if err := validateRootOperationState(c); err != nil {
		return err
	}
	if c.LocalVault == "" {
		return errors.New("initialize the repository before starting the daemon")
	}
	if err := validateAgentTasks(c); err != nil {
		return err
	}
	if _, err := os.Stat(c.LocalVault); err != nil {
		return fmt.Errorf("initialize the repository before starting the daemon: %w", err)
	}
	lock, err := daemonLock(c.CacheDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := readDaemonState(c.CacheDir)
	if err != nil {
		return err
	}
	base, _ := ctx.Value(liveProfileKey{}).(string)
	if base == "" {
		base = configPath
	}
	unregister := registerLive(configPath)
	defer unregister()
	var live liveRunner
	defer live.stop()
	if state.Live.Result == "running" {
		state.Live.Result = "interrupted"
	}
	if state.ActiveRun != nil && state.Running != "" {
		rememberCycle(&state, state.Running, state.ActiveRun.At, time.Now(), context.Canceled)
	}
	state.Live.Origin, state.Live.Source = "", ""
	state.Account = agentIdentity()
	state.PID, state.Started, state.Version = os.Getpid(), time.Now(), Version
	state.Running, state.BackupID, state.BackupProgress = "", "", nil
	journal := newRunLog(log)
	journal.protect(c)
	executable, _ := os.Executable()
	initialBinary, _ := os.Stat(executable)
	defer func() {
		state.PID = 0
		state.Next = time.Time{}
		state.Running, state.BackupID, state.BackupProgress = "", "", nil
		if err := saveDaemonState(c.CacheDir, state); err != nil {
			journal.warn("Could not save final daemon state: %v", err)
		}
		journal.info("Daemon stopped.")
	}()
	held := false
	releaseSlot := func() {
		if held {
			<-slots
			held = false
		}
	}
	defer releaseSlot()
	var nextReport, nextPowerCheck time.Time
	var battery bool
	var triggers backupTriggers
	defer triggers.stop()
	journal.info("Agent started: backup=%s, verify=%s, prune=%s.", backupScheduleLabel(c), maintenanceScheduleLabel(c.VerifyInterval), maintenanceScheduleLabel(c.PruneInterval))
	for {
		releaseSlot()
		select {
		case <-ctx.Done():
			return nil
		case <-drain:
			return nil
		default:
		}
		if (executable == "/usr/local/bin/sovrel" || runtime.GOOS == "darwin" && executable == macProtectedCLI) && initialBinary != nil {
			if current, err := os.Stat(executable); err == nil && !os.SameFile(initialBinary, current) {
				journal.info("Installed binary changed; restarting after the current backup.")
				return nil // systemd restarts the daemon with the new executable
			}
		}
		configInfo, _ := os.Stat(configPath)
		updated, err := readConfig(configPath)
		if errors.Is(err, os.ErrNotExist) && PlanRemoved(configPath) {
			return nil
		}
		configUnavailable := err != nil
		if err != nil {
			journal.warn("Configuration unavailable: %v", err)
			state.LastError = journal.redact(err.Error())
		} else if updated.CacheDir != c.CacheDir {
			return errors.New("cache_dir changed; restart the daemon to use the new state directory")
		} else {
			c = effectiveSchedule(configPath, updated)
			journal.protect(c)
			now := time.Now()
			if c.BackupInterval == "off" {
				state.ProtectionSince = time.Time{}
			} else if state.ProtectionSince.IsZero() {
				state.ProtectionSince = now
			}
			visible := state.withManualBackup(c.CacheDir)
			if visible.lastHandledBackup().After(state.LastAttempt) {
				state.Retry = retrySeries{}
			}
			state.wakeDestination(c, now)
			visible.Retry = state.Retry
			state.Next = plannedBackup(now, visible, c)
			state.Verify = plannedMaintenance(now, state.Verify, c.VerifyInterval)
			state.Prune = plannedMaintenance(now, state.Prune, c.PruneInterval)
			if c.CleanupPaused {
				state.Prune.Next = time.Time{}
			}
		}
		if err := savePolledState(c.CacheDir, state, time.Now()); err != nil {
			return err
		}
		if configUnavailable {
			// A replacement can make Stat succeed while opening the same file
			// temporarily fails (notably a Windows sharing violation). Retry
			// even when its metadata does not change again.
			waitDaemonConfig(ctx, drain, configPath, configInfo, daemonConfigPoll)
			continue
		}
		now := time.Now()
		if c.PauseOnBattery && !now.Before(nextPowerCheck) {
			battery = onBattery(ctx)
			nextPowerCheck = now.Add(time.Minute)
		}
		if c.PauseOnBattery && battery {
			waitDaemonConfig(ctx, drain, configPath, configInfo, time.Minute)
			continue
		}
		if c.PauseUntil.After(now) {
			triggers.stop()
			waitDaemonConfig(ctx, drain, configPath, configInfo, min(c.PauseUntil.Sub(now), time.Minute))
			continue
		}
		forced := triggers.check(ctx, c, configPath, configInfo, now, state.withManualBackup(c.CacheDir), journal)
		if !state.PendingChanges.Equal(triggers.dirty) {
			state.PendingChanges = triggers.dirty
			if err := saveDaemonState(c.CacheDir, state); err != nil {
				return err
			}
		}
		task, next := nextDaemonTask(state)
		forced = forced && (state.Retry.Attempts == 0 || !state.Next.After(now) || state.Retry.Returned)
		if forced {
			task, next = "backup", now
		}
		if task == "" || next.After(now) {
			ran, err := live.poll(ctx, drain, slots, base, configPath, updated, &state, out, log, journal)
			if err != nil {
				return err
			}
			if ran {
				continue
			}
		}
		if task != "" && !next.After(now) {
			select {
			case <-drain:
				return nil
			default:
			}
			if slots != nil {
				// Wait in arrival order without marking a queued operation as running.
				select {
				case <-ctx.Done():
					return nil
				case <-drain:
					return nil
				case slots <- struct{}{}:
					held = true
				}
				now = time.Now()
				if task == "backup" && !forced && plannedBackup(now, state.withManualBackup(c.CacheDir), c).After(now) {
					continue
				}
				select {
				case <-drain:
					return nil
				default:
				}
			}
			if configFileChanged(configPath, configInfo) {
				continue
			}
			state.Running = task
			var picked map[string]bool
			count := len(updated.Jobs)
			if task == "backup" {
				picked = triggers.selectChanged(configPath, updated, state, now, forced)
				if len(picked) > 0 {
					count = len(picked)
				}
			}
			state.beginReport(base, configPath, updated, task, now, count, 0)
			state.reportChanged(updated, picked)
			switch task {
			case "backup":
				if len(picked) == 0 {
					state.LastAttempt, state.Next = now, time.Time{}
				}
				state.BackupDeferred = ""
				state.BackupID = rand.Text()
			case "verify":
				state.Verify.LastAttempt, state.Verify.Next = now, time.Time{}
			case "prune":
				state.Prune.LastAttempt, state.Prune.Next = now, time.Time{}
			}
			if err := saveDaemonState(c.CacheDir, state); err != nil {
				return err
			}
			var command []string
			// Use the pre-scan watermark only after a complete backup. A
			// change racing with the traversal must be replayed on restart.
			var watchCursor string
			if task == "backup" && c.WatchChanges {
				watchCursor = sourceCursor(watchRoots(c))
			}
			taskCtx := ctx
			finishTask := func() {}
			switch task {
			case "backup":
				if len(picked) > 0 {
					journal.info("Change detected. Backing up %d of %d configured jobs. The full schedule is unchanged.", len(picked), len(updated.Jobs))
				} else {
					journal.info("Starting scheduled backup of all configured jobs...")
				}
				command = []string{"--config", configPath, "backup", "--all"}
				taskCtx, finishTask = watchBackupCancellation(ctx, c.CacheDir, state.BackupID)
				if len(picked) > 0 {
					taskCtx = context.WithValue(taskCtx, liveSelectionKey{}, liveSelection{Binding: binding(updated), Jobs: picked})
				}
				taskCtx = observeDaemonBackup(taskCtx, c.CacheDir, &state, journal)
			case "verify":
				journal.info("Starting scheduled repository verification...")
				command = []string{"--config", configPath, "verify"}
			case "prune":
				journal.info("Starting scheduled retention cleanup...")
				command = []string{"--config", configPath, "prune", "--apply"}
			}
			if task != "backup" && state.ActiveRun != nil {
				taskCtx = observeDaemonBackup(taskCtx, c.CacheDir, &state, journal)
			}
			var captured time.Time
			taskCtx = context.WithValue(taskCtx, captureKey{}, &captured)
			runErr := Run(context.WithValue(taskCtx, scheduledTaskKey{}, true), command, out, log)
			cancelled := errors.Is(runErr, context.Canceled) && errors.Is(context.Cause(taskCtx), errScheduledBackupCancelled)
			finishTask()
			if runErr != nil && ctx.Err() != nil {
				return nil
			}
			finished := time.Now()
			finishScheduledCycle(&state, task, now, finished, runErr)
			series := state.series(task)
			var omission PartialBackupError
			if runErr == nil || cancelled || errors.Is(runErr, ErrRepositoryBusy) || errors.As(runErr, &omission) {
				*series = retrySeries{}
			} else {
				series.record(scheduledCause(c, runErr), finished)
			}
			if len(picked) > 0 {
				state.Live.Started, state.Live.Origin, state.Live.Source = time.Time{}, "", ""
				triggers.lastExtra = finished
				if runErr == nil || cancelled {
					state.Running, state.BackupID, state.BackupProgress = "", "", nil
					state.PendingChanges = time.Time{}
					nextReport = time.Time{}
					if cancelled {
						journal.info("Change-triggered backup cancelled. The schedule remains active.")
					} else {
						journal.success("Changed jobs backed up. The full schedule is unchanged.")
					}
					continue
				}
				// Keep the durable pending marker. A retry must cover the whole plan.
				triggers.scope.note("")
			}
			if _, e := os.Lstat(readRecordPath(configPath + ".console")); e == nil {
				if runErr == nil && !forced && (task == "backup" || task == "verify") {
					if e = promoteAfterSuccess(configPath, task, now, finished); e != nil {
						journal.warn("Console change not applied. Check local permissions.")
					}
				}
			}
			state.Running, state.BackupID, state.BackupProgress = "", "", nil
			nextReport = time.Time{}
			if task == "backup" && runErr == nil {
				state.WatchCursor = watchCursor
			}
			if task == "backup" && (cancelled || runErr == nil) {
				state.PendingChanges = time.Time{}
			}
			if cancelled {
				state.LastCancelled, state.LastError = finished, ""
				journal.info("Scheduled backup cancelled. The schedule remains active.")
			} else if partial, ok := runErr.(PartialBackupError); task == "backup" && ok {
				if len(picked) == 0 {
					state.LastSuccess = finished
				}
				state.LastError, state.SkippedLockedFiles = "", partial.SkippedLockedFiles
				state.LastPartial = finished
				state.Omission = partial.omission()
				state.SkippedSourceEntries = partial.SkippedSourceEntries
				journal.warn("Scheduled %s: %v", task, partial)
			} else if runErr == nil {
				switch task {
				case "backup":
					state.LastSuccess, state.LastError, state.SkippedLockedFiles = finished, "", 0
					state.complete(finished, captured)
					state.SkippedSourceEntries = 0
					state.Omission = ""
				case "verify":
					state.Verify.LastSuccess, state.Verify.LastError = finished, ""
				case "prune":
					state.recordCleanup(c, finished)
				}
				journal.success("Scheduled %s completed successfully.", task)
			} else if errors.Is(runErr, ErrRepositoryBusy) {
				recordDaemonDeferral(&state, task, finished, journal.redact(runErr.Error()))
				journal.info("Scheduled %s deferred while the repository is in use. Retrying in %s.", task, daemonRetry)
			} else {
				switch task {
				case "backup":
					state.LastAttempt, state.LastError = finished, journal.redact(runErr.Error())
				case "verify":
					state.Verify.LastAttempt, state.Verify.LastError = finished, journal.redact(runErr.Error())
				case "prune":
					state.Prune.LastAttempt, state.Prune.LastError = finished, journal.redact(runErr.Error())
				}
				journal.warn("Scheduled %s failed (%s, attempt %d). Retrying in %s.", task, series.Reason, series.Attempts, series.delay())
			}
			continue
		}
		if c.Alerts != nil && !now.Before(nextReport) {
			nextReport = now.Add(5 * time.Minute)
			checkReports(ctx, c, state.withManualBackup(c.CacheDir), now, journal)
		}
		wait := time.Minute
		if !next.IsZero() {
			wait = min(time.Until(next), time.Minute)
		}
		if c.OnReconnect || c.WatchChanges || state.Retry.Absent || state.Verify.Retry.Absent || state.Prune.Retry.Absent {
			wait = min(wait, 10*time.Second)
		}
		if live.revision > 0 {
			wait = min(wait, 2*time.Second)
		}
		if wait <= 0 {
			continue
		}
		waitDaemonConfig(ctx, drain, configPath, configInfo, wait)
	}
}

func printControls(c Config, out io.Writer) {
	if c.PauseUntil.After(time.Now()) {
		fmt.Fprintf(out, "paused_until=%s\n", c.PauseUntil.Local().Format(time.RFC3339))
	}
	if c.CleanupPaused {
		fmt.Fprintln(out, "emergency_cleanup_hold=true")
	}
	if c.PauseOnBattery {
		fmt.Fprintln(out, "pause_on_battery=true")
	}
	if c.RateHours != "" {
		fmt.Fprintf(out, "transfer_hours=%s\n", c.RateHours)
	}
	fmt.Fprintf(out, "backup_on_reconnect=%t watch_changes=%t adaptive_workers=%t transfer_mib_per_second=%d quiet_backup=%t watch_paths=%d\n", c.OnReconnect, c.WatchChanges, c.Adaptive, c.RateMiB, c.QuietBackup, len(c.WatchPaths))
}

// The installed supervisor can be up before its first backup plan exists.
// Only classify the known installation path. A missing custom YAML file,
// damaged profile or broken symlink must still fail explicitly.
func missingPlanStatus(layout setupLayout, configPath string, out io.Writer, cause error) error {
	if filepath.Clean(configPath) != filepath.Clean(layout.config) {
		return cause
	}
	if _, err := os.Lstat(configPath); !errors.Is(err, os.ErrNotExist) {
		return cause
	}
	removed := PlanRemoved(configPath)
	if _, err := os.Lstat(layout.vault); !errors.Is(err, os.ErrNotExist) && !removed {
		return fmt.Errorf("the installed configuration is missing and the existing vault may need recovery. Restore the original configuration before starting a new plan: %w", cause)
	}
	plans, err := ListPlans(configPath)
	if err != nil {
		return err
	}
	if removed || len(plans) > 0 {
		fmt.Fprintf(out, "daemon=no_default_plan\nplans=%d\nRun sovrel plan list to check the remaining plans.\n", len(plans))
		return nil
	}
	if err := checkRegular(layout.public); err != nil {
		return cause
	}
	fmt.Fprintln(out, "daemon=unconfigured\nplans=0\nNo plan yet. Open CRDF Sovrel or run sovrel setup to configure backups.")
	return nil
}

func daemonStatus(configPath string, out io.Writer) error {
	c, err := readConfig(configPath)
	if errors.Is(err, os.ErrNotExist) {
		if layout, e := installedSetupLayout(); e == nil {
			return missingPlanStatus(layout, configPath, out, err)
		}
	}
	if err != nil {
		return err
	}
	if err := validateRootOperationState(c); err != nil {
		return err
	}
	running, err := daemonRunning(c.CacheDir)
	if err != nil {
		return err
	}
	state, err := readDaemonState(c.CacheDir)
	if err != nil {
		return err
	}
	state = state.withManualBackup(c.CacheDir)
	ready := running && state.PID > 0
	switch {
	case ready:
		fmt.Fprintf(out, "daemon=running pid=%d\n", state.PID)
		if state.Account != "" {
			fmt.Fprintf(out, "agent_account=%s\n", state.Account)
		}
		if state.Running != "" {
			fmt.Fprintf(out, "running=%s\n", state.Running)
		}
	case running:
		fmt.Fprintln(out, "daemon=starting")
	default:
		fmt.Fprintln(out, "daemon=stopped")
		if detail := readWindowsAgentFailure(configPath, state.Started); detail != "" {
			fmt.Fprintf(out, "agent_error=%s\n", detail)
		}
	}
	printControls(c, out)
	if pendingAlert(c) != "" {
		fmt.Fprintln(out, "cleanup_paused_for_review=true")
	}
	c = effectiveSchedule(configPath, c)
	fmt.Fprintf(out, "backup_time=%s\n", c.BackupTime)
	fmt.Fprintf(out, "backup_interval=%s\nverify_interval=%s\nprune_interval=%s\n", backupScheduleLabel(c), maintenanceScheduleLabel(c.VerifyInterval), maintenanceScheduleLabel(c.PruneInterval))
	if next, retry := scheduledBackupStatus(time.Now(), state, c); ready && !next.IsZero() {
		fmt.Fprintf(out, "next_backup=%s\n", next.In(time.Local).Format(time.RFC3339))
		if retry {
			fmt.Fprintln(out, "next_backup_is_retry=true")
		}
	}
	if !state.LastComplete.IsZero() {
		fmt.Fprintf(out, "last_success=%s\nlast_complete=%s\nlast_complete_age_seconds=%d\n", state.completion().Local().Format(time.RFC3339), state.LastComplete.Local().Format(time.RFC3339), max(0, int64(time.Since(state.LastComplete).Seconds())))
	}
	if !state.LastPartial.IsZero() {
		fmt.Fprintf(out, "last_partial=%s\n", state.LastPartial.Local().Format(time.RFC3339))
	}
	fmt.Fprintf(out, "protection_overdue=%t\n", ProtectionOverdue(time.Now(), backupScheduleLabel(c), c.ProtectionMaxAge, state.LastComplete, state.ProtectionSince))
	if ready && state.BackupDeferred != "" && backupScheduleLabel(c) != "off" {
		fmt.Fprintf(out, "backup_deferred=%s\n", state.BackupDeferred)
	}
	if state.SkippedLockedFiles > 0 {
		fmt.Fprintf(out, "last_backup_skipped_locked_files=%d\n", state.SkippedLockedFiles)
	}
	if state.SkippedSourceEntries > 0 {
		fmt.Fprintf(out, "last_backup_skipped_source_entries=%d\n", state.SkippedSourceEntries)
	}
	if ready && !state.Verify.Next.IsZero() {
		if state.Verify.Next.Before(c.PauseUntil) {
			state.Verify.Next = c.PauseUntil
		}
		fmt.Fprintf(out, "next_verify=%s\n", state.Verify.Next.In(time.Local).Format(time.RFC3339))
	}
	if ready && !state.Prune.Next.IsZero() {
		if state.Prune.Next.Before(c.PauseUntil) {
			state.Prune.Next = c.PauseUntil
		}
		fmt.Fprintf(out, "next_prune=%s\n", state.Prune.Next.In(time.Local).Format(time.RFC3339))
	}
	if !state.Verify.LastSuccess.IsZero() {
		fmt.Fprintf(out, "last_verify=%s\n", state.Verify.LastSuccess.In(time.Local).Format(time.RFC3339))
	}
	if !state.Prune.LastSuccess.IsZero() {
		fmt.Fprintf(out, "last_prune=%s\n", state.Prune.LastSuccess.In(time.Local).Format(time.RFC3339))
	}
	if state.LastError != "" {
		fmt.Fprintf(out, "last_error=%s\n", state.LastError)
	}
	if state.Verify.LastError != "" {
		fmt.Fprintf(out, "last_verify_error=%s\n", state.Verify.LastError)
	}
	if state.Prune.LastError != "" {
		fmt.Fprintf(out, "last_prune_error=%s\n", state.Prune.LastError)
	}
	return nil
}

func enableAgentService(ctx context.Context, configPath, account string, out io.Writer) error {
	if err := enableDaemon(ctx, configPath, account, out); err != nil {
		return err
	}
	if err := os.Remove(configPath + ".agent-disabled"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear the agent preference: %w", err)
	}
	return nil
}

func runDaemonCommand(ctx context.Context, configPath string, args []string, out, log io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "pair", "permissions", "connection", "unpair", "control":
			return consoleCommand(ctx, configPath, args, os.Stdin, out)
		}
	}
	if len(args) > 0 && args[0] == "schedule" {
		return runDaemonSchedule(configPath, args[1:], out, log)
	}
	if len(args) == 2 && args[0] == "run" && args[1] == "--all" {
		return runPlanSupervisor(ctx, configPath, out, log)
	}
	if len(args) == 3 && args[0] == "enable" && args[1] == "--user" {
		return enableAgentService(ctx, configPath, args[2], out)
	}
	if len(args) > 0 && args[0] == "migrate" {
		return migrateAgent(ctx, configPath, args[1:], out)
	}
	if len(args) == 1 && args[0] == "secure" {
		return secureAgentProfile(ctx, configPath, out)
	}
	if len(args) != 1 {
		return errors.New("use agent run [--all], status, schedule, enable [--user sovrel|root], disable, migrate, or secure")
	}
	switch args[0] {
	case "run":
		if filepath.Clean(configPath) == filepath.Clean(DefaultConfigPath()) ||
			runtime.GOOS == "darwin" && filepath.Clean(configPath) == "/Library/Application Support/Sovrel/config.yaml" {
			return runPlanSupervisor(ctx, configPath, out, log)
		}
		watch, stop := context.WithCancel(ctx)
		defer stop()
		go monitorConsole(watch, configPath, log)
		return runDaemon(ctx, configPath, out, log)
	case "status":
		return daemonStatus(configPath, out)
	case "enable":
		account := "root"
		if runtime.GOOS == "darwin" && filepath.Clean(configPath) == macDesktopConfig {
			account = "sovrel"
		}
		return enableAgentService(ctx, configPath, account, out)
	case "disable":
		layout, err := installedSetupLayout()
		if err != nil {
			return err
		}
		if err := disableDaemon(ctx, configPath, out); err != nil {
			return err
		}
		marker := layout.config + ".agent-disabled"
		if runtime.GOOS == "darwin" {
			marker = filepath.Clean(configPath) + ".agent-disabled"
		}
		f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(err, os.ErrExist) {
			return checkRegular(marker)
		}
		if err != nil {
			return fmt.Errorf("save the agent preference: %w", err)
		}
		if err := privatefile.RestrictOpen(f, 0600); err != nil {
			_ = f.Close()
			_ = os.Remove(marker)
			return fmt.Errorf("protect the agent preference: %w", err)
		}
		return f.Close()
	default:
		return fmt.Errorf("unknown daemon command %q", args[0])
	}
}
