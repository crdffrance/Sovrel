package app

import (
	"fmt"
	"math"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/model"
)

// Forecast logical work, including cache hits. Upload rates can be zero
// during most of a warm backup. Exclude repository setup and index sync.
type backupForecast struct {
	at        time.Time
	done      int64
	perSecond float64
	byFiles   bool
}

func (f *backupForecast) sample(now, start time.Time, done int64, byFiles bool) {
	if f.at.IsZero() {
		*f = backupForecast{at: start, byFiles: byFiles}
	}
	if byFiles != f.byFiles || done < f.done || now.Before(f.at) {
		*f = backupForecast{at: now, done: done, byFiles: byFiles}
		return
	}
	elapsed := now.Sub(f.at)
	if done <= f.done || elapsed < time.Second {
		return
	}
	speed := float64(done-f.done) / elapsed.Seconds()
	if f.perSecond == 0 || elapsed > 30*time.Second {
		f.perSecond = speed
	} else {
		// Normalize the first few samples so a single early pack does not
		// dominate the estimate. Later samples have a 15-second time scale.
		weight := math.Expm1(-elapsed.Seconds()/15) / math.Expm1(-now.Sub(start).Seconds()/15)
		f.perSecond += (speed - f.perSecond) * weight
	}
	f.at, f.done = now, done
}

func (f backupForecast) remaining(now time.Time, done, total int64) int64 {
	if done >= total || f.perSecond <= 0 || now.Sub(f.at) >= transferIdleTimeout {
		return 0
	}
	seconds := float64(total-done) / f.perSecond
	if seconds <= 0 || seconds > 365*24*3600 {
		return 0
	}
	return int64(math.Ceil(seconds))
}

func formatRemaining(seconds int64) string {
	left := time.Duration(seconds) * time.Second
	if left >= time.Hour {
		return fmt.Sprintf("ETA ~%dh%02dm", left/time.Hour, left%time.Hour/time.Minute)
	}
	return "ETA ~" + left.String()
}

func (p *backupProgress) work(st model.Stats) (done, total int64, byFiles bool) {
	// Learn the file rate while a count is in flight. On a large tree
	// of tiny files, metadata work dominates and byte sizes can be skewed.
	// Multi-job forecasts must retain a common unit across jobs.
	manySmall := p.single && p.files >= largeInventory && p.bytes/p.files <= 32<<10
	if manySmall || p.bytes == 0 && (p.files > 0 || p.single) {
		return st.Files, p.files, true
	}
	return st.ProcessedBytes, p.bytes, false
}

// Do not extrapolate a fast initial read burst across a slower store.
// Pending packs count toward scan progress but still need to be written,
// read back and registered. Cached bytes count immediately.
func settledWork(st model.Stats, byFiles bool) int64 {
	if byFiles {
		// A tiny file occupies at most one chunk. In mixed trees this is
		// a conservative estimate. Never count a queued chunk as settled.
		return max(0, st.Files-st.PendingChunks)
	}
	return max(0, st.ProcessedBytes-st.PendingPackBytes)
}

// The CLI, local daemon and console share the same logical work and
// smoothed rate. No file names or formatted terminal strings cross the wire.
func (p *backupProgress) project(st model.Stats, now time.Time) fleet.Forecast {
	done, total, byFiles := p.work(st)
	f := fleet.Forecast{Done: done, Total: total, ByFiles: byFiles, NewBytes: st.NewBytes}
	if total <= 0 || done > total {
		return f
	}
	f.Overall = p.overall && !byFiles && p.before <= math.MaxInt64-total && p.after <= math.MaxInt64-total-p.before
	if f.Overall {
		f.Done += p.before
		f.Total += p.before + p.after
	}
	settled := settledWork(st, byFiles)
	if st.PackWait >= transferIdleTimeout || now.Sub(p.start) < 2*time.Second || (byFiles && settled < st.PendingChunks/2) || (!byFiles && settled < st.PendingPackBytes/2) {
		return f
	}
	if f.Overall {
		settled += p.before
	}
	f.ETASeconds = p.forecast.remaining(now, settled, f.Total)
	return f
}

// A full bar is reserved for a committed restore point.
func (p *backupProgress) projection(st model.Stats, now time.Time) (percent int, label string) {
	f := p.project(st, now)
	if f.Total <= 0 {
		return -1, ""
	}
	if f.Done > f.Total {
		return -1, "estimate exceeded"
	}
	ratio := float64(f.Done) * 100 / float64(f.Total)
	percent = min(99, int(ratio))
	label = fmt.Sprintf("%d%%", percent)
	if p.approx {
		label = fmt.Sprintf("~%.2f%%", min(99.99, ratio))
	}
	// A single selection is the whole command. Keep Overall and ByFiles
	// mutually exclusive on the wire for older consoles.
	if f.Overall || p.single {
		label = "Overall " + label
	}
	if f.ByFiles {
		label += " files"
	}
	if f.ETASeconds > 0 {
		label += "  " + formatRemaining(f.ETASeconds)
	}
	return
}
