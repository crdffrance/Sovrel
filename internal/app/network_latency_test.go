package app

import (
	"context"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
)

func TestS3IndexLatencyWindow(t *testing.T) {
	w := newS3Window(6)
	samples := func(n, size int, full bool, elapsed time.Duration) {
		t.Helper()
		for range n {
			active := 1
			if full {
				active = w.limit
			}
			for range active {
				if err := w.acquire(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			w.sampleIndex(size, elapsed)
			for range active {
				w.finish(nil)
			}
		}
	}
	const steady = 350 * time.Millisecond
	samples(60, 1024, false, steady)
	if w.limit != 2 {
		t.Fatalf("serial demand opened window %d", w.limit)
	}
	samples(80, 1024, true, steady)
	if w.limit != 6 {
		t.Fatalf("stable RTT did not reach ceiling %d", w.limit)
	}
	samples(5, 512<<10, true, steady*5)
	samples(2, 1024, true, steady*4)
	if w.limit != 6 {
		t.Fatal("overreacted to different size or transient spikes")
	}
	samples(1, 1024, true, steady*4)
	samples(80, 1024, true, steady)
	if w.limit != 3 {
		t.Fatalf("no sustained backoff or cooldown %d", w.limit)
	}
	w.holdUntil = time.Time{}
	samples(80, 1024, true, steady)
	if w.limit != 6 {
		t.Fatalf("window did not recover %d", w.limit)
	}
}

func TestS3FixedCeilingRecovery(t *testing.T) {
	for _, workers := range []int{1, 2, 7, parallel.MaxWorkers + 1} {
		w := newS3FixedCeiling(workers)
		want := min(workers, parallel.MaxWorkers)
		if w.limit != want {
			t.Fatalf("initial limit %d for %d", w.limit, workers)
		}
		if err := w.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		w.finish(syscall.ECONNRESET)
		if w.limit != max(1, want/2) {
			t.Fatalf("failure ignored %d", w.limit)
		}
		w.holdUntil = time.Time{}
		for range 400 {
			busy := w.limit
			for range busy {
				if err := w.acquire(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			w.sample(false, 4096, 100*time.Millisecond)
			for range busy {
				w.finish(nil)
			}
		}
		if w.limit != want {
			t.Fatalf("restore recovery limit %d, want %d", w.limit, want)
		}
	}
}

type pageHintBackend struct{ store.Store }

func (pageHintBackend) PreferPageRead() bool { return true }

func TestS3PageHintTransferScope(t *testing.T) {
	s := &transferStore{current: pageHintBackend{}}
	if !s.PreferPageRead() {
		t.Fatal("missing prediction")
	}
	s.aborted = context.Canceled
	if s.PreferPageRead() {
		t.Fatal("aborted store can never skip publication")
	}
	s.aborted = nil
	s.current = store.NewReplica(nil, pageHintBackend{})
	if s.PreferPageRead() {
		t.Fatal("mirror must run conditional PUT and repair")
	}
}

type distantStore struct{ store.Store }

func (distantStore) HighLatencyS3() bool { return true }

type nearbyStore struct{ store.Store }

func (nearbyStore) HighLatencyS3() bool { return false }

func TestS3PageWindowLimits(t *testing.T) {
	w := newS3FixedCeiling(4)
	s := &transferStore{current: nearbyStore{}, window: w}
	if s.S3PageWindow() != 2 {
		t.Fatal("short-link page limit")
	}
	s.current = distantStore{}
	if s.S3PageWindow() != 4 {
		t.Fatal("no overlap on the long link")
	}
	s.pace.rate = 1
	if s.S3PageWindow() != 1 {
		t.Fatal("expanded a rate-limited transfer")
	}
	s.pace.rate = 0
	s.current = store.NewReplica(nil, distantStore{})
	if s.S3PageWindow() != 1 {
		t.Fatal("expanded a mirror")
	}
	s.current = distantStore{}
	if err := w.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.finish(syscall.ECONNRESET)
	if s.S3PageWindow() != 1 {
		t.Fatal("ignored cooldown")
	}
	w.holdUntil = time.Time{}
	if s.S3PageWindow() != 2 {
		t.Fatal("ignored reduced limit")
	}
	s.aborted = context.Canceled
	if s.S3PageWindow() != 1 {
		t.Fatal("aborted transfer")
	}
}

func TestS3MixedPayloadSizes(t *testing.T) {
	for _, upload := range []bool{false, true} {
		w := newS3FixedCeiling(4)
		for range 10 {
			w.sample(upload, 8<<20, 450*time.Millisecond)
			w.sample(upload, 320<<10, 430*time.Millisecond)
		}
		if w.limit != 4 {
			t.Fatal("page mistaken for congested pack")
		}
		for range 3 {
			w.sample(upload, 8<<20, 2*time.Second)
			w.sample(upload, 320<<10, 430*time.Millisecond)
		}
		if w.limit != 2 {
			t.Fatal("missed repeated slowdown in packs")
		}
	}
}

func TestS3StaggerScope(t *testing.T) {
	const size = 8 << 20
	tr := &transferStore{window: newS3FixedCeiling(4), current: nearbyStore{}}
	if !tr.staggerPack("packs/x", size) || tr.staggerPack("pages/x", size) || tr.staggerPack("packs/x", 1<<20) {
		t.Fatal("pack threshold")
	}
	tr.pace.rate = 1
	if tr.staggerPack("packs/x", size) {
		t.Fatal("rate-limited")
	}
	tr.pace.rate = 0
	tr.current = store.NewReplica(nil, nearbyStore{})
	if tr.staggerPack("packs/x", size) {
		t.Fatal("replica")
	}
	tr.current = distantStore{}
	if tr.staggerPack("packs/x", size) {
		t.Fatal("latency alone")
	}
	tr.window.sample(true, size, 2*time.Second)
	if !tr.staggerPack("packs/x", size) {
		t.Fatal("slow pack")
	}
	tr.window = newS3FixedCeiling(4)
	tr.window.sample(true, size, 100*time.Millisecond)
	tr.current = nearbyStore{}
	if tr.staggerPack("packs/x", size) {
		t.Fatal("fast store")
	}
}

func TestS3StaggerBounded(t *testing.T) {
	for _, mode := range []string{"complete", "cancel", "timeout", "backoff"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newS3FixedCeiling(4)
				for range 2 {
					if err := w.acquireAttempt(t.Context(), true); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- w.acquireAttempt(ctx, true) }()
				synctest.Wait()
				if len(done) != 0 || w.active != 2 || w.packWrites != 2 {
					t.Fatal("staggered request took a slot")
				}
				// Readbacks and metadata must be able to use both idle slots.
				for range 2 {
					if err := w.acquire(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				w.finish(nil)
				w.finish(nil)
				synctest.Wait()
				if len(done) != 0 {
					t.Fatal("premature admission")
				}
				switch mode {
				case "cancel":
					cancel()
				case "timeout":
					time.Sleep(2 * time.Second)
				case "complete":
					w.finishAttempt(nil, true)
				case "backoff":
					w.finishAttempt(syscall.ECONNRESET, true)
				}
				err := <-done
				if mode == "cancel" {
					if err != context.Canceled {
						t.Fatal(err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if w.active > w.limit || w.packWrites != w.active {
					t.Fatal("bad accounting")
				}
				for w.active > 0 {
					w.finishAttempt(nil, true)
				}
				if w.packWrites != 0 {
					t.Fatal("leaked upload")
				}
			})
		})
	}
}

func TestS3DuplexAsymmetry(t *testing.T) {
	for _, tt := range []struct {
		up, down time.Duration
		slots    int
	}{
		{4 * time.Second, time.Second, 4}, {time.Second, time.Second, 3}, {time.Second, 4 * time.Second, 2},
	} {
		w := newS3FixedCeiling(6)
		for i := 0; i < 4; i++ {
			if w.uploadSlots() != 3 {
				t.Fatal("adjusted before four full samples")
			}
			w.sample(true, 8<<20, tt.up)
			w.sample(false, 8<<20, tt.down)
		}
		if w.uploadSlots() != tt.slots {
			t.Fatal(w.uploadSlots())
		}
		w.decrease()
		if w.uploadSlots() != 2 {
			t.Fatal("stale samples after backoff")
		}
	}
}

func TestS3UploadStaggerBudget(t *testing.T) {
	w := newS3Window(8)
	if w.staggerDelay() != 2*time.Second {
		t.Fatal("cold start")
	}
	w.up[5] = rateSamples{samples: 4, baseline: 8 << 20}
	if w.staggerDelay() != 500*time.Millisecond {
		t.Fatal("measured delay")
	}
	w.up[5].baseline = 1 << 30
	if w.staggerDelay() != 200*time.Millisecond {
		t.Fatal("minimum stagger")
	}
	w.holdUntil = time.Now().Add(time.Minute)
	if w.staggerDelay() != 2*time.Second {
		t.Fatal("backoff ignored")
	}
}

func TestDistantPackRecovery(t *testing.T) {
	w := newS3FixedCeiling(4)
	s := &transferStore{current: distantStore{}, window: w}
	if s.S3ShortPacks() {
		t.Fatal("latency alone is not congestion")
	}
	for range 4 {
		w.sample(true, 8<<20, 6*time.Second)
	}
	if !s.S3ShortPacks() {
		t.Fatal("slow distant link")
	}
	for range 4 {
		w.sample(true, 4<<20, time.Second)
	}
	if s.S3ShortPacks() {
		t.Fatal("recovered uplink")
	}
	w.decrease()
	if !s.S3ShortPacks() {
		t.Fatal("retry cooldown")
	}
	s.pace.rate = 1
	if s.S3ShortPacks() {
		t.Fatal("paced")
	}
	s.pace.rate = 0
	s.current = store.NewReplica(nil, distantStore{})
	if s.S3ShortPacks() {
		t.Fatal("replica")
	}
	s.current = nearbyStore{}
	if s.S3ShortPacks() {
		t.Fatal("nearby")
	}
	s.current = distantStore{}
	s.aborted = context.Canceled
	if s.S3ShortPacks() {
		t.Fatal("interrupted store")
	}
}
