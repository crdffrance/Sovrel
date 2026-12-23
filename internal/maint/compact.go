package maint

import "fmt"

// Compact the authenticated index once. Keep the entire binary chunk ID,
// its size and its pack ordinal. A pack may contain a second copy after
// compaction, so membership, not just the preferred location, matters.
type chunkID [32]byte
type packSlot struct{ ordinal, size uint32 }
type packCopy struct {
	key     chunkID
	ordinal uint32
}
type compactIndex struct {
	slots    map[chunkID]packSlot
	copies   map[packCopy]struct{}
	ordinals map[string]uint32
	counts   []int
	packs    []string
}

// Decode the full ID in one pass. Only canonical lowercase hex is valid.
var chunkDigits = func() (digits [256]byte) {
	for i := range digits {
		digits[i] = 0xff
	}
	for i, b := range []byte("0123456789abcdef") {
		digits[b] = byte(i)
	}
	return
}()

func decodeChunk(id string) (key chunkID, ok bool) {
	if len(id) != 2*len(key) {
		return key, false
	}
	var invalid byte
	for i := range key {
		hi, lo := chunkDigits[id[i*2]], chunkDigits[id[i*2+1]]
		invalid |= hi | lo
		key[i] = hi<<4 | lo
	}
	return key, invalid < 16
}

func (x *compactIndex) add(id string, m map[string]int64) error {
	n := uint32(len(x.packs))
	x.packs = append(x.packs, id)
	x.ordinals[id] = n
	x.counts = append(x.counts, len(m))
	for chunk, size := range m {
		key, ok := decodeChunk(chunk)
		if !ok || size <= 0 || size > 1<<32-1 {
			return fmt.Errorf("invalid index entry for pack %s", id)
		}
		if old, ok := x.slots[key]; ok {
			if old.size != uint32(size) {
				return fmt.Errorf("conflicting sizes for chunk %s", chunk)
			}
			if x.copies == nil {
				x.copies = make(map[packCopy]struct{})
			}
			x.copies[packCopy{key, old.ordinal}] = struct{}{}
		}
		x.slots[key] = packSlot{n, uint32(size)}
	}
	return nil
}
func (x *compactIndex) check(id string, data map[string][]byte) error {
	n, indexed := x.ordinals[id]
	if !indexed {
		return nil
	}
	if len(data) != x.counts[n] {
		return fmt.Errorf("pack/index count mismatch for %s", id)
	}
	for chunk, body := range data {
		key, valid := decodeChunk(chunk)
		slot, ok := x.slots[key]
		if slot.ordinal != n {
			_, ok = x.copies[packCopy{key, n}]
		}
		if !valid || !ok || len(body) != int(slot.size) {
			return fmt.Errorf("pack/index size mismatch for %s/%s", id, chunk)
		}
	}
	return nil
}
func (c *catalog) find(id string) (location, bool) {
	if c.compact == nil {
		loc, ok := c.chunks[id]
		return loc, ok
	}
	key, valid := decodeChunk(id)
	slot, ok := c.compact.slots[key]
	if !valid || !ok {
		return location{}, false
	}
	return location{c.compact.packs[slot.ordinal], int64(slot.size)}, true
}
func (c *catalog) at(id string) location { loc, _ := c.find(id); return loc }
