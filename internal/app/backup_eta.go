package app

import (
	"fmt"
	"math"
	"time"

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

func (f backupForecast) remaining(now time.Time, done, total int64) string {
	if done >= total || f.perSecond <= 0 || now.Sub(f.at) >= transferIdleTimeout {
		return ""
	}
	seconds := float64(total-done) / f.perSecond
	if seconds <= 0 || seconds > 365*24*3600 {
		return ""
	}
	left := time.Duration(math.Ceil(seconds)) * time.Second
	if left >= time.Hour {
		return fmt.Sprintf("ETA ~%dh%02dm", left/time.Hour, left%time.Hour/time.Minute)
	}
	return "ETA ~" + left.String()
}

func (p *backupProgress) work(st model.Stats) (done, total int64, byFiles bool) {
	if p.bytes == 0 && p.files > 0 {
		return st.Files, p.files, true
	}
	return st.ProcessedBytes, p.bytes, false
}

// Do not extrapolate a fast initial read burst across a slower store.
// Pending packs count toward scan progress but still need to be written,
// read back and registered. Cached bytes count immediately.
func settledWork(st model.Stats, byFiles bool) int64 {
	if byFiles {
		return st.Files
	}
	return max(0, st.ProcessedBytes-st.PendingPackBytes)
}

// Only the committed result may show a completed bar. An old estimate can
// be overtaken by a growing source, at which point an ETA is misleading.
func (p *backupProgress) projection(st model.Stats, now time.Time) (percent int, label string) {
	done, total, byFiles := p.work(st)
	if total <= 0 {
		return -1, ""
	}
	if done > total {
		return -1, "estimate exceeded"
	}
	overall := p.overall && !byFiles && p.before <= math.MaxInt64-total && p.after <= math.MaxInt64-total-p.before
	if overall {
		done += p.before
		total += p.before + p.after
	}
	ratio := float64(done) * 100 / float64(total)
	percent = min(99, int(ratio))
	label = fmt.Sprintf("%d%%", percent)
	if p.approx {
		label = fmt.Sprintf("~%.2f%%", min(99.99, ratio))
	}
	if overall {
		label = "Overall " + label
	} else if byFiles {
		label += " files"
	}
	if st.PackWait < transferIdleTimeout && now.Sub(p.start) >= 2*time.Second {
		settled := settledWork(st, byFiles)
		// During initial queue fill, a small first completion is not
		// representative of the sustained transfer rate.
		if !byFiles && settled < st.PendingPackBytes/2 {
			return percent, label
		}
		if overall {
			settled += p.before
		}
		if eta := p.forecast.remaining(now, settled, total); eta != "" {
			label += "  " + eta
		}
	}
	return
}
