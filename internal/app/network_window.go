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
	changed             chan struct{}
	up, down            rateSamples
}

type rateSamples struct {
	baseline float64
	slow     int
}

func newNetworkWindow() *networkWindow {
	return &networkWindow{limit: parallel.DefaultWorkers, changed: make(chan struct{})}
}

func (w *networkWindow) acquire(ctx context.Context) error {
	if w == nil {
		return ctx.Err()
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		w.mu.Lock()
		if w.active < w.limit {
			w.active++
			w.mu.Unlock()
			return nil
		}
		ch := w.changed
		w.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
func (w *networkWindow) decrease() {
	w.limit = max(1, w.limit/2)
	w.good = 0
	w.up, w.down = rateSamples{}, rateSamples{}
}
func (w *networkWindow) finish(err error) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.active--
	if store.Transient(err) {
		w.decrease()
	} else if err == nil {
		w.good++
		if w.good >= max(8, w.limit*3) && w.limit < parallel.MaxWorkers {
			w.good = 0
			w.limit++
		}
	}
	if w.active < w.limit {
		close(w.changed)
		w.changed = make(chan struct{})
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
	samples := &w.down
	if upload {
		samples = &w.up
	}
	if samples.baseline == 0 {
		samples.baseline = speed
		return
	}
	if speed*4 < samples.baseline && elapsed >= 200*time.Millisecond {
		samples.slow++
		if samples.slow >= 3 {
			w.decrease()
		}
		return
	}
	samples.slow = 0
	samples.baseline = samples.baseline*0.875 + speed*0.125
}
