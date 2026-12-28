package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/vault"
)

// One ordered batch retains at most 8 MiB of source data. The SQLite
// transaction and all snapshot state remain on the caller goroutine.
const smallBatchSize = 128
const smallFileLimit = 64 << 10
const smallBatchBytes = smallBatchSize * smallFileLimit

// Single-writer workspace. Keep only the bounded containers between
// batches, never source buffers or results from a previous lookup.
type smallScratch struct {
	reads  []smallRead
	files  map[string]*cachedFile
	chunks map[string]string
	writes [2 * smallBatchSize]any
}

type smallRead struct {
	key    string
	stamp  fileStamp
	data   []byte
	chunk  string
	serial bool
	err    error
}

func decodeFile(v *vault.Vault, id string, cipher []byte) (*cachedFile, error) {
	data, err := v.Open("cache/"+id, cipher)
	if err != nil {
		return nil, fmt.Errorf("unauthenticated local cache record: %w", err)
	}
	var f cachedFile
	if err = json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// Distinguish an absent record from an oversized record. Large records still
// go through the normal single-row authenticated lookup.
func (c *cache) prefetchFiles(ctx context.Context, v *vault.Vault, args []any) error {
	if c.prefetched == nil {
		c.prefetched = make(map[string]*cachedFile, len(args))
	}
	for _, a := range args {
		c.prefetched[a.(string)] = nil
	}
	if c.noLegacyHints {
		return nil
	}
	rows, err := c.tx.QueryContext(ctx, "SELECT id,CASE WHEN length(entry)<=8192 THEN entry END FROM files WHERE id IN ("+placeholders(len(args))+")", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var value sql.RawBytes
		if err := rows.Scan(&id, &value); err != nil {
			return err
		}
		if value == nil {
			delete(c.prefetched, id)
			continue
		}
		f, err := decodeFile(v, id, value)
		if err != nil {
			return err
		}
		c.prefetched[id] = f
	}
	return rows.Err()
}

// When every row is present in its original slot with a live pack,
// beginHints has already populated the entire chunk lookup window.
func allSerial(reads []smallRead) bool {
	for i := range reads {
		if !reads[i].serial {
			return false
		}
	}
	return true
}

func (c *cache) prefetchChunks(ctx context.Context, reads []smallRead) error {
	if c.small != nil || c.group != nil && c.group.unchanged && allSerial(reads) {
		return nil
	}
	if c.batchChunks == nil {
		c.batchChunks = make(map[string]string, len(reads))
	}
	var args []any
	for _, r := range reads {
		id := r.chunk
		if f := c.prefetched[r.key]; r.serial && f != nil && len(f.Chunks) == 1 {
			id = f.Chunks[0]
		}
		if id == "" {
			continue
		}
		if _, ok := c.batchChunks[id]; ok {
			continue
		}
		c.batchChunks[id] = ""
		if c.absent(ctx, id) {
			continue
		}
		// Only locally verified, registered packs populate this window.
		// A stale or evicted location still needs the ordinary lookup.
		if pack := c.recent.find(id); pack != "" && c.livePacks[pack] {
			c.batchChunks[id] = pack
			continue
		}
		if args == nil {
			args = make([]any, 0, len(reads))
		}
		args = append(args, id)
	}
	if len(args) == 0 {
		return nil
	}
	if p := c.timing; p != nil {
		p.batches++
		p.keys += int64(len(args))
		start := time.Now()
		defer func() { p.lookup += time.Since(start) }()
	}
	return c.lookupPacks(ctx, args, c.batchChunks)
}

func (c *cache) flushFiles(ctx context.Context) error {
	if len(c.fileWrites) == 0 {
		return nil
	}
	values := strings.TrimSuffix(strings.Repeat("(?,?,unixepoch()),", len(c.fileWrites)/2), ",")
	_, err := c.tx.ExecContext(ctx, "INSERT OR REPLACE INTO files(id,entry,saved) VALUES "+values, c.fileWrites...)
	if err != nil {
		return err
	}
	return c.recordHints(ctx, len(c.fileWrites)/2)
}

func (b *writer) readSmall(ctx context.Context, i sourceItem, r *smallRead, chunkID func([]byte) string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	st := stamp(i.Info)
	if data, handled, err := i.readAnchored(ctx, st); handled {
		if err != nil {
			return err
		}
		r.stamp = st
		if len(data) > 0 {
			r.data = data
			r.chunk = chunkID(data)
		}
		return nil
	}
	f, err := openChecked(ctx, i, st)
	if err != nil {
		return err
	}
	defer f.Close()
	r.stamp = st
	if st.Inode == 0 {
		cached, linked, release := openedFileCacheStamp(f, i.Frozen, st)
		if release != nil {
			release()
		}
		// Hard-link ordering and cached Windows handle guards stay in regular.
		if linked {
			r.serial = true
			return nil
		}
		r.stamp = cached
	}
	data := make([]byte, i.Entry.Size+1)
	n, err := io.ReadFull(sourceReader{ctx: ctx, file: f}, data)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return err
	}
	if err = checkRead(i, f, st, int64(n)); err != nil {
		return err
	}
	if st.Inode == 0 && r.stamp.Inode != 0 && !i.Frozen {
		current, linked, release := openedFileCacheStamp(f, false, st)
		if release != nil {
			release()
		}
		if linked || current.Inode != 0 && current != r.stamp {
			return errSourceChanged
		}
		r.stamp = current
	}
	if n > 0 {
		r.data = data[:n]
		r.chunk = chunkID(r.data)
	}
	return nil
}

