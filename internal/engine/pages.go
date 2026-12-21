package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"math"
	"time"
	"unicode/utf8"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

const entriesPerPage = 8192
const targetPageBytes = 8 << 20

// Only pack numbers repeat per chunk. Compaction may move chunks, so restore
// always authenticates the actual indexes and falls back on a stale hint.
func (b *writer) indexPage(entries []model.Entry, hints map[string]string) error {
	var chunks []string
	var count int
	for _, e := range entries {
		count += len(e.Chunks)
		for _, id := range e.Chunks {
			if hints[id] != "" {
				continue
			}
			if pack := b.cache.recent.find(id); pack != "" && b.cache.livePacks[pack] {
				if hints == nil {
					hints = make(map[string]string)
				}
				hints[id] = pack
			} else {
				chunks = append(chunks, id)
			}
		}
	}
	if hints == nil {
		if len(chunks) == 0 {
			return nil
		}
		hints = make(map[string]string)
	}
	if _, err := chunkPacks(b.ctx, b.cache.tx, chunks, hints); err != nil {
		return err
	}
	if b.packNumbers == nil {
		b.packNumbers = make(map[string]uint32)
	}
	// Pack references have the page's lifetime. Give each entry a disjoint
	// slice with no spare capacity so appends cannot affect another file.
	refs := make([]uint32, count)
	for i := range entries {
		e := &entries[i]
		if n := len(e.Chunks); n != 0 {
			e.PackRefs, refs = refs[:n:n], refs[n:]
		}
		for j, id := range e.Chunks {
			pack := hints[id]
			n, ok := b.packNumbers[pack]
			if !ok {
				n = uint32(len(b.snap.Packs))
				b.packNumbers[pack] = n
				b.snap.Packs = append(b.snap.Packs, pack)
			}
			e.PackRefs[j] = n
		}
	}
	return b.cache.flushHints(b.ctx, hints)
}

// Packs and pages share the same bounded worker pool. Only the writer
// assigns pack numbers, updates counters and appends page IDs in source order.
type repositoryTask struct {
	chunks   map[string][]byte
	page     []model.Entry
	pageDone chan pageResult
}
type pageResult struct {
	id       string
	up, down int
	err      error
}

func (b *writer) publishPage(ctx context.Context, entries []model.Entry) pageResult {
	data, err := json.Marshal(entries)
	if err != nil {
		return pageResult{err: err}
	}
	encoded, _, err := frame(data, b.opt.Compression)
	if err != nil {
		return pageResult{err: err}
	}
	id := b.v.ID("manifest-page", encoded)
	key := "pages/" + id
	// The preceding page was already present. A positive hit still requires
	// authenticated, byte-for-byte remote readback of *this* manifest page.
	// Only cooperating unmirrored stores can take this path.
	backend := b.s
	if timed, ok := backend.(*uploadTiming); ok {
		backend = timed.Store
	}
	if hint, ok := backend.(interface{ PreferPageRead() bool }); ok && hint.PreferPageRead() {
		existing, n, e := checkedRead(ctx, b.s, b.v, key)
		if e == nil {
			if !bytes.Equal(existing, encoded) {
				return pageResult{id: id, down: n, err: fmt.Errorf("stored contents differ for %s", key)}
			}
			return pageResult{id: id, down: n}
		}
		if !errors.Is(e, store.ErrNotFound) {
			return pageResult{id: id, down: n, err: e}
		}
	}
	up, down, err := putChecked(ctx, b.s, b.v, key, encoded)
	return pageResult{id, up, down, err}
}

func (b *writer) registerPage(r pageResult) error {
	b.stats.MetadataBytes += int64(r.up)
	b.stats.VerifiedBytes += int64(r.down)
	if r.err != nil {
		return fmt.Errorf("publish manifest page: %w", r.err)
	}
	b.snap.Pages = append(b.snap.Pages, r.id)
	return nil
}
func (b *writer) collectPage() error {
	select {
	case result := <-b.pageResults[0]:
		b.pageResults = b.pageResults[1:]
		return b.registerPage(result)
	case <-b.ctx.Done():
		return b.ctx.Err()
	}
}

