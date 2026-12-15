package app

import (
	"context"
	"fmt"
	"io"
	"strings"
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
	var stage *sqlbackup.Stage
	if stagesSQL(job) {
		db := job.Database
		scope := strings.Join([]string{opt.Host, job.Name, db.Engine, db.Name, db.Consistency, db.DefaultsFile, opt.Compression}, "\x00")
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
	if !resume && job.Database.Consistency == model.SQLBestEffort && opt.Workers > 1 {
		opt.SQLChunks = &chunks
	}
	opt.Dump = func(ctx context.Context, job model.Job, consume func(io.Reader, time.Time) error) error {
		if resume {
			return stage.Read(ctx, func(r io.Reader, captured time.Time) error {
				journal.info("Resuming SQL backup %q from the completed export captured at %s.", job.Name, captured.Format(time.RFC3339))
				return consume(r, captured)
			})
		}
		progress := sqlbackup.Progress{
			Started: func() {
				switch job.Database.Consistency {
				case model.SQLLocked:
					journal.info("Exporting database %q with a global SQL read lock.", job.Database.Name)
				case model.SQLBestEffort:
					journal.warn("Exporting database %q without a global SQL read lock. MyISAM and MEMORY tables may contain data from different instants.", job.Database.Name)
				default:
					journal.info("Exporting database %q in a consistent transaction.", job.Database.Name)
				}
			},
			Table: func(table string) { journal.info("Exporting %s table %q...", job.Name, table) },
			Exported: func(elapsed time.Duration) {
				journal.success("Database export complete for %s in %s.", job.Name, elapsed.Round(time.Millisecond))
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