// Limit speculative reads separately from remote requests. Re-evaluate the
// runtime CPU quota and available memory during long backups. Never raise
// the operator's concurrency ceiling or oversubscribe small machines.
func readerLimit(limit, cpus int, memory uint64) int {
	return max(1, min(limit, cpus, int(min(memory/(64<<20), uint64(parallel.MaxWorkers)))))
}
func (b *writer) readConcurrency() int {
	b.sampleResources()
	return b.readers
}

func (b *writer) smallFiles(items []sourceItem, handle func(sourceItem, error) error) error {
	if len(items) < 8 {
		for _, i := range items {
			if err := handle(i, b.entry(i)); err != nil {
				return err
			}
		}
		return nil
	}
	b.sampleResources()
	c := b.cache
	if cap(c.scratch.reads) < len(items) {
		c.scratch.reads = make([]smallRead, smallBatchSize)
	}
	reads := c.scratch.reads[:len(items)]
	defer func() {
		clear(reads)
		clear(c.scratch.files)
		clear(c.scratch.chunks)
		c.group = nil
		c.prefetched = nil
		c.batchChunks = nil
		clear(c.fileWrites)
		c.fileWrites = nil
	}()
	// ID consumes its input synchronously. Reuse the host prefix and path
	// buffer within this batch, retaining only the complete keyed IDs.
	key := []byte(b.opt.Host + "\x00")
	prefix := len(key)
	cacheID := b.v.BatchID("cache-path")
	for j := range items {
		key = append(key[:prefix], filepath.Clean(items[j].Abs)...)
		reads[j].key = cacheID(key)
	}
	if err := c.beginHints(b, items, reads); err != nil {
		return err
	}
	if page := c.group; page != nil && page.direct {
		for j := range items {
			if err := b.ctx.Err(); err != nil {
				return err
			}
			i := items[j]
			i.cacheKey = reads[j].key
			entry := i.Entry
			b.stats.CurrentPath = entry.Path
			b.report(!b.opt.BatchProgress || b.stats.Files%smallBatchSize == 0)
			if b.changes != nil {
				b.changes.sampled = false
			}
			row := &page.rows[j]
			b.recordReuse(&entry, &row.file)
			b.stats.Files++
			if err := handle(i, b.finishLocatedEntry(i, entry, row.pack)); err != nil {
				return err
			}
		}
		return nil
	}
	var slots [smallBatchSize]int
	miss := slots[:0]
	for j, i := range items {
		if !c.cold {
			var cached *cachedFile
			var ok bool
			if c.group != nil && c.group.unchanged {
				// beginHints checked every keyed path in order and all packs
				// are live. Still use regular for stamp and chunk validation.
				cached, ok = &c.group.rows[j].file, true
			} else {
				cached, ok = c.prefetched[reads[j].key]
			}
			st := stamp(i.Info)
			if !ok || cached != nil && (st.Inode == 0 || cached.Stat == st) {
				reads[j].serial = true
				continue
			}
		}
		b.stats.CurrentPath = i.Entry.Path
		if !b.opt.BatchProgress || len(miss) == 0 {
			b.report(true)
		}
		miss = append(miss, j)
	}
	c.fileWrites = c.scratch.writes[:0]
	workers := b.readConcurrency()
	start := time.Now()
	var readTime time.Duration
	// Keep ownership of SQLite, stats and pack publication on this thread.
	// The second half reads only its own slots, within the original byte cap.
	// Wait for every speculative read before returning or recycling buffers.
	if len(miss) >= 64 && workers >= 3 && !b.slowRead && (b.stats.DiskBusyPercent < 92 || b.localReadsFast()) {
		half := len(miss) / 2
		split := miss[half]
		if err := b.readMisses(items, reads, miss[:half], workers); err != nil {
			return err
		}
		var readErr error
		var wg sync.WaitGroup
		wg.Go(func() {
			readErr = b.readMisses(items, reads, miss[half:], workers-1)
			readTime = time.Since(start)
		})
		err := b.consumeSmall(items[:split], reads[:split], handle)
		wg.Wait()
		if err != nil {
			return err
		}
		if readErr != nil {
			return readErr
		}
		if err = b.consumeSmall(items[split:], reads[split:], handle); err != nil {
			return err
		}
	} else {
		if len(miss) > 0 {
			if err := b.readMisses(items, reads, miss, workers); err != nil {
				return err
			}
			readTime = time.Since(start)
		}
		if err := b.consumeSmall(items, reads, handle); err != nil {
			return err
		}
	}
	b.observeReadBatch(len(miss), readTime)
	if c.timing != nil {
		c.timing.smallReads += readTime
	}
	return c.saveHints(b.ctx, b.v, reads)
}