// Keep one page waiting for its packs. Scan the next page while those
// uploads finish. Later packs need not complete to index the earlier page.
func (b *writer) queuePage() error {
	entries := b.waitingPage
	if len(entries) == 0 {
		return nil
	}
	for _, entry := range entries {
		for _, id := range entry.Chunks {
			for {
				if _, pending := b.queued[id]; !pending {
					break
				}
				if err := b.collectPack(); err != nil {
					return err
				}
			}
		}
	}
	if err := b.indexPage(entries, b.waitingHints); err != nil {
		return err
	}
	b.waitingPage = nil
	b.waitingHints = nil
	if cap(b.packResults) <= 1 {
		return b.registerPage(b.publishPage(b.ctx, entries))
	}
	if len(b.pageResults) >= 2 {
		if err := b.collectPage(); err != nil {
			return err
		}
	}
	result := make(chan pageResult, 1)
	select {
	case b.packTasks <- repositoryTask{page: entries, pageDone: result}:
		b.pageResults = append(b.pageResults, result)
		return nil
	case <-b.ctx.Done():
		return b.ctx.Err()
	}
}
func (b *writer) writePage() error {
	if err := b.queuePage(); err != nil {
		return err
	}
	if err := b.flush(); err != nil {
		return err
	}
	b.snap.Version = 2
	b.waitingPage = b.snap.Entries
	b.waitingHints, b.pageHints = b.pageHints, nil
	b.snap.Entries = nil
	b.pageBytes = 0
	if cap(b.packResults) <= 1 {
		return b.queuePage()
	}
	return nil
}
func (b *writer) finishPages() error {
	if err := b.queuePage(); err != nil {
		return err
	}
	for len(b.pageResults) > 0 {
		if err := b.collectPage(); err != nil {
			return err
		}
	}
	return b.ctx.Err()
}

func loadPages(ctx context.Context, s store.Store, v *vault.Vault, snap *model.Snapshot) error {
	return visitPages(ctx, s, v, snap.Pages, func(entries []model.Entry) error {
		snap.Entries = append(snap.Entries, entries...)
		return nil
	})
}

// VisitSnapshotEntries exposes only authenticated entries from a committed
// snapshot. Search and tree views can discard chunk lists one page at a time.
// It is not a substitute for full verification when a caller stops early.
func VisitSnapshotEntries(ctx context.Context, s store.Store, v *vault.Vault, id string, visit func([]model.Entry) error) error {
	return visitScoped(ctx, s, v, id, "", "", visit)
}

