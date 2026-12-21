package engine

import (
	"context"
	"sync"
	"sync/atomic"

	"sovrel.local/sovrel/internal/parallel"
)

// Index imports are independent. If a slow GET blocks one worker, the
// remaining workers can keep the SQLite writer busy. The index position
// travels with the decoded entries: it is never inferred from arrival order.
// This is deliberately not used for source files or manifest publication.
func pipelineIndexes[T any](ctx context.Context, workers, count int, fetch func(context.Context, int) (T, error), apply func(int, T) error) error {
	if workers == 1 || count <= 2 {
		return parallel.Each(ctx, workers, count, fetch, apply)
	}
	if workers < 1 {
		workers = parallel.DefaultWorkers
	}
	workers = min(workers, parallel.MaxWorkers, count)
	type item struct {
		i     int
		value T
		err   error
	}
	readCtx, cancel := context.WithCancel(ctx)
	results := make(chan item, 2)
	var next atomic.Int64
	var group sync.WaitGroup
	defer func() { cancel(); group.Wait() }()
	for range workers {
		group.Go(func() {
			for readCtx.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= count {
					return
				}
				v, err := fetch(readCtx, i)
				select {
				case results <- item{i, v, err}:
					if err != nil {
						return
					}
				case <-readCtx.Done():
					return
				}
			}
		})
	}
	for range count {
		select {
		case v := <-results:
			if v.err != nil {
				return v.err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := apply(v.i, v.value); err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return ctx.Err()
}
