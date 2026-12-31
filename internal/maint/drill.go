package maint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/sqlbackup"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

var (
	ErrDrillMissing = errors.New("no restore point for this source")
	ErrDrillPartial = errors.New("latest restore point is partial")
)

// SQLDrill is called only for explicitly configured SQL jobs on this host.
type SQLDrill func(context.Context, string, io.Reader) error

type drillObserverKey struct{}

// WithDrillProgress sends progress for the temporary restore of each source.
// The observer never receives the destination or recovery credentials.
func WithDrillProgress(ctx context.Context, start func(string) func(RestoreProgress)) context.Context {
	return context.WithValue(ctx, drillObserverKey{}, start)
}

func RestoreDrill(ctx context.Context, s store.Store, v *vault.Vault, cache, host string, jobs []model.Job, workers int, sql SQLDrill, report func(string, string, time.Duration)) error {
	points, err := engine.ListSnapshots(ctx, s, v, workers)
	if err != nil {
		return err
	}
	latest := map[string]model.Snapshot{}
	for _, p := range points {
		if p.Host != host {
			continue
		}
		prev := latest[p.Job]
		if p.Created.After(prev.Created) || p.Created.Equal(prev.Created) && p.ID > prev.ID {
			latest[p.Job] = p
		}
	}
	if len(jobs) == 0 {
		return errors.New("restore drill requires configured jobs")
	}
	var failures []error
	for _, job := range jobs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		p := latest[job.Name]
		if p.ID == "" {
			failures = append(failures, fmt.Errorf("%s: %w", job.Name, ErrDrillMissing))
			continue
		}
		if omitted := p.OmittedEntries(); omitted != 0 {
			failures = append(failures, fmt.Errorf("%s (%s): %w (%d omitted)", job.Name, p.ID, ErrDrillPartial, omitted))
			continue
		}
		start := time.Now()
		if err := drillJob(ctx, s, v, cache, p.ID, job, workers, sql); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failures = append(failures, fmt.Errorf("restore drill %s (%s): %w", job.Name, p.ID, err))
			continue
		}
		if report != nil {
			report(job.Name, p.ID, time.Since(start))
		}
	}
	return errors.Join(failures...)
}

func drillJob(ctx context.Context, s store.Store, v *vault.Vault, cache, id string, job model.Job, workers int, sql SQLDrill) (err error) {
	// Exercise the same paged manifest and authenticated index lookup as
	// a full restore. A drill must not assemble the manifest a second time.
	var progress func(RestoreProgress)
	if start, _ := ctx.Value(drillObserverKey{}).(func(string) func(RestoreProgress)); start != nil {
		progress = start(job.Name)
	}
	var ordered []string
	snap, entries, err := walkCheckedTree(ctx, s, v, id, workers, false, nil, collectOrder(&ordered, ctx))
	if err != nil {
		return err
	}
	c, err := restoreCatalog(ctx, s, v, snap, entries, cache, workers, false)
	if err != nil {
		return err
	}
	dir, err := privatefile.MakeRestoreTestDir(cache, ".restore-drill-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, removeDrill(dir)) }()
	if err = privatefile.Restrict(dir, 0700); err != nil {
		return err
	}
	return restoreEntries(ctx, s, v, snap, "", dir, func(string) bool { return true }, ordered, entries, c, progress, workers, func(root *os.Root, outputs map[string]string) error {
		for path, e := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if e.Kind != "file" && e.Kind != "dir" {
				continue
			}
			info, err := root.Lstat(restoreName(outputs, path))
			if err != nil {
				return err
			}
			if runtime.GOOS != "windows" && info.Mode().Perm() != os.FileMode(e.Mode).Perm() {
				return fmt.Errorf("permissions differ for %q", path)
			}
			if !e.Mtime.IsZero() && info.ModTime().Sub(e.Mtime).Abs() > 2*time.Second {
				return fmt.Errorf("modification time differs for %q", path)
			}
		}
		if job.Database != nil && job.Database.Engine == "sqlite" {
			name := job.Name + ".sqlite"
			if e := entries[name]; e == nil || e.Kind != "file" || e.Size < 100 || len(entries) != 1 {
				return errors.New("expected a single SQLite image")
			}
			return sqlbackup.CheckSQLite(ctx, filepath.Join(dir, restoreName(outputs, name)))
		}
		if job.Database == nil || sql == nil {
			return nil
		}
		if job.Database.PITRBase != "" {
			replayCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			r, w := io.Pipe()
			done := make(chan error, 1)
			go func() {
				e := sqlbackup.Replay(replayCtx, dir, time.Time{}, w)
				_ = w.CloseWithError(e)
				done <- e
			}()
			e := sql(ctx, job.Database.Engine, r)
			r.Close()
			cancel()
			return errors.Join(e, <-done)
		}
		name := job.Name + ".sql"
		if e := entries[name]; e == nil || e.Kind != "file" || e.Size == 0 || len(entries) != 1 {
			return errors.New("expected a single SQL dump")
		}
		f, err := root.Open(restoreName(outputs, name))
		if err != nil {
			return err
		}
		defer f.Close()
		return sql(ctx, job.Database.Engine, f)
	})
}

// A restored read-only directory can otherwise prevent removal of its children.
// Only relax directory permissions inside our private drill, without following links.
func removeDrill(dir string) error {
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	walkErr := fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return root.Chmod(path, 0700)
		}
		return nil
	})
	return errors.Join(walkErr, os.RemoveAll(dir))
}
