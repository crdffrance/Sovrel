package engine

import "io"

// The producer owns the splitter. Only the consumer may touch SQLite,
// change detection, or snapshot state. Two batches bound read-ahead to
// eight chunks (at most 16 MiB), even during a prolonged network stall.
func (b *writer) readLarge(r io.Reader) ([]string, int64, error) {
	type batch struct {
		blocks   [4]smallRead
		n, limit int
	}
	free := make(chan *batch, 2)
	for range cap(free) {
		free <- &batch{limit: 4}
	}
	ready := make(chan *batch)
	stop, done := make(chan struct{}), make(chan struct{})
	var readErr error
	go func() {
		defer close(done)
		defer close(ready)
		splitter := newSplitter(r)
		for {
			var next *batch
			select {
			case <-stop:
				return
			case next = <-free:
			}
			next.n = 0
			for i := range next.limit {
				select {
				case <-stop:
					return
				default:
				}
				block := &next.blocks[i]
				c, err := splitter.Next(block.data[:0])
				if err != nil {
					readErr = err
					break
				}
				block.data = c.Data
				block.chunk = b.v.ID("chunk", c.Data)
				next.n++
			}
			if next.n > 0 {
				select {
				case <-stop:
					return
				case ready <- next:
				}
			}
			if readErr != nil {
				return
			}
		}
	}()
	defer func() { close(stop); <-done }()
	var ids []string
	var total int64
	if b.prefix != nil {
		ids, total = b.prefix.chunks, b.prefix.offset
	}
	locations := make(map[string]string, 4)
	for next := range ready {
		blocks := next.blocks[:next.n]
		// A deferred import can invalidate negative lookups. Stay on
		// the ordinary path until its authenticated catch-up is complete.
		if len(blocks) > 1 && !b.deferringIndexes() && b.cache.small == nil {
			clear(locations)
			b.cache.batchChunks = locations
			if err := b.cache.prefetchChunks(b.ctx, blocks); err != nil {
				b.cache.batchChunks = nil
				return nil, total, err
			}
		}
		for _, block := range blocks {
			id, err := b.acceptChunk(block.data, false, block.chunk)
			if err != nil {
				b.cache.batchChunks = nil
				return nil, total, err
			}
			ids = append(ids, id)
			total += int64(len(block.data))
		}
		b.cache.batchChunks = nil
		if err := b.checkpointPrefix(ids, total); err != nil {
			return nil, total, err
		}
		next.limit = 4
		if b.readConcurrency() == 1 {
			next.limit = 1
			clear(next.blocks[1:])
		}
		free <- next
	}
	if readErr == io.EOF {
		readErr = nil
	}
	return ids, total, readErr
}
