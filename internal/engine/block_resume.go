package engine

import (
	"errors"
	"io"
	"os"
)

// Store only authenticated chunk-boundary prefixes. Different keys prevent
// a full-file lookup (including an older reader) from accepting a prefix.
// We never drain the pipeline just to establish a restart point.
const prefixInterval = 128 << 20

type filePrefix struct {
	key                 string
	stamp               fileStamp
	chunks              []string
	offset              int64
	verified, candidate int
	boundary            int64
	next                int64
}

func (b *writer) beginPrefix(f *os.File, id string, st fileStamp) error {
	p := &filePrefix{key: b.v.ID("cache-file-prefix/v1", []byte(id)), stamp: st, next: prefixInterval}
	hint, err := b.cache.getFile(b.ctx, b.v, p.key, st)
	if err != nil {
		return err
	}
	b.prefix = p
	if hint == nil {
		return nil
	}
	if hint.Offset <= 0 || hint.Offset >= st.Size || len(hint.Chunks) == 0 || hint.Offset/int64(len(hint.Chunks)) < minChunk || hint.Offset > int64(len(hint.Chunks))*maxChunk {
		return errors.New("invalid cached file boundary")
	}
	if _, err = f.Seek(hint.Offset, io.SeekStart); err != nil {
		return err
	}
	p.chunks, p.offset, p.verified, p.next = hint.Chunks, hint.Offset, len(hint.Chunks), hint.Offset+prefixInterval
	if b.changes != nil {
		b.changes.sampled, b.changes.random = true, hint.HighEntropy
	}
	b.stats.ProcessedBytes += p.offset
	b.stats.ReusedBytes += p.offset
	b.debugf("Resumed %d verified chunks (%d bytes)", p.verified, p.offset)
	return nil
}

func (b *writer) checkpointPrefix(ids []string, n int64) error {
	p := b.prefix
	if p == nil || n < p.next || n >= p.stamp.Size {
		return nil
	}
	// The candidate is a previously seen boundary. Probe only its new
	// suffix and never trust IDs still pending authenticated readback.
	if p.candidate == 0 {
		p.candidate, p.boundary = len(ids), n
	}
	for p.verified < p.candidate {
		key := ids[p.verified]
		if _, ok := b.queued[key]; ok {
			p.next = n + targetPack
			return nil
		}
		if _, ok := b.pending[key]; ok {
			// Sparse or highly repetitive files may otherwise never fill a pack.
			if n-p.boundary >= targetPack {
				if err := b.flush(); err != nil {
					return err
				}
			}
			p.next = n + targetPack
			return nil
		}
		p.verified++
	}
	if err := b.checkLiveRead(true); err != nil {
		return err
	}
	hint := cachedFile{Stat: p.stamp, Chunks: ids[:p.candidate], Offset: p.boundary, HighEntropy: b.changes != nil && b.changes.random}
	if err := b.cache.saveFile(b.ctx, b.v, p.key, hint); err != nil {
		return err
	}
	if err := b.cache.checkpoint(b.ctx); err != nil {
		return err
	}
	p.next, p.candidate = n+prefixInterval, 0
	return nil
}
