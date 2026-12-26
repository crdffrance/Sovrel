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
		done <- visitPagesWithLimit(ctx, s, f.vault, pages, 4, nil, func([]model.Entry) error { return errors.New("unexpected delivery") })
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

func TestPageChecksBeforeOrderedVisit(t *testing.T) {
	f := setup(t)
	w := writer{s: f.store, v: f.vault, opt: f.opt}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var pages []string
	for i := range 5 {
		e := restoreRecord()
		e.Path = fmt.Sprintf("file%d", i)
		r := w.publishPage(ctx, []model.Entry{e})
		if r.err != nil {
			t.Fatal(r.err)
		}
		pages = append(pages, r.id)
	}
	second := make(chan struct{})
	var seen atomic.Int32
	check := func(page []model.Entry) error {
		switch page[0].Path {
		case "file0":
			select {
			case <-second:
			case <-ctx.Done():
				return ctx.Err()
			}
		case "file1":
			close(second)
		}
		seen.Add(1)
		return nil
	}
	visited := 0
	if err := visitPagesWithLimit(ctx, f.store, f.vault, pages, 2, check, func(page []model.Entry) error {
		if page[0].Path != fmt.Sprintf("file%d", visited) || seen.Load() < int32(visited+1) {
			return errors.New("page observed before validation or out of order")
		}
		visited++
		return nil
	}); err != nil || visited != len(pages) {
		t.Fatal(visited, err)
	}

	want := errors.New("bad size in catalog")
	for _, n := range []int{1, 2, 4} {
		visited = 0
		err := visitPagesWithLimit(ctx, f.store, f.vault, pages, n, func(page []model.Entry) error {
			if page[0].Path == "file1" {
				return want
			}
			return nil
		}, func(page []model.Entry) error {
			if page[0].Path != "file0" {
				return errors.New("visited rejected or later page")
			}
			visited++
			return nil
		})
		if !errors.Is(err, want) || visited > 1 {
			t.Fatalf("workers=%d visited=%d: %v", n, visited, err)
		}
	}
}

func TestInlineSnapshotCheck(t *testing.T) {
	f := setup(t)
	snap, _ := f.backup(t)
	if snap.Version != 1 {
		t.Fatalf("need an inline snapshot, got v%d", snap.Version)
	}
	want := errors.New("rejected inline entries")
	_, err := VisitRestoreNamespace(t.Context(), f.store, f.vault, snap.ID, 4, func([]model.Entry) error { return want }, func([]model.Entry, int) error {
		return errors.New("unverified entry reached visitor")
	})
	if !errors.Is(err, want) {
		t.Fatal(err)
	}
}
