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
	"slices"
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
	if _, err := b.cache.chunkPacks(b.ctx, chunks, hints); err != nil {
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
			if b.layout != nil {
				b.layout.used[pack] = true
			}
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
	content  string
	legacy   bool
	id       string
	up, down int
	err      error
}

// Only compress sizable manifests more tightly in automatic mode. A known
// legacy frame keeps its exact address and still passes the remote readback.
func (b *writer) pageFrame(data []byte) (encoded []byte, legacy bool, err error) {
	profile := b.opt.Compression
	if profile == "auto" && len(data) >= 128<<10 {
		if b.layout != nil && b.layout.tryLegacy && len(b.layout.priorIDs) != 0 {
			old, _, err := frame(data, profile)
			if err != nil || b.layout.priorIDs[b.v.ID("manifest-page", old)] {
				return old, true, err
			}
		}
		profile = pageCompression
		if b.layout != nil && b.layout.wide {
			profile = widePageCompression
		}
	}
	enc, _, err := frame(data, profile)
	if err == nil && b.readbacks != nil && b.opt.Compression == "auto" && len(data) >= 128<<10 && len(enc) > 64<<10 {
		// Retain the old address wherever it can be reused. For a new page
		// select the shorter of two existing, backwards-compatible zstd frames.
		if b.layout == nil || !b.layout.priorIDs[b.v.ID("manifest-page", enc)] {
			tighter, _, e := frame(data, "balanced")
			if e != nil {
				return nil, false, e
			}
			if len(tighter) < len(enc) {
				enc = tighter
			}
		}
	}
	return enc, false, err
}

func (b *writer) publishPage(ctx context.Context, entries []model.Entry) pageResult {
	data, err := encodePage(entries)
	if err != nil {
		return pageResult{err: err}
	}
	// A matching fingerprint only nominates an immutable page. An actual
	// reuse requires authenticated remote bytes, their full keyed address
	// and an exact comparison with this run's canonical JSON. Deleting the
	// local index merely makes the writer recompress the page.
	content := ""
	if b.layout != nil && b.opt.Compression == "auto" && len(data) >= 128<<10 {
		content = b.v.ID("page-content-v1", data)
		if known := b.layout.priorContents[content]; known != "" {
			raw, n, e := checkedRead(ctx, b.s, b.v, "pages/"+known)
			if e == nil {
				if b.v.ID("manifest-page", raw) != known {
					return pageResult{err: errors.New("manifest page identity mismatch")}
				}
				prior, e := unframe(raw, len(data))
				if e == nil && bytes.Equal(data, prior) {
					return pageResult{id: known, content: content, down: n}
				}
			} else if !errors.Is(e, store.ErrNotFound) {
				return pageResult{err: e}
			}
		}
	}
	encoded, legacy, err := b.pageFrame(data)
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
	hint, ok := backend.(interface{ PreferPageRead() bool })
	// Stable placement is enabled only on single destinations. A prior
	// manifest predicts a duplicate even before the first conditional PUT.
	if ok && (hint.PreferPageRead() || b.layout != nil && b.layout.priorIDs[id]) {
		existing, n, e := checkedRead(ctx, b.s, b.v, key)
		if e == nil {
			if !bytes.Equal(existing, encoded) {
				return pageResult{id: id, down: n, err: fmt.Errorf("stored contents differ for %s", key)}
			}
			return pageResult{id: id, content: content, down: n, legacy: legacy}
		}
		if !errors.Is(e, store.ErrNotFound) {
			return pageResult{id: id, down: n, err: e}
		}
	}
	up, down, err := putChecked(ctx, b.s, b.v, key, encoded)
	return pageResult{id: id, content: content, up: up, down: down, err: err, legacy: legacy}
}

