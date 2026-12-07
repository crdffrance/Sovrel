package parallel

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func TestEachRunsConcurrentlyAndVisitsInOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ready := make(chan struct{})
	var started atomic.Int32
	var active, maximum atomic.Int32
	var seen []int
	err := Each(ctx, 2, 5, func(ctx context.Context, i int) (int, error) {
		n := active.Add(1)
		defer active.Add(-1)
		for {
			old := maximum.Load()
			if n <= old || maximum.CompareAndSwap(old, n) {
				break
			}
		}
		if i < 2 {
			if started.Add(1) == 2 {
				close(ready)
			}
			select {
			case <-ready:
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}
		return i, nil
	}, func(_ int, value int) error { seen = append(seen, value); return nil })
	if err != nil || maximum.Load() != 2 || !reflect.DeepEqual(seen, []int{0, 1, 2, 3, 4}) {
		t.Fatalf("parallel order: max=%d seen=%v err=%v", maximum.Load(), seen, err)
	}
}

func TestEachCancelsOutstandingWorkOnError(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	want := errors.New("failed read")
	err := Each(ctx, 2, 2, func(ctx context.Context, i int) (int, error) {
		if i == 0 {
			<-started
			return 0, want
		}
		close(started)
		<-ctx.Done()
		return 0, ctx.Err()
	}, func(_ int, _ int) error { return nil })
	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
}
