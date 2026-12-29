package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
)

// An inventory is a display hint, never a checkpoint of saved data. A retry
// still visits every source and performs the usual content checks.
type fileInventory struct {
	cache, job, scope string
	log               *runLog
}

func newFileInventory(cache string, j model.Job, opt model.Options, log *runLog) fileInventory {
	// Invalidate stale counts after a source or filter edit, without writing
	// paths to the progress file. The cache is already repository-specific.
	key, _ := json.Marshal([]any{opt.Host, j.Roots, opt.ExcludePaths})
	return fileInventory{cache, j.Name, fmt.Sprintf("%x", sha256.Sum256(key)), log}
}

func (inv fileInventory) save(e progressEstimate) {
	e.Scope = inv.scope
	if err := writeProgressEstimate(inv.cache, inv.job, e); err != nil {
		inv.log.warn("Could not save progress estimate for %s: %v", inv.job, err)
	}
}

// A completed metadata walk is useful even if an upload later fails. An
// incomplete one must never replace a good total or be treated as 100%.
func (inv fileInventory) scan(ctx context.Context, opt model.Options, job model.Job) (progressEstimate, error) {
	files, size, omitted, err := engine.EstimateSelection(ctx, opt, job)
	if err != nil {
		return progressEstimate{}, err
	}
	if omitted != 0 {
		return progressEstimate{}, fmt.Errorf("inventory omitted %d source entries", omitted)
	}
	e := progressEstimate{Files: files, Bytes: size}
	inv.save(e)
	inv.log.info("Index complete: %d file%s, about %s.", files, pluralSuffix(files), readableBytes(size))
	return e, nil
}

func (inv fileInventory) previous() progressEstimate {
	prev := readEstimate(inv.cache, inv.job)
	// Older completed estimates have no scope.
	if prev.Scope != "" && prev.Scope != inv.scope {
		return progressEstimate{}
	}
	return prev
}

func (inv fileInventory) prepare(ctx context.Context, opt model.Options, job model.Job, fresh bool) progressEstimate {
	prev := inv.previous()
	if fresh {
		inv.log.info("Indexing sources for %s...", job.Name)
		if current, err := inv.scan(ctx, opt, job); err == nil {
			return current
		} else {
			observation(ctx, job.Name, "estimate", 0, false)
			inv.log.warn("Size estimate unavailable: %v", err)
		}
	}
	if prev.Files > 0 || prev.Bytes > 0 {
		if prev.Bytes == 0 {
			inv.log.info("Using previous inventory for %s: about %d files.", job.Name, prev.Files)
			return prev
		}
		inv.log.info("Using previous inventory for %s: %d file%s, about %s.", job.Name, prev.Files, pluralSuffix(prev.Files), readableBytes(prev.Bytes))
	} else if !prev.Pending {
		// If we lose power before finishing the first walk, the next run
		// can recognize the interruption without guessing the missing total.
		inv.save(progressEstimate{Pending: true})
	}
	return prev
}

const largeInventory = 4096

// A retry can use the full, paced estimator on platforms or selections
// without cheap directory counts. First runs never add a second stat walk.
func (inv fileInventory) rebuild(ctx context.Context, opt model.Options, job model.Job, p *backupProgress) func() {
	return inv.count(ctx, opt, job, p, true)
}

func (inv fileInventory) count(ctx context.Context, opt model.Options, job model.Job, p *backupProgress, retry bool) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	opt.Workers = 1
	opt.BackgroundEstimate = true
	if retry {
		inv.log.info("Previous inventory interrupted. Counting files in the background for %s while preparing the cache...", job.Name)
	}
	go func() {
		defer close(done)
		var files int64
		var ok bool
		var err error
		// A retry needs volume, not another count-only denominator. Do one
		// paced metadata pass instead of two competing background walks.
		if !retry {
			files, ok, err = engine.EstimateFileCount(ctx, opt, job)
		}
		if ctx.Err() != nil {
			return
		}
		var e progressEstimate
		switch {
		case err != nil:
			// A failed listing cannot supply a denominator.
		case ok && files >= largeInventory:
			e.Files = files
			inv.save(e)
			inv.log.info("Estimated %d files for %s. Progress is based on file count.", files, job.Name)
		case retry:
			e, err = inv.scan(ctx, opt, job)
		default:
			return
		}
		if err != nil {
			if ctx.Err() == nil {
				inv.log.warn("Background size estimate unavailable: %v", err)
			}
			return
		}
		inv.log.mu.Lock()
		p.files, p.bytes, p.approx = e.Files, e.Bytes, true
		p.last = time.Time{}
		inv.log.mu.Unlock()
	}()
	return sync.OnceFunc(func() { cancel(); <-done })
}

// A background count and a backup can see different generations of a
// live tree. After joining the counter, reconcile the display with the
// actual walk before draining uploads. Never present an incomplete walk
// as complete or use it to replace a previous full inventory.
// The caller holds the journal lock.
func (p *backupProgress) finishWalk(st model.Stats) bool {
	p.scanned = true
	if st.SkippedSourceEntries != 0 || st.SkippedLockedFiles != 0 {
		return false
	}
	changed := (p.files > 0 && p.files != st.Files) || (p.bytes > 0 && p.bytes != st.ProcessedBytes)
	p.files, p.bytes = st.Files, st.ProcessedBytes
	p.approx = p.overall && p.after > 0
	if changed {
		p.last = time.Time{}
	}
	return changed
}

// Suffix sums of known, future file jobs. Never pre-scan the remaining
// sources or combine a SQL export forecast with a file walk.
func futureJobBytes(cache string, jobs []model.Job, opt model.Options) []int64 {
	if len(jobs) < 2 {
		return nil
	}
	after := make([]int64, len(jobs))
	for i := len(jobs) - 1; i >= 0; i-- {
		j := jobs[i]
		if j.Database != nil || j.Capture != nil {
			return nil
		}
		if i == 0 {
			break
		}
		size := newFileInventory(cache, j, opt, nil).previous().Bytes
		if size <= 0 || size > math.MaxInt64-after[i] {
			return nil
		}
		after[i-1] = after[i] + size
	}
	return after
}
