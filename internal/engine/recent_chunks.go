package engine

import "encoding/binary"

// A verified pack is frequently needed again immediately, when the current
// or waiting manifest page is indexed. Keep two windows of these references
// on the writer. An eviction only costs a normal SQLite lookup. Independent
// restores still resolve references against authenticated repository indexes.
type recentChunks struct {
	active, previous map[string]string
}

func (r *recentChunks) remember(pack string, chunks map[string]int64) {
	for id := range chunks {
		if len(r.active) == entriesPerPage {
			r.previous, r.active = r.active, r.previous
			clear(r.active)
		}
		if r.active == nil {
			r.active = make(map[string]string, len(chunks))
		}
		r.active[id] = pack
	}
}

func (r *recentChunks) find(id string) string {
	if pack := r.active[id]; pack != "" {
		return pack
	}
	return r.previous[id]
}

// When a new repository grows beyond the exact in-memory chunk set, use
// a negative-only Bloom filter instead of probing SQLite for every new
// chunk. Only a complete set may seed it. Never construct one by reading
// the whole database. A possible hit always goes to the ordinary lookup.
type chunkFilter struct {
	words       []uint64
	count       int
	partitioned bool
}

// Use at most 16 MiB and less than one quarter of the exact set budget.
// The input is an existing domain-separated, uniformly distributed ID.
func (f *chunkFilter) part(id [32]byte) []uint64 {
	if !f.partitioned {
		return f.words
	}
	n := len(f.words) / filterShards
	start := n * int(id[0])
	return f.words[start : start+n]
}
func (f *chunkFilter) add(id [32]byte) {
	words := f.part(id)
	for i := 4; i < 16; i += 4 {
		v := binary.LittleEndian.Uint32(id[i:])
		words[int(v>>6)%len(words)] |= uint64(1) << (v & 63)
	}
	f.count++
}

func (f *chunkFilter) absent(id string) bool {
	if len(f.words) == 0 {
		return false
	}
	key, ok := compactID(id)
	if !ok {
		return false
	}
	words := f.part(key)
	for i := 4; i < 16; i += 4 {
		v := binary.LittleEndian.Uint32(key[i:])
		if words[int(v>>6)%len(words)]&(uint64(1)<<(v&63)) == 0 {
			return true
		}
	}
	return false
}

func (c *cache) updateMembership(chunks map[string]int64) {
	if c.small != nil && len(c.small)+len(chunks) > c.residentLimit {
		if c.residentLimit >= 4096 {
			c.filter = chunkFilter{partitioned: true, words: make([]uint64, 2*c.residentLimit/filterShards*filterShards)}
			for key := range c.small {
				c.filter.add(key)
			}
		}
		c.small = nil
	}
	if len(c.filter.words) > 2*c.residentLimit || c.filter.count > 32*len(c.filter.words) {
		// Memory pressure or too many false positives. Forget the entire
		// filter rather than discarding any of its contributions.
		c.filter = chunkFilter{}
	}
	if c.small == nil && len(c.filter.words) == 0 {
		return
	}
	for id := range chunks {
		key, ok := compactID(id)
		if !ok {
			c.filter = chunkFilter{}
			c.small = nil
			return
		}
		if c.small != nil {
			c.small[key] = struct{}{}
		} else {
			c.filter.add(key)
		}
	}
}
