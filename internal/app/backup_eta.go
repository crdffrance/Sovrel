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
	points        [12]forecastPoint
	next          int
	last, advance time.Time
	files, bytes  int64
}

func (h *forecastHistory) observe(now time.Time, st model.Stats) {
	if now.Before(h.last) || st.Files < h.files || st.ProcessedBytes < h.bytes || now.Sub(h.last) > 2*time.Minute {
		*h = forecastHistory{}
	}
	if st.Files > h.files || st.ProcessedBytes > h.bytes {
		h.advance = now
	}
	h.last, h.files, h.bytes = now, st.Files, st.ProcessedBytes
	prev := h.points[(h.next+len(h.points)-1)%len(h.points)]
	if !prev.at.IsZero() && now.Sub(prev.at) < 10*time.Second {
		return
	}
	h.points[h.next] = forecastPoint{now, settledWork(st, true), settledWork(st, false)}
	h.next = (h.next + 1) % len(h.points)
}
func (h *forecastHistory) estimate(now time.Time, st model.Stats, files, bytes int64) int64 {
	if now.Before(h.advance) || now.Sub(h.advance) >= transferIdleTimeout {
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
	seconds := max(remaining(first.files, settledWork(st, true), files), remaining(first.bytes, settledWork(st, false), bytes))
	if seconds > 365*24*3600 {
		return 0
	}
	return int64(math.Ceil(seconds))
}
