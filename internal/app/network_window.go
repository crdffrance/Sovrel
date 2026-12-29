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
	compressed   latencySamples
	s3           bool
	fixedCeiling bool
	ceiling      int
	holdUntil    time.Time
	lastCut      time.Time
}

type rateSamples struct {
	baseline float64
	latency  time.Duration
	slow     int
	samples  uint32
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

// Reserve capacity for authenticated readback on asymmetric links.
// Wait for multiple comparable payload samples in each direction and
// leave a dead band around the default even split. The timeout below
// keeps capacity available when the next GET is delayed.
func (w *networkWindow) uploadSlots() int {
	half := (w.limit + 1) / 2
	for i := len(w.up) - 1; i >= 4; i-- {
		up, down := w.up[i], w.down[i]
		if up.samples < 4 || down.samples < 4 {
			continue
		}
		if down.baseline > 2*up.baseline {
			return min(w.limit-1, half+1)
		}
		if up.baseline > 2*down.baseline && half > 2 {
			return half - 1
		}
		break
	}
	return half
}

// Keep a readback slot for at most half a typical large upload.
// Cold and recovering connections retain the conservative two seconds.
// The caller holds w.mu. This never changes the configured worker limit.
func (w *networkWindow) staggerDelay() time.Duration {
	if time.Now().Before(w.holdUntil) {
		return 2 * time.Second
	}
	for i := len(w.up) - 1; i >= 4; i-- {
		sample := w.up[i]
		if sample.samples >= 4 && sample.slow == 0 && sample.baseline > 2<<20 {
			return max(200*time.Millisecond, min(2*time.Second, time.Duration(float64(time.Second)*(4<<20)/sample.baseline)))
		}
	}
	return 2 * time.Second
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
		stagger := pack && !delayed && w.limit >= 4 && w.packWrites >= w.uploadSlots()
		if w.active < w.limit && !stagger {
			w.active++
			if pack {
				w.packWrites++
			}
			w.mu.Unlock()
			return nil
		}
		if stagger && release == nil {
			release = time.After(w.staggerDelay())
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
	w.compressed = latencySamples{}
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
		// A single VPN interruption may terminate all in-flight requests.
		// Treat the burst as one congestion event rather than halving once
		// per worker. Continued failures still drive the pool down to one.
		now := time.Now()
		if !w.s3 || now.Sub(w.lastCut) >= time.Second {
			w.decrease()
			w.lastCut = now
		}
		w.good = 0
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
	if samples.samples < 4 {
		samples.samples++
	}
	if samples.baseline == 0 {
		samples.baseline = speed
		samples.latency = elapsed
		return
	}
	congested := w.s3 && samples.samples >= 4 && samples.latency > 0 && elapsed >= 2*samples.latency && speed*4 < samples.baseline*3
	if (speed*4 < samples.baseline || w.s3 && speed*2 < samples.baseline || congested) && elapsed >= 200*time.Millisecond {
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
	samples.latency += (elapsed - samples.latency) / 8
	samples.baseline = samples.baseline*0.875 + speed*0.125
	// A read-only recovery can run for hours without a PUT. Grow on
	// sustained demand for large packs only; exclude isolated reads, small
	// metadata requests and readback competing with outstanding uploads.
	busyRead := !upload && size >= 1<<20 && w.active >= w.limit && w.packWrites == 0 && samples.samples >= 4
	if w.s3 && (upload || busyRead) && !w.fixedCeiling && w.limit < w.ceiling && time.Now().After(w.holdUntil) {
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

// Compressed data packs can fall below the normal throughput sampler.
// Require sustained demand and comparable latencies. Never count metadata.
func (w *networkWindow) smallPayload(size int, elapsed time.Duration) {
	if w == nil || !w.s3 || w.fixedCeiling || size < 32<<10 || size >= 256<<10 || elapsed <= 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if time.Now().Before(w.holdUntil) {
		return
	}
	x := &w.compressed
	if x.baseline == 0 {
		x.baseline = elapsed
		return
	}
	if elapsed > 2*x.baseline && elapsed > 250*time.Millisecond {
		x.good = 0
		x.slow++
		if x.slow >= 3 {
			w.decrease()
		}
		return
	}
	x.slow = 0
	x.baseline += (elapsed - x.baseline) / 8
	if w.active >= w.limit && w.limit < w.ceiling {
		x.good++
		if x.good >= max(6, w.limit*2) {
			w.limit++
			w.good = 0
			x.good = 0
		}
	} else {
		x.good = 0
	}
}
