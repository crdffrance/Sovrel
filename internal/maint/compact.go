package maint

import (
	"context"
	"encoding/hex"
	"fmt"
	"hash/maphash"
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

// Dense restores already own every complete digest and size in immutable
// folder slices. Store integer coordinates instead of millions of GC
// pointers. A short tag can reject a probe, never confirm one. Only authenticated indexes set ordinalPlusOne.
// Missing hints, long probe chains and unrelated chunks use the normal map.
type denseBucket struct {
	directoryPlusOne uint32
	row, tag         uint16
	ordinalPlusOne   uint32
}

type compactIndex struct {
	dense    []denseBucket
	groups   [][]denseFile
	seed     maphash.Seed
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

func (x *compactIndex) bindDense(ctx context.Context, d *denseTree) error {
	// Limit temporary storage to the actual, decoded record count. No
	// allocations based on a claimed count from the manifest header.
	x.seed = maphash.MakeSeed()
	x.dense = make([]denseBucket, d.count+d.count/2)
	x.groups = make([][]denseFile, 0, len(d.order))
	for _, dir := range d.order {
		if err := ctx.Err(); err != nil {
			return err
		}
		rows := d.folders[dir].files
		if len(rows) > maxDenseFiles {
			return fmt.Errorf("invalid dense directory size")
		}
		x.groups = append(x.groups, rows)
		for i := range rows {
			slot := x.bucket(rows[i].id)
			if slot != nil && slot.directoryPlusOne == 0 {
				slot.directoryPlusOne = uint32(len(x.groups))
				slot.row = uint16(i)
				slot.tag = chunkTag(rows[i].id)
			}
		}
	}
	return nil
}

func chunkTag(key chunkID) uint16 { return uint16(key[0])<<8 | uint16(key[1]) }

func (x *compactIndex) fileAt(b *denseBucket) *denseFile {
	return &x.groups[b.directoryPlusOne-1][b.row]
}

func (x *compactIndex) bucket(key chunkID) *denseBucket {
	if len(x.dense) == 0 {
		return nil
	}
	i := int(maphash.Bytes(x.seed, key[:]) % uint64(len(x.dense)))
	for range 24 {
		s := &x.dense[i]
		if s.directoryPlusOne == 0 || s.tag == chunkTag(key) && x.fileAt(s).id == key {
			return s
		}
		i++
		if i == len(x.dense) {
			i = 0
		}
	}
	return nil
}

func (x *compactIndex) lookup(key chunkID) (packSlot, bool) {
	if b := x.bucket(key); b != nil && b.directoryPlusOne != 0 {
		if b.ordinalPlusOne == 0 {
			return packSlot{}, false
		}
		return packSlot{b.ordinalPlusOne - 1, x.fileAt(b).size}, true
	}
	slot, ok := x.slots[key]
	return slot, ok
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
		b := x.bucket(key)
		var old packSlot
		if b != nil && b.directoryPlusOne != 0 {
			if uint32(size) != x.fileAt(b).size {
				return fmt.Errorf("conflicting sizes for chunk %s", chunk)
			}
			old, ok = packSlot{b.ordinalPlusOne - 1, x.fileAt(b).size}, b.ordinalPlusOne != 0
			b.ordinalPlusOne = n + 1
		} else {
			old, ok = x.slots[key]
			if x.slots == nil {
				x.slots = make(map[chunkID]packSlot)
			}
			x.slots[key] = packSlot{n, uint32(size)}
		}
		if ok {
			if old.size != uint32(size) {
				return fmt.Errorf("conflicting sizes for chunk %s", chunk)
			}
			if x.copies == nil {
				x.copies = make(map[packCopy]struct{})
			}
			x.copies[packCopy{key, old.ordinal}] = struct{}{}
		}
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
		slot, ok := x.lookup(key)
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
	slot, ok := c.compact.lookup(key)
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
	slot, ok := c.compact.lookup(key)
	if !valid || !ok {
		return location{}, false
	}
	return location{c.compact.packs[slot.ordinal], int64(slot.size)}, true
}
func (c *catalog) at(id string) location { loc, _ := c.find(id); return loc }
