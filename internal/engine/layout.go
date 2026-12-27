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
const contentHintLimit = 16384

type pageLayout struct {
	// A local hint only. Old versions ignore this field. If every large
	// automatic page already uses the short window, skip legacy compression.
	// Exact content IDs are local lookup hints for automatic pages.
	// Older readers ignore them and continue to match by encoded ID.
	Contents    []string `json:",omitempty"`
	WideWindow  bool     `json:",omitempty"`
	ShortWindow bool     `json:",omitempty"`
	Ends        [][16]byte
	Directories [][16]byte `json:",omitempty"`
	Pages       []string
	Packs       []string
}
type pagePlacement struct {
	wide          bool
	tryLegacy     bool
	spilled       bool
	key           string
	digest        [32]byte
	priorIDs      map[string]bool
	priorContents map[string]string
	previous      map[[16]byte]bool
	directories   map[[16]byte]bool
	next          pageLayout
	used          map[string]bool
}

func (b *writer) initPlacement(job string) {
	key := b.v.ID("page-placement-v1", []byte(b.opt.Host+"\x00"+job))
	p := &pagePlacement{key: key, used: map[string]bool{}}
	b.layout = p
	p.next.ShortWindow = b.opt.Compression == "auto"
	// Prefer 32 KiB for new placements. Only reopen the wide encoder
	// when matching a pre-existing R7 placement.
	p.wide = false
	var cipher []byte
	if b.cache.tx.QueryRowContext(b.ctx, "SELECT data FROM page_placement WHERE id=? AND length(data)<=?", key, 14<<20).Scan(&cipher) != nil {
		return
	}
	data, err := b.v.Open("page-placement-v1/"+key, cipher)
	var old pageLayout
	if err != nil || json.Unmarshal(data, &old) != nil || len(old.Directories) > layoutLimit || len(old.Ends) > layoutLimit || len(old.Packs) > layoutLimit || len(old.Pages) > layoutLimit || len(old.Contents) > contentHintLimit {
		return
	}
	// Keep the same encoder when reopening a live placement cache.
	// Switching windows here would re-upload every unchanged page.
	p.tryLegacy = !old.ShortWindow
	p.wide = p.next.ShortWindow && old.WideWindow
	p.next.WideWindow = p.wide
	p.digest = sha256.Sum256(data)
	p.priorIDs = make(map[string]bool, len(old.Pages))
	for _, id := range old.Pages {
		p.priorIDs[id] = true
	}
	if p.next.ShortWindow && old.ShortWindow && len(old.Contents) == len(old.Pages) {
		p.priorContents = make(map[string]string, len(old.Pages))
		for i, k := range old.Contents {
			if validID(k) && validID(old.Pages[i]) {
				p.priorContents[k] = old.Pages[i]
			}
		}
	}
	p.directories = make(map[[16]byte]bool, len(old.Directories))
	for _, h := range old.Directories {
		p.directories[h] = true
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

// A directory start survives deletion of the last file in its preceding
// sibling. Keep the end anchor too, so older writers can reuse the cut.
// Only pick new boundaries on a cold layout and never create small pages.
func (b *writer) beforeDirectory(name string) bool {
	p, n := b.layout, len(b.snap.Entries)
	if p == nil || len(p.next.Ends) >= layoutLimit || len(p.next.Directories) >= layoutLimit {
		return false
	}
	if n == 0 && len(p.directories) > 0 && len(p.next.Ends) > 0 {
		h := sha256.Sum256([]byte(name))
		start := [16]byte(h[:16])
		if p.directories[start] {
			p.next.Directories = append(p.next.Directories, start)
		}
		return false
	}
	// A burst of insertions can overflow the page immediately before
	// a known boundary. Permit one shorter recovery page, never tiny
	// fragments. The next unchanged directory can then reuse its bytes.
	if n < entriesPerPage*3/4 && (!p.spilled || n < entriesPerPage/8) {
		return false
	}
	h := sha256.Sum256([]byte(name))
	start := [16]byte(h[:16])
	if !p.directories[start] && (len(p.previous) != 0 || n < entriesPerPage*7/8) {
		return false
	}
	p.spilled = false
	tail := sha256.Sum256([]byte(b.snap.Entries[n-1].Path))
	p.next.Ends = append(p.next.Ends, [16]byte(tail[:16]))
	p.next.Directories = append(p.next.Directories, start)
	return true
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
		// Also keep the recovery cut stable on the following pass,
		// when this hard limit is itself a known end.
		p.spilled = cut && len(p.previous) > 0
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
	if len(b.snap.Pages) != len(p.next.Contents) || !p.next.ShortWindow {
		p.next.Contents = nil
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
	if len(data) > (14<<20)-256 && len(p.next.Contents) > 0 {
		p.next.Contents = nil
		data, err = json.Marshal(p.next)
		if err != nil {
			return err
		}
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
