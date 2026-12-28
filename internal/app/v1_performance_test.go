package app

import (
	"errors"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/store"
)

func TestHeartbeatReservesCompatibilityPosts(t *testing.T) {
	var b heartbeatBudget
	now := time.Now()
	for range 17 {
		for range 2 {
			if err := b.reserve(now); err != nil {
				t.Fatal(err)
			}
		}
		now = now.Add(2 * time.Second)
	}
	var d heartbeatDelay
	if !errors.As(b.reserve(now), &d) || d.wait != 27*time.Second {
		t.Fatal(d)
	}
	if b.reserve(now.Add(d.wait)) != nil {
		t.Fatal("did not recover")
	}
	for val, want := range map[string]time.Duration{"missing": 15 * time.Second, "45": 45 * time.Second, "0": 15 * time.Second} {
		if rateDelay(val, now) != want {
			t.Fatal(val)
		}
	}
}

func TestHeartbeatCacheNegotiatesCountersOnly(t *testing.T) {
	b := heartbeatBudget{}
	now := time.Now()
	report := func() fleet.Report {
		return fleet.Report{Plans: []fleet.Status{{Name: "default", Live: &fleet.LiveStatus{Ops: &fleet.Operations{FileMetrics: &fleet.FileMetrics{ReadBytes: 35}, Forecast: &fleet.Forecast{Done: 2}}}}}}
	}
	r := report()
	b.trial = fileMetricsBit
	b.prepare(&r, now)
	if r.Plans[0].Live.Ops.FileMetrics == nil {
		t.Fatal("memorized failed exchange")
	}
	b.trial = fileMetricsBit
	b.accept(now)
	b.prepare(&r, now.Add(time.Minute))
	o := r.Plans[0].Live.Ops
	if o.FileMetrics != nil || o.Forecast == nil || o.Forecast.Done != 2 {
		t.Fatal(o)
	}
	r = report()
	b.prepare(&r, now.Add(2*time.Minute))
	if r.Plans[0].Live.Ops.FileMetrics == nil {
		t.Fatal("no capability probe")
	}
}

func TestS3CompressedWindow(t *testing.T) {
	w := newS3Window(4)
	s := &transferStore{current: distantStore{}, window: w}
	if !s.S3Pipeline() {
		t.Fatal("no distant pipeline")
	}
	for range 50 {
		w.smallPayload(128<<10, 400*time.Millisecond)
	}
	if w.limit != 2 {
		t.Fatal("idle growth")
	}
	for range 30 {
		w.active = w.limit
		w.smallPayload(96<<10, 400*time.Millisecond)
	}
	if w.limit != 4 {
		t.Fatal(w.limit)
	}
	for range 3 {
		w.smallPayload(96<<10, 2*time.Second)
	}
	if w.limit != 2 || s.S3Pipeline() {
		t.Fatal("cooldown ignored")
	}
	w.holdUntil = time.Time{}
	s.pace.rate = 1
	if s.S3Pipeline() {
		t.Fatal("bandwidth cap")
	}
	s.pace.rate = 0
	s.current = store.NewReplica(nil, distantStore{})
	if s.S3Pipeline() {
		t.Fatal("replica")
	}
	s.current = nearbyStore{}
	if s.S3Pipeline() {
		t.Fatal("low latency")
	}
}
