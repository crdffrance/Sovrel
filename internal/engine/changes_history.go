package engine

import (
	"bytes"
	"encoding/binary"
	"hash/maphash"
	"math"
)

// Large baselines already arrive in authenticated pages. Index those exact
// rows instead of growing a second map containing all path/content pairs.
// Once an extension has been counted its field can store a link in memory.
// Each link is a one-based row number, with zero terminating a bucket. This
// representation is private to the scan and never written to the cache.
const changePageRows = changePageSize / changeRowBytes

type changeHistory struct {
	seed   maphash.Seed
	heads  []byte
	pages  []historyPage
	live   int
	spare  []byte
	sparse int // one-based page number eligible for compaction
}

type historyPage struct {
	data []byte
	live int
}

// Called only after authenticating the header, checking the exact part count
// and validating the first page. Keep ordinary Go maps for short baselines
// and when a compact offset cannot represent all rows or fit in memory.
func (x *changeIndex) prepareHistory(rows uint64) {
	if rows <= 2*changePageRows {
		x.previous = make(map[uint64]uint64, int(rows))
		return
	}
	if rows > math.MaxUint32 || rows > math.MaxInt/4 {
		return
	}
	x.history = &changeHistory{
		seed:  maphash.MakeSeed(),
		heads: make([]byte, int(rows)*4),
		pages: make([]historyPage, 0, (int(rows)-1)/changePageRows+1),
	}
}

// Return the link pointing to this path or the empty link at the end of
// the chain. Append in scan order so unchanged walks consume bucket heads.
// Always compare the entire original path digest, never just the bucket.
func (h *changeHistory) find(name uint64) (link, row []byte) {
	slot := maphash.Comparable(h.seed, name) % uint64(len(h.heads)/4)
	link = h.heads[slot*4 : slot*4+4]
	for {
		n := binary.LittleEndian.Uint32(link)
		if n == 0 {
			return link, nil
		}
		i := n - 1
		start := (i % changePageRows) * changeRowBytes
		row = h.pages[i/changePageRows].data[start : start+changeRowBytes]
		if binary.LittleEndian.Uint64(row) == name {
			return link, row
		}
		link = row[16:20]
	}
}

// The caller transfers ownership of one decoded and patched page.
func (x *changeIndex) indexHistoryPage(data []byte) {
	h := x.history
	id := uint32(len(h.pages) * changePageRows)
	h.pages = append(h.pages, historyPage{data: data})
	p := &h.pages[len(h.pages)-1]
	for len(data) >= changeRowBytes {
		id++
		x.extensions[binary.LittleEndian.Uint64(data[16:])]--
		link, row := h.find(binary.LittleEndian.Uint64(data))
		if row != nil {
			// Match the old map semantics for repeated path digests.
			copy(row[8:16], data[8:16])
			data[20] = 0
		} else {
			binary.LittleEndian.PutUint32(link, id)
			binary.LittleEndian.PutUint32(data[16:], 0)
			data[20] = 1 // live, including an all-zero path digest
			p.live++
		}
		data = data[changeRowBytes:]
	}
	h.live += p.live
	if p.live == 0 {
		p.data = nil
	}
}

func (x *changeIndex) previousFile(name uint64, consume bool) (uint64, bool) {
	h := x.history
	if h == nil {
		content, ok := x.previous[name]
		if consume && ok {
			delete(x.previous, name)
		}
		return content, ok
	}
	if h.live == 0 {
		return 0, false
	}
	link, row := h.find(name)
	if row == nil {
		return 0, false
	}
	content := binary.LittleEndian.Uint64(row[8:])
	if consume {
		page := (binary.LittleEndian.Uint32(link) - 1) / changePageRows
		copy(link, row[16:20])
		row[20] = 0
		h.live--
		p := &h.pages[page]
		p.live--
		if p.live == changePageRows/16 {
			h.sparse = int(page) + 1
		}
		if p.live == 0 {
			// No bucket references this page any longer. Reuse at most one
			// complete buffer, and let the others go on out-of-order scans.
			if len(p.data) == changePageSize {
				h.spare = p.data[:0]
			}
			p.data = nil
		}
		if h.live == 0 {
			h.heads = nil
		}
	}
	return content, true
}

func (x *changeIndex) missingFiles() int {
	if x.history != nil {
		return x.history.live
	}
	return len(x.previous)
}

// A handful of deletions per directory can keep every 6 MiB page alive.
// Before allocating another output page, pack a nearly empty page's live
// records at the front. Each move fills a previously vacant row. The next
// lookup can therefore still follow the chain, including links on this page.
// Rebuild at most one page per output page, only if no full buffer is free.
func (h *changeHistory) nextRows() []byte {
	if h == nil || h.spare == nil && h.sparse == 0 {
		return make([]byte, 0, changePageSize)
	}
	if h.spare != nil {
		data := h.spare
		h.spare = nil
		return data
	}
	index := h.sparse - 1
	h.sparse = 0
	p := &h.pages[index]
	if p.live == 0 || len(p.data) != changePageSize {
		return make([]byte, 0, changePageSize)
	}
	data := p.data
	n := 0
	for pos := 0; pos < len(data); pos += changeRowBytes {
		if data[pos+20] == 0 {
			continue
		}
		if n != pos {
			link, _ := h.find(binary.LittleEndian.Uint64(data[pos:]))
			copy(data[n:n+changeRowBytes], data[pos:pos+changeRowBytes])
			id := index*changePageRows + n/changeRowBytes + 1
			binary.LittleEndian.PutUint32(link, uint32(id))
		}
		n += changeRowBytes
	}
	p.data = bytes.Clone(data[:n])
	return data[:0]
}