func (b *writer) registerPage(r pageResult) error {
	b.stats.MetadataBytes += int64(r.up)
	b.stats.VerifiedBytes += int64(r.down)
	if r.err != nil {
		return fmt.Errorf("publish manifest page: %w", r.err)
	}
	if b.layout != nil && b.opt.Compression == "auto" && len(b.snap.Pages) < contentHintLimit {
		b.layout.next.Contents = append(b.layout.next.Contents, r.content)
	}
	if b.layout != nil && r.legacy {
		b.layout.next.ShortWindow = false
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

type pendingPage struct {
	entries []model.Entry
	hints   map[string]string
}

// Bound the number of unindexed pages independently of the network pool.
// The ordinary single-page pipeline also applies on constrained machines,
// during backoff, and for stores which do not explicitly opt in.
func (b *writer) pageWindow() int {
	backend := b.s
	if u, ok := backend.(*uploadTiming); ok {
		backend = u.Store
	}
	hint, ok := backend.(interface{ S3PageWindow() int })
	if !ok || cap(b.packResults) < 2 || b.opt.PaceSource != nil {
		return 1
	}
	n := min(hint.S3PageWindow(), cap(b.packResults), 4)
	if n < 2 {
		return 1
	}
	return max(1, min(n, int(parallel.MemoryBudget()/(256<<20))))
}

// Drain in source order. When there is room, leave a page waiting for
// its packs and continue scanning instead of blocking on a remote GET.
// References are assigned only after pack and index readback succeeds.
func (b *writer) queuePage(block bool, publishers int) (bool, error) {
	page := b.waitingPages[0]
	for _, entry := range page.entries {
		for _, id := range entry.Chunks {
			if _, pending := b.pending[id]; pending {
				if !block {
					return false, nil
				}
				if err := b.flush(); err != nil {
					return false, err
				}
			}
			for {
				if _, pending := b.queued[id]; !pending {
					break
				}
				if !block {
					return false, nil
				}
				if err := b.collectPack(); err != nil {
					return false, err
				}
			}
		}
	}
	if err := b.indexPage(page.entries, page.hints); err != nil {
		return false, err
	}
	// Publisher owns entries and their references, never the temporary
	// lookup table. Recycle a normal page only after every hint has been
	// indexed. Keep unusually large multi-chunk maps out of this window.
	if b.pageHints == nil && len(page.hints) > 0 && len(page.hints) <= entriesPerPage {
		clear(page.hints)
		b.pageHints = page.hints
	}
	b.waitingPages[0] = pendingPage{}
	b.waitingPages = b.waitingPages[1:]
	if cap(b.packResults) <= 1 {
		return true, b.registerPage(b.publishPage(b.ctx, page.entries))
	}
	for len(b.pageResults) >= publishers {
		if err := b.collectPage(); err != nil {
			return false, err
		}
	}
	result := make(chan pageResult, 1)
	select {
	case b.packTasks <- repositoryTask{page: page.entries, pageDone: result}:
		b.pageResults = append(b.pageResults, result)
		return true, nil
	case <-b.ctx.Done():
		return false, b.ctx.Err()
	}
}

func (b *writer) drainPages(window int) error {
	for len(b.waitingPages) > 0 {
		sent, err := b.queuePage(len(b.waitingPages) >= window, max(2, window))
		if err != nil || !sent {
			return err
		}
	}
	return nil
}

func (b *writer) writePage() error {
	window := b.pageWindow()
	if b.cache != nil {
		b.cache.extraHintPages = window - 1
	}
	if err := b.drainPages(window); err != nil {
		return err
	}
	// A manifest boundary need not fragment a data pack. Carry a short
	// tail while another pack is transferring. The normal chunk count
	// and byte limits still flush the pack, as does a dependent page.
	if window == 1 || b.inflight == 0 || b.pendingBytes >= targetPack*3/4 || len(b.pending) >= maxItems*3/4 {
		if err := b.flush(); err != nil {
			return err
		}
	}
	b.snap.Version = 2
	b.waitingPages = append(b.waitingPages, pendingPage{b.snap.Entries, b.pageHints})
	b.pageHints = nil
	b.snap.Entries = nil
	b.pageBytes = 0
	if cap(b.packResults) <= 1 {
		return b.drainPages(1)
	}
	// Fully reused pages have no pending data dependencies. Start their
	// authenticated readback while scanning the next page, instead of keeping
	// a second page of file metadata and pack hints live on the writer.
	if b.packTasks != nil && b.stats.ReadBytes == 0 && b.inflight == 0 &&
		len(b.pending) == 0 && len(b.queued) == 0 && len(b.waitingPages) == 1 &&
		len(b.waitingPages[0].hints) > 0 && len(b.pageResults) < max(2, window) {
		_, err := b.queuePage(false, max(2, window))
		return err
	}
	return nil
}
func (b *writer) finishPages() error {
	if err := b.drainPages(1); err != nil {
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
	return visitRestorePages(ctx, s, v, id, workers, nil, nil, func(page []model.Entry, _ int) error { return visit(page) })
}

// VisitRestoreNamespace also supplies a bounded initial capacity for the
// caller's name table. The estimate never controls which pages are read.
// The optional check runs in the bounded reader pool after authentication
// and decoding. It must be read-only and safe for concurrent calls.
// Visits still run serially in manifest order, only on checked pages.
func VisitRestoreNamespace(ctx context.Context, s store.Store, v *vault.Vault, id string, workers int, check func([]model.Entry) error, visit func([]model.Entry, int) error) (model.Snapshot, error) {
	return visitRestorePages(ctx, s, v, id, workers, nil, check, visit)
}

// RevisitRestorePages looks up hard-link targets after the full namespace has
// been checked. The caller supplies only page numbers, never object keys.
func RevisitRestorePages(ctx context.Context, s store.Store, v *vault.Vault, id string, workers int, wanted map[int]bool, visit func([]model.Entry) error) error {
	if len(wanted) == 0 {
		return errors.New("missing manifest page numbers")
	}
	_, err := visitRestorePages(ctx, s, v, id, workers, wanted, nil, func(page []model.Entry, _ int) error { return visit(page) })
	return err
}

func visitRestorePages(ctx context.Context, s store.Store, v *vault.Vault, id string, workers int, wanted map[int]bool, check func([]model.Entry) error, visit func([]model.Entry, int) error) (model.Snapshot, error) {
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
		if check != nil {
			if err = check(snap.Entries); err != nil {
				return model.Snapshot{}, err
			}
		}
		err = visit(snap.Entries, min(1<<20, len(snap.Entries)))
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
		var memory uint64
		if len(pages) > 1 {
			memory = parallel.MemoryBudget()
		}
		workers = restorePageWorkers(workers, len(pages), memory)
		err = visitPagesWithLimit(ctx, s, v, pages, workers, check, func(page []model.Entry) error {
			// A sparse final page or a very small memory budget may make
			// this an underestimate. The table grows normally in that case.
			hint := min(len(pages), 128) * len(page)
			hint = min(hint, int(min(memory>>11, 1<<20)))
			return visit(page, max(hint, len(page)))
		})
	}
	return snap, err
}

// More decoders can overlap ordered namespace checks on large restores.
// Keep one GiB of headroom per slot, and never raise the caller's limit.
func restorePageWorkers(workers, pages int, budget uint64) int {
	if workers <= 1 || pages <= 1 || budget < 2<<30 {
		return 1
	}
	if pages < 32 || budget < 4<<30 {
		return 2
	}
	return min(workers, 4)
}

func visitPages(ctx context.Context, s store.Store, v *vault.Vault, pages []string, visit func([]model.Entry) error) error {
	return visitPagesWithLimit(ctx, s, v, pages, 1, nil, visit)
}

func visitPagesWithLimit(ctx context.Context, s store.Store, v *vault.Vault, pages []string, workers int, check, visit func([]model.Entry) error) error {
	return visitPagesFrom(ctx, s, v, pages, 0, workers, nil, check, visit)
}
func visitPagesFrom(ctx context.Context, s store.Store, v *vault.Vault, pages []string, start, workers int, possible func(string) bool, check, visit func([]model.Entry) error) error {
	seen := make(map[string]bool)
	for _, id := range pages {
		if !validID(id) || seen[id] {
			return errors.New("invalid or duplicate manifest page")
		}
		seen[id] = true
	}
	// Only small, authenticated frames may leave the two-reader window
	// early. In particular, oversized legacy pages still hold their slot
	// through JSON decoding, and cancellation must unblock queued reads.
	pages = pages[start:]
	var slots chan struct{}
	if workers > 2 {
		slots = make(chan struct{}, 2)
	}
	return parallel.Each(ctx, workers, len(pages), func(ctx context.Context, i int) ([]model.Entry, error) {
		held := false
		if slots != nil {
			select {
			case slots <- struct{}{}:
				held = true
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			defer func() {
				if held {
					<-slots
				}
			}()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := pages[i]
		if possible != nil && !possible(id) {
			return nil, nil
		}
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
		if held && len(raw) <= targetPageBytes && len(data) <= targetPageBytes {
			<-slots
			held = false
		}
		page, err := decodePage(ctx, data)
		if err == nil && check != nil {
			err = check(page)
		}
		return page, err
	}, func(_ int, entries []model.Entry) error { return visit(entries) })
}

// Keep JSON syntax and string validation in the standard library. ReadValue
// borrows the next record from the buffer. Only the common single-chunk file
// layout avoids reflection. Other fields, escaped paths, and older layouts
// are decoded normally, even in a page containing both kinds of records.
func decodePage(ctx context.Context, data []byte) ([]model.Entry, error) {
	entries := make([]model.Entry, 0, min(entriesPerPage, len(data)/160))
	// Give each single-chunk entry a distinct one-element slice. Limit
	// each backing array to a small group so retaining one selected file
	// cannot keep the chunk IDs of an entire page alive.
	var chunks []string
	var refs []uint32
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
		if len(chunks) == 0 {
			n := min(128, max(1, cap(entries)-len(entries)+1))
			chunks = make([]string, n)
			refs = make([]uint32, n)
		}
		if readSingleChunk(pageFields(raw), e, chunks[:1:1], refs[:1:1]) {
			chunks, refs = chunks[1:], refs[1:]
		} else {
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
	return readSingleChunk(p, e, make([]string, 1), make([]uint32, 1))
}

func readSingleChunk(p pageFields, e *model.Entry, chunks []string, refs []uint32) bool {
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
	chunks[0], refs[0] = id, uint32(ref)
	*e = model.Entry{Path: string(name), Kind: "file", Mode: uint32(mode), UID: int(uid), GID: int(gid),
		Mtime: mtime, Size: size, Chunks: chunks, PackRefs: refs}
	return true
}

// RecheckPageSet is only for a verification pass with an immutable catalog.
// A prior must be a complete, validated tree from the same invocation. Both
// the commit and manifest are read again, as is every authenticated page.
// Only the decompression, parsing and validation of identical records can be
// reused. No state persists across operations. -1 requests an ordinary walk.
func RecheckPageSet(ctx context.Context, s store.Store, v *vault.Vault, id string, workers int, prior []model.Snapshot) (model.Snapshot, int, error) {
	snap, err := readSnapshot(ctx, s, v, id, false)
	if err != nil || snap.Version != 2 || len(snap.Pages) == 0 {
		return model.Snapshot{}, -1, err
	}
	for i, prev := range prior {
		if prev.Version != 2 || snap.Host != prev.Host || snap.Job != prev.Job || !slices.Equal(snap.Pages, prev.Pages) || !slices.Equal(snap.Packs, prev.Packs) {
			continue
		}
		workers = min(2, restorePageWorkers(workers, len(snap.Pages), parallel.MemoryBudget()))
		err = parallel.Each(ctx, workers, len(snap.Pages), func(ctx context.Context, j int) (struct{}, error) {
			key := snap.Pages[j]
			if !validID(key) {
				return struct{}{}, errors.New("invalid manifest page")
			}
			raw, _, err := getObject(ctx, s, v, "pages/"+key)
			if err != nil {
				return struct{}{}, fmt.Errorf("read manifest page %s: %w", key, err)
			}
			if v.ID("manifest-page", raw) != key {
				return struct{}{}, errors.New("manifest page identity mismatch")
			}
			return struct{}{}, ctx.Err()
		}, func(int, struct{}) error { return nil })
		if err != nil {
			return model.Snapshot{}, -1, err
		}
		return snap, i, ctx.Err()
	}
	return model.Snapshot{}, -1, ctx.Err()
}

// VisitBrowsePages is a read-only view. A cursor is a page number, never
// an object identifier. Every request reopens the authenticated commit.
// A partial browse must never be used to publish files or mark verification.
func VisitBrowsePages(ctx context.Context, s store.Store, v *vault.Vault, id string, start int, possible func(string) bool, visit func(string, []model.Entry, int, bool) error) error {
	snap, err := readSnapshot(ctx, s, v, id, false)
	if err != nil {
		return err
	}
	if start < 0 || start > 0 && start >= len(snap.Pages) {
		return errors.New("invalid browse position")
	}
	if snap.Version == 1 {
		return visit("", snap.Entries, 0, true)
	}
	page := 0
	// Validate the entire reference list, including skipped pages.
	return visitPagesFrom(ctx, s, v, snap.Pages, start, 1, possible, nil, func(entries []model.Entry) error {
		page++
		if entries == nil {
			return nil
		}
		return visit(snap.Pages[start+page-1], entries, start+page-1, start+page == len(snap.Pages))
	})
}
