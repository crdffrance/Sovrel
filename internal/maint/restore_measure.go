package maint

import (
	"context"
	"sync/atomic"
	"time"
)

// RestoreMetrics separates elapsed milestones from cumulative worker costs.
// No source names, pack IDs, destinations or contents leave the reader.
type RestoreMetrics struct {
	Manifest, Catalog, Preparation, FirstPublished, LastPublished, Total time.Duration
	FetchAndVerify, Stage, Sync                                          time.Duration
	Fetches, Repeated, Batches                                           int64
	Directories, Grouped, Ordinary                                       int
}

type restoreMeasureKey struct{}
type activeMeasureKey struct{}

// WithRestoreMetrics requests one summary after all restore workers join.
func WithRestoreMetrics(ctx context.Context, report func(RestoreMetrics)) context.Context {
	return context.WithValue(ctx, restoreMeasureKey{}, report)
}

type restoreMeasure struct {
	RestoreMetrics
	start                            time.Time
	fetched, staged, synced, batches atomic.Int64
	seen                             map[string]bool // guarded by the reader mutex, capped even on large restores
}

func (m *restoreMeasure) summary() RestoreMetrics {
	r := m.RestoreMetrics
	r.Total = time.Since(m.start)
	r.FetchAndVerify = time.Duration(m.fetched.Load())
	r.Stage = time.Duration(m.staged.Load())
	r.Sync = time.Duration(m.synced.Load())
	r.Batches = m.batches.Load()
	return r
}

func (m *restoreMeasure) published() {
	m.LastPublished = time.Since(m.start)
	if m.FirstPublished == 0 {
		m.FirstPublished = m.LastPublished
	}
}
