package app

import (
	"context"
	"errors"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestNetworkWindow(t *testing.T) {
	w := newNetworkWindow()
	w.sample(false, 1<<20, 100*time.Millisecond)
	for range 4 {
		w.sample(true, 1<<20, time.Second)
		w.sample(false, 1024, time.Second)
	}
	if w.limit != 4 {
		t.Fatal("unrelated sample reduced the window")
	}
	for range 3 {
		w.sample(false, 1<<20, time.Second)
	}
	if w.limit != 2 {
		t.Fatal(w.limit)
	}
	if err := w.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.finish(syscall.ECONNRESET)
	if w.limit != 1 {
		t.Fatal("disconnect", w.limit)
	}
	if err := w.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := w.acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	w.finish(nil)
	var g sync.WaitGroup
	for range 16 {
		g.Go(func() {
			for range 8 {
				if err := w.acquire(t.Context()); err != nil {
					t.Error(err)
					return
				}
				w.finish(nil)
			}
		})
	}
	g.Wait()
	if w.active != 0 || w.limit < 4 || w.limit > 16 {
		t.Fatal(w.limit, w.active)
	}
}

func TestS3PayloadWindow(t *testing.T) {
	w := newS3Window(5)
	send := func(bytes int, elapsed time.Duration) {
		t.Helper()
		if err := w.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		w.sample(true, bytes, elapsed)
		w.finish(nil)
	}
	for range 40 {
		send(1024, time.Millisecond)
	}
	if w.limit != 2 {
		t.Fatal("metadata must not open the window", w.limit)
	}
	for range 60 {
		send(1<<20, 100*time.Millisecond)
	}
	if w.limit != 5 {
		t.Fatal("wrong ceiling", w.limit)
	}
	for range 3 {
		send(1<<20, 300*time.Millisecond)
	}
	if w.limit != 2 {
		t.Fatal("expected reduced concurrency after slowdown", w.limit)
	}
	for range 20 {
		send(1<<20, 10*time.Millisecond)
	}
	if w.limit != 2 {
		t.Fatal("cooldown ignored")
	}
	w.holdUntil = time.Time{}
	for range 4 {
		send(1<<20, 10*time.Millisecond)
	}
	if w.limit != 3 {
		t.Fatal("no recovery", w.limit)
	}
	if err := w.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.finish(syscall.ECONNRESET)
	if w.limit != 1 {
		t.Fatal("failure did not throttle", w.limit)
	}
	if newS3Window(1).limit != 1 {
		t.Fatal("ignored explicit worker limit")
	}
}
