package app

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Notifications are hints only. Never use a missing notification as evidence
// that a file is unchanged, and never replace the scheduled scan.
type backupTriggers struct {
	cancel  context.CancelFunc
	changed chan struct{}
	info    os.FileInfo
	missing string
	dirty   time.Time
}

func (t *backupTriggers) stop() {
	if t.cancel != nil {
		t.cancel()
	}
	*t = backupTriggers{}
}
func (t *backupTriggers) consume() {
	t.dirty = time.Time{}
	select {
	case <-t.changed:
	default:
	}
}
func (t *backupTriggers) check(ctx context.Context, c Config, path string, info os.FileInfo, now time.Time, state daemonState, log *runLog) bool {
	if c.BackupInterval == "off" || (!c.OnReconnect && !c.WatchChanges) {
		t.stop()
		return false
	}
	if t.info == nil || configFileChanged(path, t.info) {
		t.stop()
		t.info = info
		if c.WatchChanges {
			var watchCtx context.Context
			watchCtx, t.cancel = context.WithCancel(ctx)
			t.changed = make(chan struct{}, 1)
			go watchSources(watchCtx, c, path, t.changed, log)
		}
	}
	if c.OnReconnect && c.Repository.LocalPath != "" {
		dir := filepath.Join(c.Repository.LocalPath, c.Repository.Prefix)
		// A mount directory can remain after an external disk is ejected.
		st, err := os.Stat(filepath.Join(dir, "repo", "recovery-v1"))
		if os.IsNotExist(err) {
			t.missing = dir
		}
		if err == nil && st.Mode().IsRegular() && t.missing == dir {
			t.missing = ""
			return true
		}
		if err != nil {
			return false
		}
	}
	select {
	case <-t.changed:
		if t.dirty.IsZero() {
			t.dirty = now
		}
	default:
	}
	return !t.dirty.IsZero() && now.Sub(t.dirty) >= time.Minute && now.Sub(state.LastAttempt) >= daemonRetry && now.Sub(state.lastHandledBackup()) >= daemonRetry
}
func watchSources(ctx context.Context, c Config, path string, out chan struct{}, log *runLog) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		log.warn("Change monitoring unavailable. Scheduled scans continue.")
		return
	}
	defer w.Close()
	exclude := c.options(path).ExcludePaths
	skip := func(p string) bool {
		for _, d := range exclude {
			if rel, e := filepath.Rel(d, p); e == nil && filepath.IsLocal(rel) {
				return true
			}
		}
		return false
	}
	count := 0
	add := func(dir string) error {
		return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				return err
			}
			if !d.IsDir() {
				return nil
			}
			if skip(p) {
				return fs.SkipDir
			}
			count++
			if count > 4096 {
				return fs.ErrInvalid
			}
			return w.Add(p)
		})
	}
	for _, j := range c.Jobs {
		for _, r := range j.Roots {
			if add(r.Path) != nil {
				if ctx.Err() == nil {
					log.warn("Change monitoring incomplete. Scheduled scans continue.")
				}
				return
			}
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-w.Events:
			if !ok {
				return
			}
			if skip(e.Name) || e.Op == fsnotify.Chmod {
				continue
			}
			select {
			case out <- struct{}{}:
			default:
			}
			if e.Has(fsnotify.Create) {
				if st, err := os.Lstat(e.Name); err == nil && st.IsDir() && add(e.Name) != nil {
					log.warn("Change monitoring incomplete. Scheduled scans continue.")
					return
				}
			}
		case _, ok := <-w.Errors:
			if ok {
				select {
				case out <- struct{}{}:
				default:
				}
				log.warn("Change monitoring interrupted. Scheduled scans continue.")
			}
			return
		}
	}
}