// VisitSourceEntries checks the authenticated manifest before exposing any
// metadata to a reader that is limited to one host and one configured job.
func VisitSourceEntries(ctx context.Context, s store.Store, v *vault.Vault, id, host, job string, visit func([]model.Entry) error) error {
	if host == "" || job == "" {
		return errors.New("source required")
	}
	return visitScoped(ctx, s, v, id, host, job, visit)
}
func visitScoped(ctx context.Context, s store.Store, v *vault.Vault, id, host, job string, visit func([]model.Entry) error) error {
	snap, err := readSnapshot(ctx, s, v, id, false)
	if err != nil {
		return err
	}
	if job != "" && (snap.Host != host || snap.Job != job) {
		return errors.New("snapshot outside source")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if snap.Version == 1 {
		return visit(snap.Entries)
	}
	return visitPages(ctx, s, v, snap.Pages, visit)
}

// VisitRestoreEntries reads committed pages in manifest order without creating a
// second contiguous array of all entries. No destination may be modified until
// the entire namespace and the selected contents have been validated.
func VisitRestoreEntries(ctx context.Context, s store.Store, v *vault.Vault, id string, workers int, visit func([]model.Entry) error) (model.Snapshot, error) {
	return visitRestorePages(ctx, s, v, id, workers, nil, visit)
}

// RevisitRestorePages looks up hard-link targets after the full namespace has
// been checked. The caller supplies only page numbers, never object keys.
func RevisitRestorePages(ctx context.Context, s store.Store, v *vault.Vault, id string, workers int, wanted map[int]bool, visit func([]model.Entry) error) error {
	if len(wanted) == 0 {
		return errors.New("missing manifest page numbers")
	}
	_, err := visitRestorePages(ctx, s, v, id, workers, wanted, visit)
	return err
}

func visitRestorePages(ctx context.Context, s store.Store, v *vault.Vault, id string, workers int, wanted map[int]bool, visit func([]model.Entry) error) (model.Snapshot, error) {
	snap, err := readSnapshot(ctx, s, v, id, false)
	if err != nil {
		return model.Snapshot{}, err
	}
	if err = ctx.Err(); err != nil {
		return model.Snapshot{}, err
	}
	if snap.Version == 1 {
		if wanted != nil && (len(wanted) != 1 || !wanted[0]) {
			return model.Snapshot{}, errors.New("invalid manifest page number")
		}
		err = visit(snap.Entries)
		snap.Entries = nil
	} else {
		pages := snap.Pages
		if wanted != nil {
			pages = make([]string, 0, len(wanted))
			for i, key := range snap.Pages {
				if wanted[i] {
					pages = append(pages, key)
				}
			}
			if len(pages) != len(wanted) {
				return model.Snapshot{}, errors.New("invalid manifest page number")
			}
		}
		// Limit simultaneous expansion independently of pack concurrency.
		if workers > 1 && len(pages) > 1 && parallel.MemoryBudget() >= 2<<30 {
			workers = 2
		} else {
			workers = 1
		}
		err = visitPagesWithLimit(ctx, s, v, pages, workers, visit)
	}
	return snap, err
}

func visitPages(ctx context.Context, s store.Store, v *vault.Vault, pages []string, visit func([]model.Entry) error) error {
	return visitPagesWithLimit(ctx, s, v, pages, 1, visit)
}

func visitPagesWithLimit(ctx context.Context, s store.Store, v *vault.Vault, pages []string, workers int, visit func([]model.Entry) error) error {
	seen := make(map[string]bool)
	for _, id := range pages {
		if !validID(id) || seen[id] {
			return errors.New("invalid or duplicate manifest page")
		}
		seen[id] = true
	}
	return parallel.Each(ctx, workers, len(pages), func(ctx context.Context, i int) ([]model.Entry, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := pages[i]
		raw, _, err := getObject(ctx, s, v, "pages/"+id)
		if err != nil {
			return nil, fmt.Errorf("read manifest page %s: %w", id, err)
		}
		data, err := unframe(raw, maxManifest)
		if err != nil {
			return nil, err
		}
		if v.ID("manifest-page", raw) != id {
			return nil, errors.New("manifest page identity mismatch")
		}
		return decodePage(ctx, data)
	}, func(_ int, entries []model.Entry) error { return visit(entries) })
}

// Keep JSON syntax and string validation in the standard library. ReadValue
// borrows the next record from the buffer. Only the common single-chunk file
// layout avoids reflection. Other fields, escaped paths, and older layouts
// are decoded normally, even in a page containing both kinds of records.
func decodePage(ctx context.Context, data []byte) ([]model.Entry, error) {
	entries := make([]model.Entry, 0, min(entriesPerPage, len(data)/160))
	d := jsontext.NewDecoder(bytes.NewBuffer(data), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	start, err := d.ReadToken()
	if err != nil || start.Kind() != '[' {
		return nil, errors.New("invalid manifest page")
	}
	for d.PeekKind() != ']' {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(entries) == entriesPerPage {
			return nil, errors.New("invalid manifest page length")
		}
		raw, err := d.ReadValue()
		if err != nil {
			return nil, err
		}
		entries = append(entries, model.Entry{})
		e := &entries[len(entries)-1]
		if !decodeSingleChunk(pageFields(raw), e) {
			if err = json.Unmarshal(raw, e); err != nil {
				return nil, err
			}
		}
	}
	if _, err := d.ReadToken(); err != nil || len(entries) == 0 {
		return nil, errors.New("invalid manifest page length")
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return nil, errors.New("invalid trailing data in manifest page")
	}
	return entries, ctx.Err()
}

type pageFields []byte

// The record has already passed JSON validation. Match only a nonnegative
// decimal integer fitting uint32. Leave the delimiter for the next field.
func (p *pageFields) number(prefix string) int64 {
	b, ok := bytes.CutPrefix(*p, []byte(prefix))
	if !ok || len(b) == 0 || b[0]-'0' > 9 {
		return -1
	}
	var n int64
	for len(b) != 0 && b[0]-'0' <= 9 {
		n = n*10 + int64(b[0]-'0')
		if n > math.MaxUint32 {
			return -1
		}
		b = b[1:]
	}
	*p = b
	return n
}

func (p *pageFields) plain(prefix string) []byte {
	b, ok := bytes.CutPrefix(*p, []byte(prefix))
	if !ok {
		return nil
	}
	i := bytes.IndexByte(b, '"')
	if i < 0 || bytes.IndexByte(b[:i], '\\') >= 0 {
		return nil
	}
	*p = b[i+1:]
	return b[:i]
}

func decodeSingleChunk(p pageFields, e *model.Entry) bool {
	ref := p.number(`{"pack_refs":[`)
	if ref < 0 {
		return false
	}
	name := p.plain(`],"path":"`)
	mode := p.number(`,"kind":"file","mode":`)
	uid := p.number(`,"uid":`)
	gid := p.number(`,"gid":`)
	stamp := p.plain(`,"mtime":"`)
	size := p.number(`,"size":`)
	id := string(p.plain(`,"chunks":["`))
	if len(name) == 0 || !utf8.Valid(name) || mode < 0 || uid < 0 || uid > math.MaxInt || gid < 0 || gid > math.MaxInt ||
		size <= 0 || size > maxChunk || !validID(id) || string(p) != "]}" {
		return false
	}
	mtime, err := time.Parse(time.RFC3339, string(stamp))
	if err != nil {
		return false
	}
	*e = model.Entry{Path: string(name), Kind: "file", Mode: uint32(mode), UID: int(uid), GID: int(gid),
		Mtime: mtime, Size: size, Chunks: []string{id}, PackRefs: []uint32{uint32(ref)}}
	return true
}
