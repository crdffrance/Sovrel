package app

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"sovrel.local/sovrel/internal/fleet"
)

type missingResource struct {
	error
	reason string
}

func (m missingResource) Unwrap() error { return m.error }

func identifyMissing(err error, category string) error {
	if errors.Is(err, os.ErrNotExist) {
		return missingResource{err, category}
	}
	return err
}

func scheduledCause(c Config, err error) string {
	var missing missingResource
	if errors.As(err, &missing) {
		return missing.reason
	}
	var path *os.PathError
	if errors.Is(err, os.ErrNotExist) && errors.As(err, &path) && filepath.IsAbs(path.Path) {
		for _, j := range c.Jobs {
			for _, r := range j.Roots {
				if rel, e := filepath.Rel(r.Path, path.Path); e == nil && filepath.IsLocal(rel) {
					return "source"
				}
			}
		}
	}
	return faultCode(err)
}

type retrySeries struct {
	Reason           string
	Attempts         int
	Since            time.Time
	Returned, Absent bool
}

func (r *retrySeries) record(reason string, now time.Time) {
	if r.Reason != reason || r.Since.IsZero() || r.Since.After(now) {
		*r = retrySeries{Reason: reason, Since: now}
	}
	r.Returned = false
	r.Absent = false
	r.Attempts = min(999999, max(0, r.Attempts)) + 1
}

func (r retrySeries) delay() time.Duration {
	switch r.Reason {
	case "io", "denied", "space", "quota", "readonly", "certificate", "vault", "missing", "source", "sql-exit":
		// Back off repeated local failures, including an unresolved integrity
		// latch. Keep the first retry prompt and allow immediate manual checks.
		return min(12*time.Hour, daemonRetry<<min(6, max(0, r.Attempts-1)))
	case "destination", "header", "network", "timeout", "dns":
		if r.Returned {
			return 0
		}
		return daemonRetry << min(3, max(0, r.Attempts-1))
	}
	return daemonRetry
}

func (s *daemonState) series(task string) *retrySeries {
	switch task {
	case "verify":
		return &s.Verify.Retry
	case "prune":
		return &s.Prune.Retry
	default:
		return &s.Retry
	}
}

// This only advances a failed task already due for a retry. The marker
// is a wakeup hint, never permission to write or initialize a repository.
// Ordinary open, identity, lock, policy and retention checks still apply.
func (s *daemonState) wakeDestination(c Config, now time.Time) {
	if c.Repository.LocalPath == "" || c.PauseUntil.After(now) {
		return
	}
	checked, ready, absent := false, false, false
	for _, task := range []string{"backup", "verify", "prune"} {
		if task == "backup" && c.BackupInterval == "off" ||
			task == "verify" && c.VerifyInterval == "off" ||
			task == "prune" && (c.PruneInterval == "off" || c.CleanupPaused) {
			continue
		}
		r := s.series(task)
		if r.Returned || (r.Reason != "destination" && r.Reason != "header") {
			continue
		}
		if !checked {
			checked = true
			root, err := os.OpenRoot(c.Repository.LocalPath)
			if err == nil {
				defer root.Close()
				marker := filepath.Join(filepath.FromSlash(c.Repository.Prefix), "repo", "recovery-v1")
				var st os.FileInfo
				st, err = root.Lstat(marker)
				ready = err == nil && st.Mode().IsRegular()
			}
			absent = errors.Is(err, os.ErrNotExist)
		}
		if absent {
			r.Absent = true
		}
		if ready && r.Absent {
			r.Returned = true
		}
	}
}

func (s daemonState) retryStatus() *fleet.RetryStatus {
	for _, task := range []string{"backup", "verify", "prune"} {
		r := s.series(task)
		next, last := s.Next, s.LastError
		if task == "verify" {
			next, last = s.Verify.Next, s.Verify.LastError
		}
		if task == "prune" {
			next, last = s.Prune.Next, s.Prune.LastError
		}
		if last == "" || next.IsZero() || s.Running == task {
			continue
		}
		item := &fleet.RetryStatus{Reason: r.Reason, Attempts: r.Attempts, Since: r.Since, Next: next, Task: task}
		if item.Valid() {
			return item
		}
	}
	return nil
}

func stripRetries(report *fleet.Report) bool {
	changed := false
	for _, p := range report.Plans {
		if l := p.Live; l != nil && l.Ops != nil && l.Ops.Retry != nil {
			l.Ops.Retry = nil
			changed = true
		}
	}
	return changed
}

func drillMillis(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return max(1, d.Milliseconds())
}
