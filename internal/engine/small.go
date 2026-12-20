package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/vault"
)

// One ordered batch retains at most 8 MiB of source data. The SQLite
// transaction and all snapshot state remain on the caller goroutine.
const smallBatchSize = 128
const smallFileLimit = 64 << 10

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
	if c.cold {
		return nil
	}
	c.prefetched = make(map[string]*cachedFile, len(args))
	for _, a := range args {
		c.prefetched[a.(string)] = nil
	}
	rows, err := c.tx.QueryContext(ctx, "SELECT id,CASE WHEN length(entry)<=8192 THEN entry END FROM files WHERE id IN ("+placeholders(len(args))+")", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var value []byte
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

func (c *cache) prefetchChunks(ctx context.Context, reads []smallRead) error {
	if c.small != nil {
		return nil
	}
	c.batchChunks = make(map[string]bool, len(reads))
	args := make([]any, 0, len(reads))
	for _, r := range reads {
		id := r.chunk
		if f := c.prefetched[r.key]; r.serial && f != nil && len(f.Chunks) == 1 {
			id = f.Chunks[0]
		}
		if id != "" {
			if _, ok := c.batchChunks[id]; !ok {
				c.batchChunks[id] = false
				args = append(args, id)
			}
		}
	}
	if len(args) == 0 {
		return nil
	}
	rows, err := c.tx.QueryContext(ctx, "SELECT DISTINCT id FROM chunks WHERE id IN ("+placeholders(len(args))+")", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		c.batchChunks[id] = true
	}
	return rows.Err()
}

func (c *cache) flushFiles(ctx context.Context) error {
	if len(c.fileWrites) == 0 {
		return nil
	}
	values := strings.TrimSuffix(strings.Repeat("(?,?,unixepoch()),", len(c.fileWrites)/2), ",")
	_, err := c.tx.ExecContext(ctx, "INSERT OR REPLACE INTO files(id,entry,saved) VALUES "+values, c.fileWrites...)
	return err
}

func (b *writer) readSmall(ctx context.Context, i sourceItem, r *smallRead) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	st := stamp(i.Info)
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
		r.chunk = b.v.ID("chunk", r.data)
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
	if b.readers == 0 || time.Now().After(b.nextBudget) {
		b.readers = readerLimit(cap(b.packResults), runtime.GOMAXPROCS(0), parallel.MemoryBudget())
		b.nextBudget = time.Now().Add(5 * time.Second)
	}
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
	c := b.cache
	defer func() { c.prefetched = nil; c.batchChunks = nil; c.fileWrites = nil }()
	reads := make([]smallRead, len(items))
	args := make([]any, len(items))
	for j, i := range items {
		id := b.v.ID("cache-path", []byte(b.opt.Host+"\x00"+filepath.Clean(i.Abs)))
		reads[j].key = id
		args[j] = id
	}
	if err := c.prefetchFiles(b.ctx, b.v, args); err != nil {
		return err
	}
	var miss []int
	for j, i := range items {
		cached, ok := c.prefetched[reads[j].key]
		// Authenticated hits must still pass getFile's stamp and chunk checks.
		st := stamp(i.Info)
		if !c.cold && (!ok || cached != nil && (st.Inode == 0 || cached.Stat == st)) {
			reads[j].serial = true
			continue
		}
		b.stats.CurrentPath = i.Entry.Path
		b.report(true)
		miss = append(miss, j)
	}
	if len(miss) > 0 {
		err := parallel.Each(b.ctx, b.readConcurrency(), len(miss), func(ctx context.Context, k int) (struct{}, error) {
			j := miss[k]
			reads[j].err = b.readSmall(ctx, items[j], &reads[j])
			return struct{}{}, nil
		}, func(int, struct{}) error { return nil })
		if err != nil {
			return err
		}
	}
	if err := c.prefetchChunks(b.ctx, reads); err != nil {
		return err
	}
	c.fileWrites = make([]any, 0, 2*len(miss))
	for j, i := range items {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		r := &reads[j]
		if r.serial {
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
			if err := c.saveFile(b.ctx, b.v, r.key, r.stamp, entry.Chunks); err != nil {
				return err
			}
		}
		b.stats.Files++
		if err := b.finishEntry(i, entry); err != nil {
			return err
		}
	}
	return c.flushFiles(b.ctx)
}