func (b *writer) consumeSmall(items []sourceItem, reads []smallRead, handle func(sourceItem, error) error) error {
	if err := b.cache.prefetchChunks(b.ctx, reads); err != nil {
		return err
	}
	for j, i := range items {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		r := &reads[j]
		if r.serial {
			i.cacheKey = r.key
			if err := handle(i, b.entry(i)); err != nil {
				return err
			}
			continue
		}
		if r.err != nil {
			if err := handle(i, fmt.Errorf("%s: %w", i.Entry.Path, r.err)); err != nil {
				return err
			}
			continue
		}
		entry := i.Entry
		b.stats.CurrentPath = entry.Path
		if b.changes != nil {
			b.changes.random = false
			b.changes.sampled = false
		}
		if r.chunk != "" {
			id, err := b.acceptChunk(r.data, true, r.chunk)
			if err != nil {
				return err
			}
			entry.Chunks = []string{id}
		}
		if r.stamp.Inode != 0 {
			if err := b.saveFileHint(r.key, r.stamp, entry.Chunks); err != nil {
				return err
			}
		}
		b.stats.Files++
		b.stats.SourceReadFiles++
		if err := b.finishEntry(i, entry); err != nil {
			return err
		}
	}
	return nil
}

// readMisses uses the existing bounded batch as its result queue. Unlike
// parallel.Each, no in-order consumer needs to hold up the next read.
func (b *writer) readMisses(items []sourceItem, reads []smallRead, miss []int, workers int) error {
	// Workers write distinct slots. Replay errors and update the
	// repository in source order only after all readers have exited.
	var next atomic.Int32
	read := func() {
		chunkID := b.v.BatchID("chunk")
		for b.ctx.Err() == nil {
			// Group adjacent opens to reduce atomic contention on hot trees.
			// Preserve individual identity checks and the ordered result slots.
			groupSize := 4
			if len(miss) < workers*4 {
				groupSize = 1
			}
			k := int(next.Add(int32(groupSize))) - groupSize
			if k >= len(miss) {
				return
			}
			for _, j := range miss[k:min(k+groupSize, len(miss))] {
				if b.ctx.Err() != nil {
					return
				}
				reads[j].err = b.readSmall(b.ctx, items[j], &reads[j], chunkID)
			}
		}
	}
	var group sync.WaitGroup
	for n := min(workers, len(miss)); n > 1; n-- {
		group.Go(read)
	}
	read()
	group.Wait()

	return b.ctx.Err()
}
