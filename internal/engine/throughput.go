package engine

import (
	"errors"
	"io"
	"io/fs"
	"path/filepath"
)

// Batch small records only. A cache hit must still pass getFile authentication,
// source stamp comparison and chunk availability checks.
func (b *writer) prefetchFiles(dir string, entries []fs.DirEntry) error {
	args := make([]any, 0, len(entries))
	for _, e := range entries {
		args = append(args, b.v.ID("cache-path", []byte(b.opt.Host+"\x00"+filepath.Join(dir, e.Name()))))
	}
	rows, err := b.cache.tx.QueryContext(b.ctx, "SELECT id,entry FROM files WHERE length(entry)<=8192 AND id IN ("+placeholders(len(args))+")", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	b.cache.prefetched = make(map[string][]byte, len(args))
	for rows.Next() {
		var id string
		var value []byte
		if err := rows.Scan(&id, &value); err != nil {
			return err
		}
		b.cache.prefetched[id] = value
	}
	return rows.Err()
}

// The export thread never waits for a network operation. Keep only the cut
// lengths. The authenticated stage is still fully consumed and each ID is
// computed over the bytes actually read, never over a cached claim.
func PrepareSQL(r io.Reader) []int {
	split := newSplitter(r)
	var scratch []byte
	var cuts []int
	for {
		c, e := split.Next(scratch)
		if e == io.EOF {
			return cuts
		}
		if e != nil || len(cuts) >= 1<<22 {
			io.Copy(io.Discard, r)
			return nil
		}
		cuts = append(cuts, len(c.Data))
		scratch = c.Data[:0]
	}
}
func (b *writer) readPreparedSQL(r io.Reader, cuts []int) ([]string, int64, error) {
	ids := make([]string, 0, len(cuts))
	buf := make([]byte, maxChunk)
	var total int64
	for _, n := range cuts {
		if n < 1 || n > len(buf) {
			return nil, total, errors.New("invalid SQL boundary")
		}
		if _, err := io.ReadFull(r, buf[:n]); err != nil {
			return nil, total, err
		}
		id, err := b.chunk(buf[:n], false)
		if err != nil {
			return nil, total, err
		}
		ids = append(ids, id)
		total += int64(n)
	}
	if n, err := io.ReadFull(r, buf[:1]); n != 0 || err != io.EOF {
		return nil, total, errors.New("unexpected end of SQL stage")
	}
	return ids, total, nil
}

// Probe three regions. Skip Zstandard only for a nearly uniform byte
// distribution without repeated words, as in encrypted or compressed media.
func highEntropy(data []byte) bool {
	if len(data) < 64<<10 {
		return false
	}
	for _, offset := range []int{0, len(data) / 2, len(data) - 4096} {
		var counts [256]int
		var seen [1024]uint32
		repeats := 0
		for i, v := range data[offset : offset+4096] {
			counts[v]++
			if i%4 == 0 {
				w := data[offset+i : offset+i+4]
				x := uint32(w[0])<<24 | uint32(w[1])<<16 | uint32(w[2])<<8 | uint32(w[3])
				slot := (x * 2654435761) >> 22
				if seen[slot] == x {
					repeats++
				}
				seen[slot] = x
			}
		}
		score := 0
		for _, count := range counts {
			score += (count - 16) * (count - 16)
		}
		if score > 6400 || repeats > 3 {
			return false
		}
	}
	return true
}
