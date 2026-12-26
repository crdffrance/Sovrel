package engine

import (
	"os"
	"time"
)

// A file can grow while the writer is waiting for its first remote pack.
// Check from the single consumer, including after waits. The final checkRead
// remains mandatory. Read-ahead never owns the guard or the pending map.
type liveRead struct {
	item     sourceItem
	file     *os.File
	original fileStamp
	next     int64
	until    time.Time
	staged   []string
}

func (b *writer) checkLiveRead(force bool) error {
	g := b.live
	if g == nil {
		return nil
	}
	n := b.stats.ReadBytes
	if !force && n < g.next && time.Now().Before(g.until) {
		return nil
	}
	if err := b.ctx.Err(); err != nil {
		return err
	}
	if err := checkIdentity(g.item, g.file, g.original); err != nil {
		return err
	}
	g.next = n + targetPack
	g.until = time.Now().Add(time.Second)
	return nil
}

// Discard only unique chunks first introduced by the rejected attempt
// and still owned by this writer. A previous file can depend on any of
// the other chunks. Already submitted packs complete and verify normally.
func (b *writer) rejectLiveRead() {
	for _, id := range b.live.staged {
		data, ok := b.pending[id]
		if !ok {
			continue
		}
		delete(b.pending, id)
		b.pendingBytes -= len(data)
		b.stats.PendingPackBytes -= int64(len(data))
		b.stats.NewBytes -= int64(len(data))
		b.stats.WithheldBytes += int64(len(data))
	}
}
