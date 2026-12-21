package engine

import (
	"context"
	"runtime"

	"sovrel.local/sovrel/internal/model"
)

// EstimateFileCount is a display hint for large ordinary trees. Directory
// identity, path filters and source boundaries still apply. A protected
// hard link can overstate the count because we never inspect regular-file
// identities here. The real walk always checks every identity independently.
// ok=false means the caller needs the full estimator for this selection.
func EstimateFileCount(ctx context.Context, opt model.Options, job model.Job) (files int64, ok bool, err error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" || job.Database != nil || job.Capture != nil {
		return 0, false, nil
	}
	for _, r := range job.Roots {
		if r.CheckSource != nil || r.Cautious || r.Marker != "" || r.OriginalPath != "" || len(r.Include) > 0 {
			return 0, false, nil
		}
	}
	p, err := protect(append(append([]string{}, opt.ExcludePaths...), opt.CacheDir))
	if err != nil {
		return 0, false, err
	}
	var pace inventoryPacer
	var dirs int64
	count := func(dir bool) error {
		if dir {
			dirs++
			if dirs%128 != 0 {
				return nil
			}
		} else {
			files++
			if files%32768 != 0 {
				return nil
			}
		}
		return pace.yield(ctx, opt.CacheDir)
	}
	w := walker{protected: p, countOnly: count, emit: func(sourceItem) error { return count(true) }}
	for _, r := range job.Roots {
		if err := w.walk(ctx, r); err != nil {
			return 0, false, err
		}
	}
	return files, true, ctx.Err()
}
