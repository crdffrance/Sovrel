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
