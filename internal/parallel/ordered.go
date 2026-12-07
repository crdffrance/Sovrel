// Package parallel runs independent work with bounded memory while applying
// its results in source order.
package parallel

import (
	"context"
	"sync"
)

const DefaultWorkers = 4
const MaxWorkers = 16

type result[T any] struct {
	i     int
	value T
	err   error
}

// Each runs at most workers tasks at once. Results are visited in index order,
// and at most workers completed values can be waiting in memory.
func Each[T any](ctx context.Context, workers, count int, work func(context.Context, int) (T, error), visit func(int, T) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if count == 0 {
		return nil
	}
	if workers < 1 {
		workers = DefaultWorkers
	}
	workers = min(workers, MaxWorkers, count)
	if workers == 1 {
		for i := range count {
			value, err := work(ctx, i)
			if err != nil {
				return err
			}
			if err = visit(i, value); err != nil {
				return err
			}
		}
		return nil
	}
	workCtx, cancel := context.WithCancel(ctx)
	jobs := make(chan int)
	results := make(chan result[T], workers)
	var group sync.WaitGroup
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			for i := range jobs {
				value, err := work(workCtx, i)
				results <- result[T]{i: i, value: value, err: err}
			}
		}()
	}
	defer func() {
		cancel()
		close(jobs)
		group.Wait()
	}()
	pending := make(map[int]result[T], workers)
	sent, next := 0, 0
	for next < count {
		for sent < count && sent-next < workers {
			select {
			case jobs <- sent:
				sent++
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		select {
		case item := <-results:
			if item.err != nil {
				return item.err
			}
			pending[item.i] = item
			for {
				ready, ok := pending[next]
				if !ok {
					break
				}
				delete(pending, next)
				if err := visit(next, ready.value); err != nil {
					return err
				}
				next++
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
