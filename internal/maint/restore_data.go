package maint

import (
	"context"
	"fmt"
	"io"
	"sync"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type cachedPack struct {
	id     string
	chunks map[string][]byte
}

type blockReader struct {
	s store.Store
	v *vault.Vault
	c *catalog
	// Most recently used first. Each v1 pack holds at most 10 MiB of chunk payload.
	packs    [4]cachedPack
	mu       sync.Mutex
	loading  map[string]*packCall
	slots    chan struct{}
	workers  int
	prefetch chan struct{}
}

type packCall struct {
	done   chan struct{}
	chunks map[string][]byte
	err    error
}

func (r *blockReader) readPack(ctx context.Context, id string) (map[string][]byte, error) {
	r.mu.Lock()
	for i, pack := range r.packs {
		if pack.id == id {
			copy(r.packs[1:i+1], r.packs[:i])
			r.packs[0] = pack
			r.mu.Unlock()
			return pack.chunks, nil
		}
	}
	if call := r.loading[id]; call != nil {
		r.mu.Unlock()
		select {
		case <-call.done:
			return call.chunks, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if r.loading == nil {
		r.loading = make(map[string]*packCall)
	}
	call := &packCall{done: make(chan struct{})}
	r.loading[id] = call
	r.mu.Unlock()
	if r.slots != nil {
		select {
		case r.slots <- struct{}{}:
		case <-ctx.Done():
			r.mu.Lock()
			delete(r.loading, id)
			call.err = ctx.Err()
			close(call.done)
			r.mu.Unlock()
			return nil, ctx.Err()
		}
	}
	chunks, err := r.c.readPack(ctx, r.s, r.v, id)
	if r.slots != nil {
		<-r.slots
	}
	r.mu.Lock()
	delete(r.loading, id)
	call.chunks, call.err = chunks, err
	if err == nil {
		last := len(r.packs) - 1
		r.packs[last] = cachedPack{}
		copy(r.packs[1:], r.packs[:last])
		r.packs[0] = cachedPack{id, chunks}
	}
	close(call.done)
	r.mu.Unlock()
	return chunks, err
}

func newBlockReader(s store.Store, v *vault.Vault, c *catalog, workers int) *blockReader {
	return &blockReader{
		s: s, v: v, c: c, workers: workers,
		slots:    make(chan struct{}, workers),
		prefetch: make(chan struct{}, max(0, min(workers, 8)-2)),
	}
}

// writeFile only hands authenticated bytes to the temporary output file.
func (r *blockReader) writeFile(ctx context.Context, out io.Writer, e model.Entry, progress *restoreProgress) error {
	type packRun struct {
		pack       string
		start, end int
	}
	var runs []packRun
	for i, id := range e.Chunks {
		pack := r.c.chunks[id].pack
		if len(runs) == 0 || runs[len(runs)-1].pack != pack {
			runs = append(runs, packRun{pack: pack, start: i, end: i + 1})
		} else {
			runs[len(runs)-1].end = i + 1
		}
	}
	workers := min(r.workers, 2)
	// Reserve extra lookahead for a large file without blocking other files.
	// Across the restore, at most six extra verified packs can be queued.
	extra := 0
	if len(runs) >= 8 {
	acquire:
		for workers+extra < len(runs) {
			select {
			case r.prefetch <- struct{}{}:
				extra++
			default:
				break acquire
			}
		}
	}
	defer func() {
		for range extra {
			<-r.prefetch
		}
	}()
	return parallel.Each(ctx, workers+extra, len(runs), func(ctx context.Context, i int) (map[string][]byte, error) {
		chunks, err := r.readPack(ctx, runs[i].pack)
		if err != nil {
			return nil, failIntegrity(ctx, r.s, r.v, err)
		}
		return chunks, nil
	}, func(i int, chunks map[string][]byte) error {
		for _, id := range e.Chunks[runs[i].start:runs[i].end] {
			if err := ctx.Err(); err != nil {
				return err
			}
			loc := r.c.chunks[id]
			data := chunks[id]
			if int64(len(data)) != loc.size {
				return failIntegrity(ctx, r.s, r.v, fmt.Errorf("missing chunk %s", id))
			}
			if _, err := out.Write(data); err != nil {
				return err
			}
			progress.wrote(len(data))
		}
		return nil
	})
}
