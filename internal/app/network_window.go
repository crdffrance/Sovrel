package app

import (
	"context"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
)

// Worker count is still a hard ceiling. The network window counts individual
// attempts only, so a reconnect or retry delay never holds a slot.
type networkWindow struct {
	mu                  sync.Mutex
	limit, active, good int
	packWrites          int
	changed             chan struct{}
	up, down            [6]rateSamples
	// Separate signal for index catch-up before any payload transfers.
	// Tiny foreground metadata calls must not count as evidence for growth.
	indexes      [3]latencySamples
	s3           bool
	fixedCeiling bool
	ceiling      int
	holdUntil    time.Time
}

type rateSamples struct {
	baseline float64
	slow     int
}

type latencySamples struct {
	baseline time.Duration
	slow     int
	good     int
}

func newNetworkWindow() *networkWindow {
	return &networkWindow{limit: parallel.DefaultWorkers}
}

func newS3Window(workers int) *networkWindow {
	w := newNetworkWindow()
	w.s3 = true
	w.ceiling = max(1, min(workers, parallel.MaxWorkers))
	w.limit = min(2, w.ceiling)
	return w
}

// Start at the configured worker limit for a fixed-size S3 pool. It is
// still safe to back off on congestion, but never exceed this limit.
func newS3FixedCeiling(workers int) *networkWindow {
	w := newS3Window(workers)
	w.fixedCeiling = true
	w.limit = w.ceiling
	return w
}

func (w *networkWindow) acquire(ctx context.Context) error {
	return w.acquireAttempt(ctx, false)
}

// Avoid synchronized bursts in which all workers send multi-MiB packs,
// then all workers wait for their mandatory readback. On a shared uplink
// stagger the second half of a burst until the first uploads complete.
// Never hold a slot while waiting. A slow individual stream must not
// indefinitely prevent other requests from starting.
func (w *networkWindow) acquireAttempt(ctx context.Context, pack bool) error {
	if w == nil {
		return ctx.Err()
	}
	var release <-chan time.Time
	delayed := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		w.mu.Lock()
		stagger := pack && !delayed && w.limit >= 4 && w.packWrites >= (w.limit+1)/2
		if w.active < w.limit && !stagger {
			w.active++
			if pack {
				w.packWrites++
			}
			w.mu.Unlock()
			return nil
		}
		if stagger && release == nil {
			release = time.After(2 * time.Second)
		}
		if w.changed == nil {
			w.changed = make(chan struct{})
		}
		ch := w.changed
		w.mu.Unlock()
		select {
		case <-ch:
		case <-release:
			delayed = true
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
func (w *networkWindow) decrease() {
	w.limit = max(1, w.limit/2)
	w.good = 0
	if w.s3 {
		w.holdUntil = time.Now().Add(15 * time.Second)
	}
	clear(w.up[:])
	clear(w.down[:])
	w.indexes = [3]latencySamples{}
}
func (w *networkWindow) finish(err error) {
	w.finishAttempt(err, false)
}

func (w *networkWindow) finishAttempt(err error, pack bool) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.active--
	if pack {
		w.packWrites--
	}
	if store.Transient(err) {
		w.decrease()
	} else if err == nil && (!w.s3 || (w.fixedCeiling && w.active+1 >= w.limit && w.limit < w.ceiling && time.Now().After(w.holdUntil))) {
		// Fixed pools must recover even on restores made of small objects.
		// Count only concurrent demand after the cooldown. The configured
		// ceiling is always bounded by MaxWorkers.
		w.good++
		if w.good >= max(8, w.limit*3) && w.limit < parallel.MaxWorkers {
			w.good = 0
			w.limit++
		}
	}
	if w.active < w.limit && w.changed != nil {
		close(w.changed)
		w.changed = nil
	}
}

// Compare only substantial data transfers in the same direction. Short
// metadata calls, backoff and intentional bandwidth pacing skew the signal.
func (w *networkWindow) sample(upload bool, size int, elapsed time.Duration) {
	if w == nil || size < 256<<10 || elapsed <= 0 {
		return
	}
	speed := float64(size) / elapsed.Seconds()
	w.mu.Lock()
	defer w.mu.Unlock()
	// On distant S3, a 300 KiB page can take nearly as long as an 8 MiB
	// pack. Compare transfers of similar size, separately in each direction.
	bucket := 0
	if w.s3 {
		for n := size >> 18; n > 1 && bucket < len(w.up)-1; n >>= 1 {
			bucket++
		}
	}
	samples := &w.down[bucket]
	if upload {
		samples = &w.up[bucket]
	}
	if samples.baseline == 0 {
		samples.baseline = speed
		return
	}
	if (speed*4 < samples.baseline || w.s3 && speed*2 < samples.baseline) && elapsed >= 200*time.Millisecond {
		if w.s3 {
			w.good = 0
		}
		samples.slow++
		if samples.slow >= 3 {
			w.decrease()
		}
		return
	}
	samples.slow = 0
	samples.baseline = samples.baseline*0.875 + speed*0.125
	if w.s3 && upload && !w.fixedCeiling && w.limit < w.ceiling && time.Now().After(w.holdUntil) {
		w.good++
		if w.good >= max(4, w.limit*2) {
			w.limit++
			w.good = 0
			// finish wakes blocked attempts once this request has returned.
		}
	}
}

// Index catch-up can be the longest network phase of a backup. Throughput
// in bytes/s is misleading for small objects on a high-latency connection.
// Compare like-sized GETs and require concurrent demand before growing.
// Exclude the caller's transfer pacing and outer reconnect delays.
func (w *networkWindow) sampleIndex(size int, elapsed time.Duration) {
	if w == nil || !w.s3 || size <= 0 || elapsed <= 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var bucket int
	switch {
	case size < 16<<10:
		bucket = 0
	case size < 128<<10:
		bucket = 1
	default:
		bucket = 2
	}
	s := &w.indexes[bucket]
	if s.baseline == 0 {
		s.baseline = elapsed
		return
	}
	// A consistently distant destination is not congestion. React to a
	// sustained relative jump over its own healthy response time.
	if elapsed >= 200*time.Millisecond && elapsed >= s.baseline*3 {
		s.good = 0
		s.slow++
		if s.slow >= 3 {
			w.decrease()
		}
		return
	}
	s.slow = 0
	s.baseline += (elapsed - s.baseline) / 8
	if w.fixedCeiling || w.active < w.limit || w.limit >= w.ceiling || time.Now().Before(w.holdUntil) {
		return
	}
	s.good++
	if s.good >= max(8, w.limit*3) {
		w.limit++
		w.good = 0
		w.indexes = [3]latencySamples{}
	}
}
