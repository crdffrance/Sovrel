package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const daemonRetry = 15 * time.Minute

type daemonState struct {
	PID         int       `json:"pid"`
	Started     time.Time `json:"started,omitempty"`
	Next        time.Time `json:"next_backup,omitempty"`
	LastAttempt time.Time `json:"last_attempt,omitempty"`
	LastSuccess time.Time `json:"last_success,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
}

func daemonStatePath(cacheDir string) string { return filepath.Join(cacheDir, "daemon-state.json") }
func daemonLockPath(cacheDir string) string  { return filepath.Join(cacheDir, "daemon.lock") }

func readDaemonState(cacheDir string) (daemonState, error) {
	var state daemonState
	data, err := os.ReadFile(daemonStatePath(cacheDir))
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, fmt.Errorf("read daemon state: %w", err)
	}
	return state, nil
}

func saveDaemonState(cacheDir string, state daemonState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(cacheDir, ".daemon-state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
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
	return os.Rename(tmp.Name(), daemonStatePath(cacheDir))
}

func daemonLock(cacheDir string) (*os.File, error) {
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(daemonLockPath(cacheDir), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("daemon is already running for this cache directory")
		}
		return nil, err
	}
	return file, nil
}

func daemonRunning(cacheDir string) (bool, error) {
	file, err := os.OpenFile(daemonLockPath(cacheDir), os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return true, nil
		}
		return false, err
	}
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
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

func nextDaemonBackup(now time.Time, state daemonState, backupTime string) time.Time {
	if state.LastAttempt.After(state.LastSuccess) {
		retry := state.LastAttempt.Add(daemonRetry)
		if now.Before(retry) {
			return retry
		}
		return now
	}
	if state.LastSuccess.IsZero() {
		return now
	}
	if sameDay(state.LastSuccess, now) || state.LastSuccess.After(now) {
		return dailyAt(now.AddDate(0, 0, 1), backupTime)
	}
	today := dailyAt(now, backupTime)
	yesterday := now.AddDate(0, 0, -1)
	if sameDay(state.LastSuccess, yesterday) && now.Before(today) {
		return today
	}
	return now // catch up after a missed backup
}

func runDaemon(ctx context.Context, configPath string, out, log io.Writer) error {
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	if c.LocalVault == "" {
		return errors.New("initialize the repository before starting the daemon")
	}
	if len(c.Jobs) == 0 {
		return errors.New("configure at least one backup before starting the daemon")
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
	state.PID, state.Started = os.Getpid(), time.Now()
	journal := newRunLog(log)
	journal.protect(c)
	executable, _ := os.Executable()
	initialBinary, _ := os.Stat(executable)
	defer func() {
		state.PID = 0
		state.Next = time.Time{}
		if err := saveDaemonState(c.CacheDir, state); err != nil {
			journal.warn("Could not save final daemon state: %v", err)
		}
		journal.info("Daemon stopped.")
	}()
	journal.info("Daemon started; daily backup time %s (server local time).", c.BackupTime)
	for {
		if ctx.Err() != nil {
			return nil
		}
		if executable == "/usr/local/bin/sovrel" && initialBinary != nil {
			if current, err := os.Stat(executable); err == nil && !os.SameFile(initialBinary, current) {
				journal.info("Installed binary changed; restarting after the current backup.")
				return nil // systemd restarts the daemon with the new executable
			}
		}
		updated, err := readConfig(configPath)
		if err != nil {
			journal.warn("Configuration unavailable: %v", err)
			state.LastError = journal.redact(err.Error())
			state.Next = time.Now().Add(time.Minute)
		} else if updated.CacheDir != c.CacheDir {
			return errors.New("cache_dir changed; restart the daemon to use the new state directory")
		} else {
			c = updated
			journal.protect(c)
			state.Next = nextDaemonBackup(time.Now(), state, c.BackupTime)
		}
		if err := saveDaemonState(c.CacheDir, state); err != nil {
			return err
		}
		now := time.Now()
		if !state.Next.After(now) {
			state.LastAttempt = now
			state.Next = time.Time{}
			if err := saveDaemonState(c.CacheDir, state); err != nil {
				return err
			}
			journal.info("Starting scheduled backup of all configured jobs...")
			backupErr := Run(ctx, []string{"--config", configPath, "backup", "--all"}, out, log)
			if ctx.Err() != nil {
				return nil
			}
			if backupErr == nil {
				state.LastSuccess = time.Now()
				state.LastError = ""
				journal.info("Scheduled backup completed successfully.")
			} else {
				state.LastAttempt = time.Now() // retry delay begins when the failed run ends
				state.LastError = journal.redact(backupErr.Error())
				journal.warn("Scheduled backup failed; retrying in %s.", daemonRetry)
			}
			continue
		}
		wait := min(time.Until(state.Next), time.Minute)
		if wait <= 0 {
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func daemonStatus(configPath string, out io.Writer) error {
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	state, err := readDaemonState(c.CacheDir)
	if err != nil {
		return err
	}
	running, err := daemonRunning(c.CacheDir)
	if err != nil {
		return err
	}
	if running {
		fmt.Fprintf(out, "daemon=running pid=%d\n", state.PID)
		if state.Next.IsZero() && !state.LastAttempt.IsZero() {
			fmt.Fprintln(out, "backup=running")
		}
	} else {
		fmt.Fprintln(out, "daemon=stopped")
	}
	fmt.Fprintf(out, "backup_time=%s\n", c.BackupTime)
	if running && !state.Next.IsZero() {
		fmt.Fprintf(out, "next_backup=%s\n", state.Next.In(time.Local).Format(time.RFC3339))
	}
	if !state.LastSuccess.IsZero() {
		fmt.Fprintf(out, "last_success=%s\n", state.LastSuccess.In(time.Local).Format(time.RFC3339))
	}
	if state.LastError != "" {
		fmt.Fprintf(out, "last_error=%s\n", state.LastError)
	}
	return nil
}

func runDaemonCommand(ctx context.Context, configPath string, args []string, out, log io.Writer) error {
	if len(args) == 3 && args[0] == "enable" && args[1] == "--user" {
		return enableDaemon(ctx, configPath, args[2], out)
	}
	if len(args) != 1 {
		return errors.New("use daemon run, daemon status, daemon enable [--user sovrel|root], or daemon disable")
	}
	switch args[0] {
	case "run":
		return runDaemon(ctx, configPath, out, log)
	case "status":
		return daemonStatus(configPath, out)
	case "enable":
		return enableDaemon(ctx, configPath, "sovrel", out)
	case "disable":
		return disableDaemon(ctx, out)
	default:
		return fmt.Errorf("unknown daemon command %q", args[0])
	}
}
