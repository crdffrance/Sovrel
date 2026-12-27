package maint

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

const restorePackSlots = 4

// Leave at least 256 MiB of measured headroom per extra decoded pack.
func packCapacity(available uint64, workers int) int {
	return restorePackSlots + min(restorePackSlots, max(0, workers-1), int(min(uint64(restorePackSlots), available/(256<<20))))
}

type cachedPack struct {
	id     string
	chunks map[string][]byte
}

// Shared between directory and individual file publication within one
// restore only. A partial set of chunks must never enter the pack cache.
type sharedChunks map[string]map[string][]byte

type blockReader struct {
	measure   *restoreMeasure
	namedOnly atomic.Bool
	slowPack  atomic.Bool
	s         store.Store
	v         *vault.Vault
	c         *catalog
	// Most recently used first. Each v1 pack holds at most 10 MiB of chunk payload.
	packs     [2 * restorePackSlots]cachedPack
	cacheSize int
	resample  time.Time
	mu        sync.Mutex
	loading   map[string]*packCall
	// Only set during a fail-fast group. Share a failed fetch even while
	// its caller is still recording the error, before cancellation reaches
	// the other writers. Never remember failures for long-lived readers.
	groupFailures map[string]error
	collect       sharedChunks // protected by mu while the directory writers run
	collected     sharedChunks // immutable after the directory writers join
	slots         chan struct{}
	workers       int
	prefetch      chan struct{}
	writers       chan struct{}
}

type packCall struct {
	done   chan struct{}
	chunks map[string][]byte
	err    error
}

func (r *blockReader) readPack(ctx context.Context, id string) (map[string][]byte, error) {
	r.mu.Lock()
	for i, pack := range r.packs[:r.cacheSize] {
		if pack.id == id {
			copy(r.packs[1:i+1], r.packs[:i])
			r.packs[0] = pack
			r.mu.Unlock()
			return pack.chunks, nil
		}
	}
	if err := r.groupFailures[id]; err != nil {
		r.mu.Unlock()
		return nil, err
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
	if m := r.measure; m != nil {
		m.Fetches++
		if m.seen[id] {
			m.Repeated++
		} else if len(m.seen) < 65536 {
			m.seen[id] = true
		}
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
	// Measure a verified cache miss only, excluding time queued for a slot.
	// The folder writer can hide a slow fetch under the preceding writes.
	started := time.Now()
	chunks, err := r.c.readPack(ctx, r.s, r.v, id)
	if r.measure != nil {
		r.measure.fetched.Add(int64(time.Since(started)))
	}
	if err == nil {
		r.slowPack.Store(time.Since(started) >= 40*time.Millisecond)
	}
	if r.slots != nil {
		<-r.slots
	}
	r.mu.Lock()
	delete(r.loading, id)
	call.chunks, call.err = chunks, err
	if err == nil {
		// Tuning is local to this reader. Grow only after slow authenticated
		// fetches and when the host has headroom. Sample on misses, not files.
		now := time.Now()
		if r.cacheSize == 0 || !now.Before(r.resample) {
			size := restorePackSlots
			if r.slowPack.Load() || r.cacheSize > restorePackSlots {
				size = packCapacity(parallel.MemoryBudget(), r.workers)
			}
			if size < r.cacheSize {
				clear(r.packs[size:])
			}
			r.cacheSize = size
			r.resample = now.Add(5 * time.Second)
		}
		last := r.cacheSize - 1
		r.packs[last] = cachedPack{}
		copy(r.packs[1:], r.packs[:last])
		r.packs[0] = cachedPack{id, chunks}
		// Copy only planned bytes from a verified pack. A slice might
		// otherwise keep the entire pack alive after eviction.
		for key, saved := range r.collect[id] {
			if data := chunks[key]; saved == nil && len(data) > 0 && int64(len(data)) == r.c.at(key).size {
				r.collect[id][key] = bytes.Clone(data)
			}
		}
	} else if r.groupFailures != nil && ctx.Err() == nil {
		r.groupFailures[id] = err
	}
	close(call.done)
	r.mu.Unlock()
	return chunks, err
}

func newBlockReader(s store.Store, v *vault.Vault, c *catalog, workers int) *blockReader {
	if workers < 1 {
		workers = parallel.DefaultWorkers
	}
	workers = min(workers, parallel.MaxWorkers)
	return &blockReader{
		s: s, v: v, c: c, workers: workers,
		slots:    make(chan struct{}, workers),
		prefetch: make(chan struct{}, max(0, min(workers, 8)-2)),
	}
}

// writeFile only hands authenticated bytes to the temporary output file.
func (r *blockReader) writeFile(ctx context.Context, out io.Writer, e model.Entry, progress *restoreProgress) error {
	if r.writers != nil {
		select {
		case r.writers <- struct{}{}:
			defer func() { <-r.writers }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(e.Chunks) == 0 {
		return nil
	}
	if len(e.Chunks) == 1 {
		id := e.Chunks[0]
		loc := r.c.at(id)
		data := r.collected[loc.pack][id]
		if data == nil {
			chunks, err := r.readPack(ctx, loc.pack)
			if err != nil {
				return failIntegrity(ctx, r.s, r.v, err)
			}
			data = chunks[id]
		}
		if len(data) == 0 || int64(len(data)) != loc.size {
			return failIntegrity(ctx, r.s, r.v, fmt.Errorf("missing chunk %s", id))
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if n, err := out.Write(data); err != nil {
			return err
		} else if n != len(data) {
			return io.ErrShortWrite
		}
		progress.wrote(len(data))
		return nil
	}
	type packRun struct {
		pack       string
		start, end int
	}
	var runs []packRun
	for i, id := range e.Chunks {
		pack := r.c.at(id).pack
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
			loc := r.c.at(id)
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

// A small file may spend much longer waiting for durable storage than
// authenticating or copying data. Allow more local syncs in flight without
// increasing the requested number of readers, pack downloads or decoders.
func (r *blockReader) fileWorkers(files []restoreFile, resume bool) int {
	if resume || r.workers < 2 || r.workers >= parallel.MaxWorkers || len(files) < 32 {
		return r.workers
	}
	small := 0
	for _, f := range files {
		if f.entry.Size <= 64<<10 && len(f.entry.Chunks) <= 1 {
			small++
		}
		if small >= max(32, (len(files)+1)/2) {
			r.writers = make(chan struct{}, r.workers)
			return min(parallel.MaxWorkers, r.workers*4)
		}
	}
	return r.workers
}

// Verified files may complete independently. A slow sync must not keep
// unrelated publication slots idle. Links and directory metadata still wait
// for all workers, and the first error cancels outstanding downloads.
func (r *blockReader) publishFiles(ctx context.Context, files []restoreFile, resume bool, progress *restoreProgress, write func(context.Context, restoreFile) error) error {
	workers := min(len(files), r.fileWorkers(files, resume))
	run, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for run.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= len(files) {
					return
				}
				if err := write(run, files[i]); err != nil {
					cancel(fmt.Errorf("%s: %w", files[i].name, err))
					return
				}
				progress.fileDone()
			}
		})
	}
	wg.Wait()
	return context.Cause(run)
}
