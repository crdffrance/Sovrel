package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/fleet"
)

type changeScopeKey struct{}
type watchedRoot struct{ dir, job string }

// One bit per local job, regardless of event rate. The watcher never gets
// to grant access to new paths, select individual files or declare a file
// unchanged. Unknown paths and journal discontinuities always win.
type changeScope struct {
	mu    sync.Mutex
	roots []watchedRoot
	// A bounded ring for interleaved event streams. Entries only cover
	// siblings of roots already selected within this batch.
	covered   [32]string
	cursor    int
	jobs      map[string]bool
	full      bool
	wholePlan bool
}

func scopeFor(c Config) *changeScope {
	s := new(changeScope)
	for _, j := range c.Jobs {
		for _, r := range j.Roots {
			dir := filepath.Clean(r.Path)
			s.roots = append(s.roots, watchedRoot{dir, j.Name})
			if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
				s.roots = append(s.roots, watchedRoot{real, j.Name})
			}
		}
	}
	return s
}

func (s *changeScope) requireFull() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.wholePlan = true
	s.mu.Unlock()
}

func (s *changeScope) note(path string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.full || s.wholePlan {
		return
	}
	if !filepath.IsAbs(path) {
		s.full = true
		return
	}
	// Coalesce siblings only if no additional root starts at or below
	// their parent. A new batch or an ambiguous path must resolve again.
	dir := filepath.Dir(path)
	if slices.Contains(s.covered[:], dir) && watchContains(dir, path) {
		return
	}
	found, nested := false, false
	for _, r := range s.roots {
		if !nested && r.dir != dir && watchContains(dir, r.dir) {
			nested = true
		}
		if watchContains(r.dir, path) || watchContains(path, r.dir) {
			if s.jobs == nil {
				s.jobs = make(map[string]bool)
			}
			s.jobs[r.job] = true
			found = true
		}
	}
	if !found {
		s.full = true
	} else if !nested && watchContains(dir, path) {
		s.covered[s.cursor] = dir
		s.cursor = (s.cursor + 1) % len(s.covered)
	}
}

func (s *changeScope) take() map[string]bool {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	jobs := s.jobs
	if s.full || s.wholePlan {
		jobs = nil
	}
	s.jobs, s.full, s.cursor = nil, false, 0
	clear(s.covered[:])
	return jobs
}

func requestChange(ctx context.Context, out chan struct{}, path string) {
	s, _ := ctx.Value(changeScopeKey{}).(*changeScope)
	s.note(path)
	requestScan(out)
}

// Only extra, debounced runs may select a subset. Preserve a whole-plan
// recovery scan after downtime, partial results or failed attempts. Never
// advance the full-plan watermark for a subset, even on success.
func (t *backupTriggers) selectChanged(path string, c Config, state daemonState, now time.Time, forced bool) map[string]bool {
	t.consume()
	jobs := t.scope.take()
	if !forced || !c.WatchChanges || !state.Next.After(now) ||
		len(jobs) == 0 || len(jobs) >= len(c.Jobs) || len(jobs) > fleet.MaxJobs ||
		state.LastComplete.IsZero() || now.Before(state.LastComplete) || now.Sub(state.LastComplete) >= 24*time.Hour ||
		state.LastPartial.After(state.LastComplete) || state.LastAttempt.After(state.LastSuccess) ||
		state.LastError != "" || state.BackupDeferred != "" {
		return nil
	}
	if m, err := managed(path, c); (err != nil && !errors.Is(err, os.ErrNotExist)) || len(m.Active.Folders) > 0 {
		return nil
	}
	return jobs
}

func (s *daemonState) reportChanged(c Config, jobs map[string]bool) {
	if s.ActiveRun == nil || len(jobs) == 0 {
		return
	}
	s.Live.Started, s.Live.Origin, s.Live.Source = s.ActiveRun.At, "watch", "batch"
	for _, j := range c.Jobs {
		if id := s.traceJobs[j.Name]; jobs[j.Name] && id != "" {
			s.ActiveRun.Selected = append(s.ActiveRun.Selected, id)
			if len(jobs) == 1 {
				s.Live.Source = id
			}
		}
	}
}
