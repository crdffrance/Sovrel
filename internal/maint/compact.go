package maint

import (
	"encoding/hex"
	"fmt"
)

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

// A nonzero high byte denotes an invalid pair. Index with both original
// bytes so malformed bytes can never alias a lowercase hex pair.
var chunkPairs = func() (pairs [1 << 16]uint16) {
	for i := range pairs {
		pairs[i] = 1 << 8
	}
	const alphabet = "0123456789abcdef"
	for i := range 256 {
		pairs[uint16(alphabet[i>>4])<<8|uint16(alphabet[i&15])] = uint16(i)
	}
	return
}()

func decodeChunk(id string) (key chunkID, ok bool) {
	if len(id) != 2*len(key) {
		return key, false
	}
	var digits uint16
	for i := range key {
		pair := chunkPairs[uint16(id[i*2])<<8|uint16(id[i*2+1])]
		digits |= pair
		key[i] = byte(pair)
	}
	return key, digits < 256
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
func (c *catalog) findKey(key chunkID) (location, bool) {
	if c.compact == nil {
		loc, ok := c.chunks[hex.EncodeToString(key[:])]
		return loc, ok
	}
	slot, ok := c.compact.slots[key]
	if !ok {
		return location{}, false
	}
	return location{c.compact.packs[slot.ordinal], int64(slot.size)}, true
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
