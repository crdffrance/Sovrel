package app

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/sqlbackup"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func stagesSQL(job model.Job) bool {
	return job.Database != nil &&
		(job.Database.Consistency == model.SQLBestEffort || job.Database.Consistency == model.SQLLocked)
}

func runSQLBackup(ctx context.Context, s store.Store, v *vault.Vault, opt model.Options, job model.Job, resume bool, journal *runLog) (model.Snapshot, model.Stats, error) {
	if db := job.Database; db != nil && db.PITRBase != "" {
		if resume {
			return model.Snapshot{}, model.Stats{}, fmt.Errorf("PITR archives do not use SQL staging")
		}
		archive, index, err := sqlbackup.PlanArchive(ctx, *db)
		if err != nil {
			return model.Snapshot{}, model.Stats{}, err
		}
		opt.Archive, opt.ArchiveIndex = archive, index
		cutoff, err := sqlbackup.ArchiveCutoff(index)
		if err != nil {
			return model.Snapshot{}, model.Stats{}, err
		}
		journal.info("Archiving SQL baseline and %d closed server logs through %s (%s). Active log excluded.", len(archive)-1, archive[len(archive)-1].Name, cutoff.Format(time.RFC3339))
		if time.Since(cutoff) > 24*time.Hour {
			journal.warn("The last binary log closed over 24 hours ago. Check log rotation before relying on this recovery point.")
		}
		snap, stats, err := engine.Backup(ctx, s, v, opt, job)
		if err == nil {
			recordCapture(ctx, cutoff)
			journal.info("Incremental SQL archive: %d closed logs, %s read, %s reused, %s new content. The restore point includes the baseline.", len(archive)-1, readableBytes(stats.ReadBytes), readableBytes(stats.ReusedBytes), readableBytes(stats.NewBytes))
		}
		return snap, stats, err
	}
	var stage *sqlbackup.Stage
	if stagesSQL(job) {
		db := job.Database
		scope := strings.Join([]string{opt.Host, job.Name, db.Engine, db.Name, db.Consistency, db.DefaultsFile, opt.Compression}, "\x00")
		if db.Table != "" {
			scope += "\x00table\x00" + db.Table
		}
		id := v.ID("sql-staging-v1", []byte(scope))
		key := v.SQLStagingKey(id)
		var err error
		stage, err = sqlbackup.NewStage(opt.CacheDir, id, key)
		clear(key)
		if err != nil {
			return model.Snapshot{}, model.Stats{}, err
		}
		defer stage.Close()
		if isScheduledTask(ctx) && !resume {
			resume, err = stage.Pending()
			if err != nil {
				return model.Snapshot{}, model.Stats{}, err
			}
		}
	}
	var chunks []int
	if stage != nil && opt.Workers > 1 && (resume || job.Database.Consistency == model.SQLBestEffort) {
		opt.SQLChunks = &chunks
	}
	opt.Dump = func(ctx context.Context, job model.Job, consume func(io.Reader, time.Time) error) error {
		if resume {
			return stage.Read(ctx, func(r io.Reader, captured time.Time) error {
				journal.info("Resuming SQL backup %q from the completed export captured at %s.", job.Name, captured.Format(time.RFC3339))
				return consume(r, captured)
			})
		}
		release, err := waitSQLSlot(ctx, cmp.Or(opt.SQLCache, opt.CacheDir), opt.SQLExportLock, journal)
		if err != nil {
			return fmt.Errorf("SQL export queue: %w", err)
		}
		defer release()
		if job.Database.Engine == "sqlite" {
			name := job.Database.Name
			journal.info("Capturing an online SQLite snapshot for %q.", job.Name)
			guard := func() (os.FileInfo, error) { return engine.CheckSQLiteSource(name, opt.ExcludePaths) }
			return sqlbackup.SQLiteSnapshot(ctx, name, opt.CacheDir, guard, func(r io.Reader, captured time.Time) error {
				release()
				journal.success("SQLite integrity check passed for %q.", job.Name)
				return consume(r, captured)
			})
		}
		meter := &sqlMeter{job: job.Name, log: journal}
		if stage != nil {
			stage.Stored = func(n int) { meter.staged.Add(int64(n)) }
			// Never delay an explicitly locked export for load sampling.
			if job.Database.Consistency == model.SQLBestEffort && opt.Workers > 1 {
				budget, stop := compressionBudget(ctx, opt.Workers, func(ctx context.Context, n int) int {
					return engine.SQLCompressionLimit(cpuBudget(ctx, n))
				})
				defer stop()
				stage.CompressionWorkers = budget
			}
		}
		journal.mu.Lock()
		if journal.progress != nil {
			journal.progress.sql = meter
		}
		journal.mu.Unlock()
		progress := sqlbackup.Progress{Bytes: meter.add, Overlap: opt.SQLChunks != nil,
			Started: func() {
				meter.begin()
				switch job.Database.Consistency {
				case model.SQLLocked:
					journal.info("Exporting database %q with a global SQL read lock.", job.Database.Name)
				case model.SQLBestEffort:
					journal.warn("Exporting database %q without a global SQL read lock. MyISAM and MEMORY tables may contain data from different instants.", job.Database.Name)
				default:
					journal.info("Exporting database %q in a consistent transaction.", job.Database.Name)
				}
			},
			Table: meter.next,
			Exported: func(elapsed time.Duration) {
				release()
				meter.complete()
				if stored := meter.staged.Load(); stored > 0 {
					journal.info("Encrypted SQL staging file for %s: %s on disk.", job.Name, readableBytes(stored))
				}
				journal.success("Database export complete for %s in %s (%s, %s).", job.Name, elapsed.Round(time.Millisecond), readableBytes(meter.bytes.Load()), sqlRate(meter.bytes.Load(), elapsed))
			},
		}
		if opt.SQLChunks != nil {
			progress.Prepare = func(r io.Reader) { chunks = engine.PrepareSQL(r) }
		}
		return sqlbackup.Dump(ctx, stage, job, progress, consume)
	}
	snap, stats, err := engine.Backup(ctx, s, v, opt, job)
	if stage != nil && stage.Ready {
		if err != nil {
			return snap, stats, fmt.Errorf("%w (encrypted SQL export is staged; use backup %s --resume-sql to retry)", err, job.Name)
		}
		if err := stage.Retire(); err != nil {
			return snap, stats, fmt.Errorf("snapshot %s was saved but could not retire its SQL export from the resume queue: %w", snap.ID, err)
		}
		if err := stage.ClearTemporary(); err != nil {
			journal.warn("Could not remove the encrypted SQL export for %s: %v", job.Name, err)
		}
	}
	return snap, stats, err
}

// Probe outside the SQL writer. A power or load query must never block
// a database connection. Downshift promptly, ramp up one slot per sample.
func compressionBudget(ctx context.Context, limit int, probe func(context.Context, int) int) (func() int, func()) {
	ctx, cancel := context.WithCancel(ctx)
	limit = max(1, min(4, limit))
	var width atomic.Value
	width.Store(1)
	current := func() int { return width.Load().(int) }
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			n := max(1, min(limit, probe(ctx, limit)))
			width.Store(min(n, current()+1))
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return current, func() { cancel(); <-done }
}
