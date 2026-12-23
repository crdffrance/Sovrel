package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Notifications are hints only. Never use a missing notification as evidence
// that a file is unchanged, and never replace the scheduled scan.
type backupTriggers struct {
	scope     *changeScope
	lastExtra time.Time
	cancel    context.CancelFunc
	changed   chan struct{}
	info      os.FileInfo
	missing   string
	dirty     time.Time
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
			t.scope = scopeFor(c)
			watchCtx, t.cancel = context.WithCancel(context.WithValue(ctx, changeScopeKey{}, t.scope))
			t.changed = make(chan struct{}, 1)
			roots := watchRoots(c)
			if len(roots) > 0 {
				go watchWithRecovery(watchCtx, c, path, t.changed, log, state.WatchCursor, !state.LastAttempt.IsZero() || !state.LastSuccess.IsZero())
			}
		}
	}
	// Keep a coalesced rescan request across restarts. A lost watcher or
	// disabled watch mode never cancels ordinary scheduled scans.
	if c.WatchChanges && t.dirty.IsZero() && !state.PendingChanges.IsZero() {
		t.scope.note("")
		t.dirty = state.PendingChanges
		if t.dirty.After(now) {
			t.dirty = now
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
			t.scope.note("")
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
	return !t.dirty.IsZero() && now.Sub(t.dirty) >= time.Minute && now.Sub(t.lastExtra) >= daemonRetry && now.Sub(state.LastAttempt) >= daemonRetry && now.Sub(state.lastHandledBackup()) >= daemonRetry
}
func watchRoots(c Config) []string {
	var roots []string
	for _, j := range c.Jobs {
		for _, r := range j.Roots {
			roots = append(roots, filepath.Clean(r.Path))
		}
	}
	return roots
}

func watchContains(dir, name string) bool {
	rel, err := filepath.Rel(dir, name)
	return err == nil && filepath.IsLocal(rel)
}
func validateWatchPaths(c Config, paths []string) error {
	if len(paths) > 256 {
		return errors.New("choose up to 256 watch paths")
	}
	roots := watchRoots(c)
	for _, p := range paths {
		found := false
		for _, r := range roots {
			if filepath.IsAbs(p) && !strings.ContainsAny(p, "\x00\r\n") && watchContains(r, p) {
				found = true
				break
			}
		}
		if !found {
			return errors.New("choose files or folders within this plan's sources")
		}
	}
	return nil
}

// Ancestors must remain watched. Editors often publish by replacing a file
// or moving a whole directory. Each selected job still gets a normal scan.
func watchMatches(paths []string, p string) bool {
	if len(paths) == 0 {
		return true
	}
	for _, candidate := range paths {
		if watchContains(p, candidate) || watchContains(candidate, p) {
			return true
		}
	}
	return false
}

func watchScope(roots []string) string {
	h := sha256.New()
	for _, root := range roots {
		h.Write([]byte(root))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func requestScan(out chan struct{}) {
	select {
	case out <- struct{}{}:
	default:
	}
}

func watchSources(ctx context.Context, c Config, path string, out chan struct{}, log *runLog) {
	watchWithRecovery(ctx, c, path, out, log, "", false)
}

func watchWithRecovery(ctx context.Context, c Config, path string, out chan struct{}, log *runLog, previous string, catchUp bool) {
	roots := watchRoots(c)
	if len(roots) == 0 {
		return
	}
	// A remote mount can change without reporting a local event. Never use
	// a journal cursor or a subset as proof of coverage on these plans.
	local := true
	for _, root := range roots {
		if !localWatchVolume(root) {
			local = false
			break
		}
	}
	if !local {
		previous = ""
		if scope, ok := ctx.Value(changeScopeKey{}).(*changeScope); ok {
			scope.requireFull()
		}
	}
	paths := c.WatchPaths
	if validateWatchPaths(c, paths) != nil {
		log.warn("Watched paths no longer match the source folders. Monitoring all configured folders.")
		paths = nil
	}
	if runtime.GOOS == "darwin" && len(paths) > 0 {
		// FSEvents can report /private/var for a root configured as /var.
		aliases := append([]string(nil), paths...)
		for _, root := range roots {
			if real, e := filepath.EvalSymlinks(root); e == nil && real != root {
				for _, item := range paths {
					if rel, e := filepath.Rel(root, item); e == nil && filepath.IsLocal(rel) {
						aliases = append(aliases, filepath.Join(real, rel))
					}
				}
			}
		}
		paths = aliases
	}
	exclude := c.options(path).ExcludePaths
	skip := func(p string) bool {
		for _, d := range exclude {
			if rel, e := filepath.Rel(d, p); e == nil && filepath.IsLocal(rel) {
				return true
			}
		}
		return !watchMatches(paths, p)
	}
	delay := time.Minute
	gap := false
	for ctx.Err() == nil {
		if local && nativeWatch(ctx, roots, previous, catchUp, skip, out, log) {
			return
		}
		if catchUp && !gap && (previous == "" || sourceCursor(roots) != previous) {
			requestChange(ctx, out, "")
			gap = true
		}
		if ctx.Err() != nil {
			return
		}
		watchDirectories(ctx, roots, skip, out, log, func() {
			if gap || catchUp && (previous == "" || sourceCursor(roots) != previous) {
				requestChange(ctx, out, "")
			}
			gap = false
			delay = time.Minute
		})
		if ctx.Err() != nil {
			return
		}
		// Never allow an overflow or an unavailable root to silently disable
		// notifications. Retry with backoff and reconcile the gap once.
		if !gap {
			requestChange(ctx, out, "")
			gap = true
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		previous, catchUp = "", true
		delay = min(delay*2, 30*time.Minute)
	}
}

func watchDirectories(ctx context.Context, roots []string, skip func(string) bool, out chan struct{}, log *runLog, ready func()) {
	w, err := fsnotify.NewBufferedWatcher(1024)
	if err != nil {
		log.warn("Change monitoring unavailable. Scheduled scans continue.")
		return
	}
	defer w.Close()
	count := 0
	add := func(dir string) error {
		return registerTree(ctx, dir, skip, func(p string) error {
			count++
			if runtime.GOOS == "darwin" && count > 2048 {
				return fs.ErrInvalid
			}
			return w.Add(p)
		})
	}
	for _, root := range roots {
		if add(root) != nil {
			if ctx.Err() == nil {
				log.warn("Change monitoring incomplete. Scheduled scans continue.")
			}
			return
		}
	}
	ready()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-w.Events:
			if !ok {
				return
			}
			if skip(e.Name) {
				continue
			}
			requestChange(ctx, out, e.Name)
			if e.Has(fsnotify.Remove) || e.Has(fsnotify.Rename) {
				for _, root := range roots {
					if filepath.Clean(e.Name) == root {
						log.warn("A watched root moved or disappeared. Retrying monitoring.")
						return
					}
				}
			}
			if e.Has(fsnotify.Create) {
				if st, err := os.Lstat(e.Name); err == nil && st.IsDir() && add(e.Name) != nil {
					log.warn("Change monitoring incomplete. Scheduled scans continue.")
					return
				}
			}
		case _, ok := <-w.Errors:
			if ok {
				requestChange(ctx, out, "")
				log.warn("Change monitoring interrupted. Scheduled scans continue.")
			}
			return
		}
	}
}

// Install each parent before enumerating its children. A large flat
// directory must not allocate and sort millions of filenames just to arm
// inotify or ReadDirectoryChangesW. A lost or replaced directory forces
// reconciliation via watchWithRecovery. Never descend into symlinks.
func registerTree(ctx context.Context, root string, skip func(string) bool, add func(string) error) error {
	pending := []string{root}
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		last := len(pending) - 1
		dir := pending[last]
		pending[last] = ""
		pending = pending[:last]
		if skip(dir) {
			continue
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if dir == root && info.Mode().IsRegular() {
			return add(dir)
		}
		if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
			return fs.ErrInvalid
		}
		if err = add(dir); err != nil {
			return err
		}
		d, err := os.Open(dir)
		if err != nil {
			return err
		}
		opened, err := d.Stat()
		if err != nil || !os.SameFile(info, opened) {
			d.Close()
			return fs.ErrInvalid
		}
		for {
			if err := ctx.Err(); err != nil {
				d.Close()
				return err
			}
			batch, err := d.ReadDir(256)
			for _, child := range batch {
				if child.IsDir() && child.Type()&fs.ModeSymlink == 0 {
					pending = append(pending, filepath.Join(dir, child.Name()))
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				d.Close()
				return err
			}
		}
		if err = d.Close(); err != nil {
			return err
		}
		current, err := os.Lstat(dir)
		if err != nil || !os.SameFile(info, current) {
			return fs.ErrInvalid
		}
	}
	return nil
}
