package engine

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
)

// Only placement hints, never file contents, membership or restore decisions.
// Leave room for insertions and resynchronize at the preceding run's page ends.
// Keep the original v2 limit and format, including on an absent or stale hint.
const layoutLimit = 65536

type pageLayout struct {
	Ends  [][16]byte
	Pages []string
	Packs []string
}
type pagePlacement struct {
	key      string
	digest   [32]byte
	priorIDs map[string]bool
	previous map[[16]byte]bool
	next     pageLayout
	used     map[string]bool
}

func (b *writer) initPlacement(job string) {
	key := b.v.ID("page-placement-v1", []byte(b.opt.Host+"\x00"+job))
	p := &pagePlacement{key: key, used: map[string]bool{}}
	b.layout = p
	var cipher []byte
	if b.cache.tx.QueryRowContext(b.ctx, "SELECT data FROM page_placement WHERE id=? AND length(data)<=?", key, 14<<20).Scan(&cipher) != nil {
		return
	}
	data, err := b.v.Open("page-placement-v1/"+key, cipher)
	var old pageLayout
	if err != nil || json.Unmarshal(data, &old) != nil || len(old.Ends) > layoutLimit || len(old.Packs) > layoutLimit || len(old.Pages) > layoutLimit {
		return
	}
	p.digest = sha256.Sum256(data)
	p.priorIDs = make(map[string]bool, len(old.Pages))
	for _, id := range old.Pages {
		p.priorIDs[id] = true
	}
	p.previous = make(map[[16]byte]bool, len(old.Ends))
	for _, h := range old.Ends {
		p.previous[h] = true
	}
	b.packNumbers = make(map[string]uint32, len(old.Packs))
	for _, pack := range old.Packs {
		if !b.cache.livePacks[pack] {
			continue
		}
		if _, ok := b.packNumbers[pack]; ok {
			continue
		}
		b.packNumbers[pack] = uint32(len(b.snap.Packs))
		b.snap.Packs = append(b.snap.Packs, pack)
	}
}

func (b *writer) endPage(path string) bool {
	n := len(b.snap.Entries)
	cut := n >= entriesPerPage || b.pageBytes >= targetPageBytes
	p := b.layout
	if p == nil || len(p.next.Ends) >= layoutLimit {
		return cut
	}
	// No hashing on short pages. An anchor can only adjust the cut within
	// the last quarter, so even pathological paths cannot create tiny pages.
	if !cut && n < entriesPerPage*3/4 {
		return false
	}
	id := sha256.Sum256([]byte(path))
	end := [16]byte(id[:16])
	if cut || p.previous[end] || (len(p.previous) == 0 && n >= entriesPerPage-smallBatchSize) {
		p.next.Ends = append(p.next.Ends, end)
		return true
	}
	return false
}

func (b *writer) finishPlacement() {
	p := b.layout
	if p == nil {
		return
	}
	// Unreferenced interior slots remain valid live hints for this snapshot
	// only. Reclaim them on the next run. Never reserve a stale or absent pack.
	for len(b.snap.Packs) > 0 && !p.used[b.snap.Packs[len(b.snap.Packs)-1]] {
		b.snap.Packs = b.snap.Packs[:len(b.snap.Packs)-1]
	}
	if len(b.snap.Pages) <= layoutLimit {
		p.next.Pages = b.snap.Pages
	}
	if len(b.snap.Packs) <= layoutLimit {
		p.next.Packs = slices.DeleteFunc(slices.Clone(b.snap.Packs), func(id string) bool { return !p.used[id] })
	}
}

func (b *writer) savePlacement() error {
	p := b.layout
	if p == nil || len(p.next.Ends) == 0 {
		return nil
	}
	data, err := json.Marshal(p.next)
	if err != nil {
		return err
	}
	if sha256.Sum256(data) == p.digest {
		return nil
	}
	cipher, err := b.v.Seal("page-placement-v1/"+p.key, data)
	if err != nil {
		return err
	}
	_, err = b.cache.db.ExecContext(b.ctx, "INSERT OR REPLACE INTO page_placement(id,data) VALUES(?,?)", p.key, cipher)
	return err
}
