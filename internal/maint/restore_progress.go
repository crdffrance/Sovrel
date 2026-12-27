package maint

import (
	"sync"
	"time"
)

// RestoreProgress counts authenticated bytes written to the destination and
// files published there. Hard links share one file write and one byte count.
type RestoreProgress struct {
	// Checking reports destination entries inspected before resuming.
	// These are separate from newly published files and written bytes.
	Checking              bool
	Checked, ToCheck      int
	FilesDone, FilesTotal int
	BytesDone, BytesTotal int64
	Notice                string
}

func restoreNotice(report func(RestoreProgress), notice string) {
	if report != nil {
		report(RestoreProgress{Notice: notice})
	}
}

// Restore workers can write in parallel. Serialize samples and limit their
// frequency, including when restoring one very large file.
type restoreProgress struct {
	measure *restoreMeasure
	mu      sync.Mutex
	counts  RestoreProgress
	last    time.Time
	report  func(RestoreProgress)
}

func startRestoreProgress(report func(RestoreProgress), files int, bytes int64) *restoreProgress {
	p := &restoreProgress{report: report, counts: RestoreProgress{FilesTotal: files, BytesTotal: bytes}}
	if report != nil && files > 0 {
		report(p.counts)
	}
	return p
}

func (p *restoreProgress) wrote(bytes int) {
	if p.report == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.counts.BytesDone += int64(bytes)
	p.sample()
}

func (p *restoreProgress) fileDone() {
	if p.measure != nil {
		p.mu.Lock()
		p.measure.published()
		p.mu.Unlock()
	}
	if p.report == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.counts.FilesDone++
	if p.counts.FilesDone < p.counts.FilesTotal {
		p.sample()
	}
}

// A no-replace directory rename publishes all of its children at once.
func (p *restoreProgress) folderDone(files int, bytes int64) {
	if p.measure != nil {
		p.mu.Lock()
		p.measure.published()
		p.mu.Unlock()
	}
	if p.report == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.counts.BytesDone += bytes
	p.counts.FilesDone += files
	if p.counts.FilesDone < p.counts.FilesTotal {
		p.sample()
	}
}

func (p *restoreProgress) sample() {
	now := time.Now()
	if now.Sub(p.last) >= 500*time.Millisecond {
		p.last = now
		p.report(p.counts)
	}
}

func (p *restoreProgress) finish() {
	if p.report != nil {
		p.report(p.counts)
	}
}
