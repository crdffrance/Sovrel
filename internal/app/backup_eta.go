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

// Do not turn changes in queue depth into files/s. While reading a large
// file, count only settled bytes and start a fresh rate window. In particular
// a multi-hour transfer must not inherit the speed of preceding cache hits.
func (p *backupProgress) observeWork(st model.Stats, now time.Time, byFiles bool) {
	if p.history.fileSize != st.FileSize || p.history.fileStart != st.FileStart {
		p.history = forecastHistory{}
		if byFiles {
			p.forecast = backupForecast{at: now, done: st.Files, byFiles: true}
		}
	}
	if !byFiles {
		p.forecast.sample(now, p.start, settledWork(st, false), false)
	} else if st.FileSize == 0 {
		p.forecast.sample(now, p.start, st.Files, true)
	}
	if p.single || st.FileSize > 0 {
		p.history.observe(now, st)
	}
}

// A count-only inventory knows nothing about the size of the remaining
// files. Keep this estimate local to the current file, never send it as a
// job ETA. Report only bytes settled after entering this file.
func (p *backupProgress) fileETA(st model.Stats, now time.Time) int64 {
	if st.FileSize <= 0 || st.PackWait >= transferIdleTimeout || st.FileStart > math.MaxInt64-st.FileSize {
		return 0
	}
	return p.history.estimate(now, st, 0, st.FileStart+st.FileSize)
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
	// All source work has finished. The last uploads and the commit may
	// still be outstanding. A scan rate cannot predict their completion.
	if p.scanned {
		return f
	}
	if st.FileSize > 0 {
		// If even this file exceeds the inventory, an overall ETA is unsafe.
		if st.PackWait < transferIdleTimeout && st.FileSize <= p.bytes-st.FileStart {
			target := p.bytes
			if f.Overall {
				target += p.after
			}
			f.ETASeconds = p.history.estimate(now, st, 0, target)
			// A series of shorter files may never fill the per-file window.
			// Keep the continuous byte rate, never a file-count rate.
			if f.ETASeconds == 0 && !byFiles && !p.forecast.byFiles && now.Sub(p.start) >= 2*time.Second && settledWork(st, false) >= st.PendingPackBytes/2 {
				f.ETASeconds = p.forecast.remaining(now, settledWork(st, false), target)
			}
		}
		return f
	}
	settled := settledWork(st, byFiles)
	if st.PackWait >= transferIdleTimeout || now.Sub(p.start) < 2*time.Second || (byFiles && settled < st.PendingChunks/2) || (!byFiles && settled < st.PendingPackBytes/2) {
		return f
	}
	if f.Overall {
		settled += p.before
	}
	f.ETASeconds = p.forecast.remaining(now, settled, f.Total)
	if p.single {
		if seconds := p.history.estimate(now, st, p.files, p.bytes); seconds > 0 {
			f.ETASeconds = seconds
		}
	}
	return f
}

// A full bar is reserved for a committed restore point.
func (p *backupProgress) projection(st model.Stats, now time.Time) (percent int, label string) {
	f := p.project(st, now)
	file := ""
	if st.FileSize > 0 && st.ProcessedBytes >= st.FileStart {
		pc := 100 * float64(st.ProcessedBytes-st.FileStart) / float64(st.FileSize)
		file = fmt.Sprintf("file %.1f%%", min(99.9, pc))
		if left := p.fileETA(st, now); left > 0 && f.ETASeconds == 0 {
			file += " · file " + formatRemaining(left)
		}
	}
	if f.Total <= 0 {
		return -1, file
	}
	if file != "" {
		file = " · " + file
	}
	if f.Done > f.Total {
		return -1, "estimate exceeded" + file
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
		// In very skewed trees the two counters may be hours apart. Keep
		// actual units separate and the original console protocol intact.
		if p.bytes > 0 && st.ProcessedBytes <= p.bytes && p.files >= 1_000_000 {
			volume := float64(st.ProcessedBytes) * 100 / float64(p.bytes)
			if math.Abs(volume-ratio) >= 5 {
				prefix := ""
				if p.approx {
					prefix = "~"
				}
				label += fmt.Sprintf(" · %s%.2f%% bytes", prefix, min(99.99, volume))
			}
		}
	}
	if f.ETASeconds > 0 {
		label += "  " + formatRemaining(f.ETASeconds)
	}
	label += file
	if file != "" && f.ETASeconds == 0 && !p.scanned {
		if p.single || f.Overall {
			label += " · overall ETA pending"
		} else {
			label += " · job ETA pending"
		}
	}
	return
}

// Accepted packs arrive in bursts. Keep a two-minute wall-clock window so
// the estimate includes gaps between verified packs, including readback.
// Never derive an ETA solely from bytes waiting in the upload queue.
type forecastPoint struct {
	at           time.Time
	files, bytes int64
}
type forecastHistory struct {
	fileStart, fileSize, settled int64
	points                       [12]forecastPoint
	next                         int
	last, advance                time.Time
	files, bytes                 int64
}

func (h *forecastHistory) observe(now time.Time, st model.Stats) {
	if now.Before(h.last) || st.Files < h.files || st.ProcessedBytes < h.bytes || now.Sub(h.last) > 2*time.Minute {
		*h = forecastHistory{}
	}
	h.fileStart, h.fileSize = st.FileStart, st.FileSize
	if st.Files > h.files || st.ProcessedBytes > h.bytes || settledWork(st, false) > h.settled {
		h.advance = now
	}
	h.settled = settledWork(st, false)
	h.last, h.files, h.bytes = now, st.Files, st.ProcessedBytes
	prev := h.points[(h.next+len(h.points)-1)%len(h.points)]
	if !prev.at.IsZero() && now.Sub(prev.at) < 10*time.Second {
		return
	}
	h.points[h.next] = forecastPoint{now, st.Files, max(st.FileStart, h.settled)}
	h.next = (h.next + 1) % len(h.points)
}
func (h *forecastHistory) estimate(now time.Time, st model.Stats, files, bytes int64) int64 {
	if h.fileSize != st.FileSize || h.fileStart != st.FileStart || now.Before(h.advance) || now.Sub(h.advance) >= transferIdleTimeout {
		return 0
	}
	var first forecastPoint
	for _, p := range h.points {
		if elapsed := now.Sub(p.at); elapsed >= 30*time.Second && elapsed <= 2*time.Minute && (first.at.IsZero() || p.at.Before(first.at)) {
			first = p
		}
	}
	if first.at.IsZero() {
		return 0
	}
	// File count and volume are concurrent costs. Use the slower projection
	// when both totals are known, without adding the transfer time twice.
	remaining := func(before, done, total int64) float64 {
		if done <= before || done >= total {
			return 0
		}
		return now.Sub(first.at).Seconds() * float64(total-done) / float64(done-before)
	}
	seconds := max(remaining(first.files, st.Files, files), remaining(first.bytes, settledWork(st, false), bytes))
	if seconds > 365*24*3600 {
		return 0
	}
	return int64(math.Ceil(seconds))
}
