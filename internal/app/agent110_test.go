package app

import (
	"syscall"
	"testing"
	"time"
)

func TestAdaptiveBurstAndRecovery(t *testing.T) {
	w := newS3FixedCeiling(8)
	for range 8 {
		if e := w.acquire(t.Context()); e != nil {
			t.Fatal(e)
		}
	}
	for range 8 {
		w.finish(syscall.ECONNRESET)
	}
	if w.active != 0 || w.limit != 4 {
		t.Fatal("one outage", w.limit)
	}
	w.lastCut = time.Now().Add(-time.Minute)
	if err := w.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.finish(syscall.ECONNRESET)
	if w.limit != 2 {
		t.Fatal("persistent outage")
	}
	w = newS3FixedCeiling(8)
	for range 8 {
		w.sample(true, 4<<20, time.Second)
	}
	for range 3 {
		w.sample(true, 5<<20, 2*time.Second)
	}
	if w.limit != 4 {
		t.Fatal("missed rising latency and falling throughput")
	}
}
func TestPersistentBackoff(t *testing.T) {
	var s retrySeries
	for range 100 {
		s.record("io", time.Now())
	}
	if s.delay() != 12*time.Hour {
		t.Fatal(s.delay())
	}
	s.record("denied", time.Now())
	if s.delay() != daemonRetry {
		t.Fatal("new cause")
	}
}
func TestVolumeForecastSpikes(t *testing.T) {
	var rows []capacitySample
	var n int64
	for i, v := range []int64{10000, 10000, 10000, 10000, 10000, 2000} {
		rows, n = capacityTrend(rows, capacitySample{int64(i), v})
	}
	if n != 0 {
		t.Fatal("single spike", n)
	}
	for i, v := range []int64{10000, 9000, 8000, 7000, 6000} {
		rows, n = capacityTrend(rows, capacitySample{int64(i + 6), v})
	}
	if n != 6 {
		t.Fatal("sustained growth", n)
	}
}
