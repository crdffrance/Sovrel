package engine

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

func TestRestorePageWorkerBounds(t *testing.T) {
	for _, tc := range []struct {
		workers, pages int
		memory         uint64
		want           int
	}{
		{1, 200, 8 << 30, 1}, {16, 1, 8 << 30, 1}, {16, 200, (2 << 30) - 1, 1},
		{16, 31, 8 << 30, 2}, {16, 32, (4 << 30) - 1, 2}, {2, 32, 4 << 30, 2},
		{3, 32, 4 << 30, 3}, {16, 32, 4 << 30, 4},
	} {
		if got := restorePageWorkers(tc.workers, tc.pages, tc.memory); got != tc.want {
			t.Errorf("%+v: got %d", tc, got)
		}
	}
}

type blockedPageStore struct {
	store.Store
	reads atomic.Int32
	both  chan struct{}
}

func (s *blockedPageStore) Get(ctx context.Context, key string) ([]byte, error) {
	if s.reads.Add(1) == 2 {
		close(s.both)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRestorePageReadWindowAndCancel(t *testing.T) {
	f := setup(t)
	s := &blockedPageStore{Store: f.store, both: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pages := make([]string, 32)
	for i := range pages {
		pages[i] = fmt.Sprintf("%064x", i)
	}
	done := make(chan error, 1)
	go func() {
		done <- visitPagesWithLimit(ctx, s, f.vault, pages, 4, func([]model.Entry) error { return errors.New("unexpected delivery") })
	}()
	select {
	case <-s.both:
		cancel()
	case <-ctx.Done():
		t.Fatal("two readers did not start")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || s.reads.Load() != 2 {
			t.Fatalf("reads=%d err=%v", s.reads.Load(), err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not drain waiting readers")
	}
}
