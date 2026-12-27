package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/space"
	"sovrel.local/sovrel/internal/vault"
)

// Batch small-file hints in traversal order. The position is only a locality
// hint: an insert, rename or overlapping source may move an entry. Always
// match the complete keyed path AND the file stamp before trusting a record.
// The old single-file index remains readable and a downgrade sees only
// cache misses for new pages. No change to repository objects.
const hintPageMin = 16
const hintRecordBytes = 32 + 6*8 + 1 + 32 + 32

type hintRow struct {
	file  cachedFile
	pack  string
	index int
}
type hintPage struct {
	base      []byte
	key       string
	raw       []byte
	rows      []hintRow
	byID      map[[32]byte]*hintRow
	unchanged bool
	direct    bool // complete batch, no displacement or missing packs
	aligned   bool // authenticated, live rows in current path order
}

// Separate medium-file pages so older agents cannot mistake one for
// a corrupt small-file page when using the same disposable local cache.
func (p *hintPage) maxSize() int64 {
	if strings.HasPrefix(p.key, "g2:") {
		return minChunk
	}
	return smallFileLimit
}

type hintDirectory struct {
	// A run of removals can shift many thousands of surviving names.
	// Probe the last matching offset before searching a fresh window.
	shift, probe int
	family       string
	path         string
	slot         int
}

// Inserts and deletions near the start of a sorted directory displace
// every subsequent page. Bound the writer's lookaround to 1,024 small
// files per direction. Crossing the window falls back to ordinary reads.
const displacementPages = 8

type hintCursor struct {
	stack      []hintDirectory
	prev, next [displacementPages]*hintPage
}

func (d *hintCursor) position(dir string) int {
	for len(d.stack) > 0 {
		i := len(d.stack) - 1
		if d.stack[i].path == dir {
			d.stack[i].slot++
			return d.stack[i].slot
		}
		if strings.HasPrefix(dir, d.stack[i].path+string(filepath.Separator)) {
			break
		}
		d.stack = d.stack[:i]
	}
	d.stack = append(d.stack, hintDirectory{path: dir})
	return 0
}

// Do not turn the first backup after upgrading into a cache rewrite.
// At most 64 existing pages (~1.2 MiB of payload) per second, with no
// catch-up bursts. Stop opportunistic moves when the disk is busy.
type pagePromotion struct {
	dir     string
	monitor resourceSample
	next    time.Time
	left    int
}

func (m *pagePromotion) allow(now time.Time) bool {
	if !now.Before(m.next) {
		m.next = now.Add(time.Second)
		m.left = 0
		pressure, busy := m.monitor.sample(now, m.dir)
		if pressure || busy >= 80 {
			return false
		}
		if free, err := space.Available(m.dir); err != nil || free < 512<<20 {
			return false
		}
		m.left = 64
	}
	if m.left == 0 {
		return false
	}
	m.left--
	return true
}

func (c *cache) loadHints(ctx context.Context, v *vault.Vault, key string) (*hintPage, error) {
	page := &hintPage{key: key}
	if c.cold {
		return page, nil
	}
	var cipher []byte
	const limit = hintRecordBytes*smallBatchSize + 256
	var err error
	var delta []byte
	var present bool
	joined := c.hasDeltas && c.deltaProbes >= 128 && c.deltaKeys == nil
	if joined {
		err = c.joinedPage.QueryRowContext(ctx, limit, deltaMax+512, key).Scan(&cipher, &present, &delta)
	} else if c.separatePages {
		err = c.pageLookup.QueryRowContext(ctx, limit, key).Scan(&cipher)
	}
	legacy := c.separatePages && c.oldPages && errors.Is(err, sql.ErrNoRows)
	if (!c.separatePages && !joined) || legacy {
		err = c.legacyLookup.QueryRowContext(ctx, limit, key).Scan(&cipher)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return page, nil
	}
	if err != nil {
		return nil, err
	}
	if len(cipher) == 0 {
		return nil, errors.New("invalid local cache page size")
	}
	data, err := v.Open("cache-hints-v1/"+key, cipher)
	if err != nil {
		return nil, fmt.Errorf("unauthenticated local cache page: %w", err)
	}
	if strings.HasPrefix(key, "g3:") {
		data, err = expandHints(data)
		if err != nil {
			return nil, err
		}
	}
	if len(data) == 0 || len(data)%hintRecordBytes != 0 || len(data) > smallBatchSize*hintRecordBytes {
		return nil, errors.New("invalid local cache page")
	}
	page.base = data
	if !joined || legacy {
		data, err = c.overlay(ctx, v, key, data)
	} else if present {
		data, err = applyOverlay(v, key, data, delta)
	}
	if err != nil {
		return nil, err
	}
	page.raw = data
	count := len(data) / hintRecordBytes
	page.rows = make([]hintRow, count)
	chunks := make([]string, count)
	var lastPack string
	var lastRaw []byte
	for j := range count {
		p := data[:hintRecordBytes]
		data = data[hintRecordBytes:]
		read := binary.LittleEndian.Uint64
		st := fileStamp{Device: read(p[32:]), Inode: read(p[40:]), Size: int64(read(p[48:])), Mtime: int64(read(p[56:])), Ctime: int64(read(p[64:])), Birthtime: int64(read(p[72:]))}
		flags := p[80]
		if flags > 7 || st.Inode == 0 || st.Size < 0 || st.Size > page.maxSize() || (st.Size > 0) != (flags&1 != 0) || flags&4 != 0 && flags&1 == 0 {
			return nil, errors.New("invalid local cache hint")
		}
		row := &page.rows[j]
		row.index = j
		row.file.Stat, row.file.HighEntropy = st, flags&2 != 0
		if flags&1 != 0 {
			chunks[j] = hex.EncodeToString(p[81:113])
			row.file.Chunks = chunks[j : j+1 : j+1]
		}
		if flags&4 != 0 {
			if !bytes.Equal(lastRaw, p[113:]) {
				lastRaw = p[113:]
				lastPack = hex.EncodeToString(lastRaw)
			}
			row.pack = lastPack
		}
	}
	if legacy && c.promotion.allow(time.Now()) {
		// Only move authenticated, decoded pages. The insert and delete
		// share a transaction and the normal checkpoint budget.
		if _, err = c.tx.ExecContext(ctx, "INSERT INTO file_pages(id,entry,saved) VALUES(?,?,unixepoch())", key, cipher); err != nil {
			return nil, err
		}
		if _, err = c.tx.ExecContext(ctx, "DELETE FROM files WHERE id=?", key); err != nil {
			return nil, err
		}
		if err = c.recordHints(ctx, count); err != nil {
			return nil, err
		}
	}
	return page, nil
}

// Most directories have not moved. Compare the entire keyed path in place.
// Only build the displacement index when a path is actually out of order.
// The cache writer owns the cursor and all pages in its lookaround window.
func (p *hintPage) lookup(index int, id string) *hintRow {
	if len(p.rows) == 0 || len(id) != 64 {
		return nil
	}
	var key [32]byte
	if _, err := hex.Decode(key[:], []byte(id)); err != nil {
		return nil
	}
	if index < len(p.rows) && key == [32]byte(p.raw[index*hintRecordBytes:]) {
		return &p.rows[index]
	}
	if p.byID == nil {
		p.byID = make(map[[32]byte]*hintRow, len(p.rows))
		for i := range p.rows {
			p.byID[[32]byte(p.raw[i*hintRecordBytes:])] = &p.rows[i]
		}
	}
	return p.byID[key]
}

// loadHints authenticated all rows before this comparison. Match the
// complete keyed path, the entire file stamp, and a live registered pack.
// This is the ordered equivalent of getFile for regular single-link files.
func (p *hintPage) matchesBatch(c *cache, items []sourceItem, reads []smallRead) bool {
	if len(reads) != len(items) || len(p.rows) != len(items) || len(p.raw) != len(items)*hintRecordBytes {
		return false
	}
	for i := range items {
		item := &items[i]
		row := &p.rows[i]
		if item.Info == nil || item.Archive != nil || item.Cautious || item.Cloud || item.Entry.Kind != "file" || hardlinkCount(item.Info) != 1 ||
			row.file.Stat.Inode == 0 || row.file.Stat.Size != item.Entry.Size || row.file.Stat != stamp(item.Info) ||
			len(row.file.Chunks) > 1 || (len(row.file.Chunks) == 0) != (item.Entry.Size == 0) ||
			len(row.file.Chunks) == 1 && (row.pack == "" || !c.livePacks[row.pack]) {
			return false
		}
		var key [32]byte
		if len(reads[i].key) != 64 {
			return false
		}
		if _, err := hex.Decode(key[:], []byte(reads[i].key)); err != nil || key != [32]byte(p.raw[i*hintRecordBytes:]) {
			return false
		}
	}
	return true
}

// A compact page and a legacy page may coexist after a downgrade.
// Authentication errors are never a reason to try a different generation.
func (c *cache) loadBatchHints(ctx context.Context, v *vault.Vault, key string) (*hintPage, error) {
	page, err := c.loadHints(ctx, v, key)
	if err == nil && strings.HasPrefix(key, "g3:") && len(page.rows) == 0 {
		old, e := c.loadHints(ctx, v, "g1:"+key[3:])
		if e != nil || len(old.rows) > 0 {
			return old, e
		}
	}
	return page, err
}

// A previous validated page can identify a pack only while its pack and
// index still exist and are registered locally. After compaction, fall
// through to the normal lookup (or read the file again).
func (c *cache) beginHints(b *writer, items []sourceItem, reads []smallRead) error {
	if len(items) < hintPageMin {
		if c.cold {
			return nil
		}
		args := make([]any, len(reads))
		for i := range reads {
			args[i] = reads[i].key
		}
		return c.prefetchFiles(b.ctx, b.v, args)
	}
	dir := filepath.Dir(items[0].Abs)
	slot := c.cursor.position(dir)
	prefix := b.opt.Host + "\x00" + b.snap.Job + "\x00" + dir + "\x00"
	family := "g1:"
	for i := range items {
		if items[i].Entry.Size > smallFileLimit {
			family = "g2:"
			break
		}
	}
	// Keep small and existing trees on their original keys. Older
	// binaries ignore g3 and can reconstruct their own g1 pages.
	if c.cold && c.streamFiles && b.stats.Files >= entriesPerPage {
		c.compactHints = true
	}
	if family == "g1:" && c.compactHints {
		family = "g3:"
	}
	key := func(n int) string { return family + b.v.ID("hint-group", []byte(prefix+strconv.Itoa(n))) }
	id := key(slot)
	if c.scratch.files == nil {
		c.scratch.files = make(map[string]*cachedFile, smallBatchSize)
		c.scratch.chunks = make(map[string]string, smallBatchSize)
	}
	c.prefetched, c.batchChunks = c.scratch.files, c.scratch.chunks
	// The first scan still writes exactly the same ordered pages, but has
	// no earlier hints to search for displaced or individually cached files.
	if c.cold {
		c.group = &hintPage{key: id}
		return nil
	}
	// Only the next expected page can supply the current slot. Crossing a
	// directory boundary invalidates the lookahead, including probed misses.
	page := c.cursor.next[0]
	if page == nil || page.key != id {
		clear(c.cursor.next[:])
		var err error
		page, err = c.loadBatchHints(b.ctx, b.v, id)
		if err != nil {
			return err
		}
	}
	copy(c.cursor.next[:], c.cursor.next[1:])
	c.cursor.next[displacementPages-1] = nil
	c.group = page
	// A hit on every row needs neither of the batch maps. A single
	// discrepancy takes the regular path, including handle-based Windows
	// checks, hard links and the search for displaced entries.
	if page.direct = page.matchesBatch(c, items, reads); page.direct {
		page.unchanged, page.aligned = true, true
		copy(c.cursor.prev[1:], c.cursor.prev[:])
		c.cursor.prev[0] = page
		return nil
	}
	use := func(id string, r *hintRow) {
		c.prefetched[id] = &r.file
		if r.pack != "" && c.livePacks[r.pack] {
			c.batchChunks[r.file.Chunks[0]] = r.pack
		} else if len(r.file.Chunks) != 0 {
			page.unchanged = false
		}
	}
	var missing []any
	page.unchanged = len(page.rows) == len(reads)
	for i := range reads {
		id := reads[i].key
		r := page.lookup(i, id)
		if r == nil || r.index != i {
			page.unchanged = false
		}
		for _, prev := range c.cursor.prev {
			if r != nil || prev == nil {
				break
			}
			r = prev.lookup(i, id)
		}
		if r == nil {
			missing = append(missing, id)
			continue
		}
		use(id, r)
	}
	page.aligned = page.unchanged
	copy(c.cursor.prev[1:], c.cursor.prev[:])
	c.cursor.prev[0] = page
	// A partial match is usually just one inserted name. Only a major
	// displacement merits looking up more than one following page.
	limit := 1
	if len(missing) >= len(reads)/2 {
		limit = displacementPages
	}
	match := func(next *hintPage) {
		stillMissing := missing[:0]
		for _, arg := range missing {
			id := arg.(string)
			if r := next.lookup(len(next.rows), id); r != nil {
				use(id, r)
			} else {
				stillMissing = append(stillMissing, arg)
			}
		}
		missing = stillMissing
	}
	for i := 0; len(page.rows) > 0 && len(missing) > 0 && i < limit; i++ {
		next := c.cursor.next[i]
		if next == nil {
			var err error
			next, err = c.loadBatchHints(b.ctx, b.v, key(slot+1+i))
			if err != nil {
				return err
			}
			c.cursor.next[i] = next
		}
		if len(next.rows) == 0 {
			break
		}
		match(next)
	}
	if len(missing) == 0 {
		return nil
	}
	// When an entire window moved, search a bounded number of later
	// pages per batch. Only a keyed path match can recover a hint.
	// Remember the shift for this family and directory, not the contents.
	if len(missing) >= len(reads)/2 && len(page.rows) > 0 && c.cursor.next[displacementPages-1] != nil && len(c.cursor.next[displacementPages-1].rows) > 0 {
		d := &c.cursor.stack[len(c.cursor.stack)-1]
		if d.family != family {
			d.family, d.shift, d.probe = family, 0, 0
		}
		start := max(displacementPages+1, d.shift-1, d.probe-slot)
		d.shift = 0
		for offset := start; offset < start+displacementPages && len(missing) > 0; offset++ {
			next, err := c.loadBatchHints(b.ctx, b.v, key(slot+offset))
			if err != nil {
				return err
			}
			if len(next.rows) == 0 {
				d.shift, d.probe = 0, 0
				break
			}
			before := len(missing)
			match(next)
			if len(missing) < before {
				if d.shift == 0 {
					d.shift, d.probe = offset, 0
				}
				if len(missing) == 0 {
					return nil
				}
			} else if d.shift == 0 {
				d.probe = slot + offset + 1
			} else if offset > d.shift+1 {
				break
			}
		}
	}
	return c.prefetchFiles(b.ctx, b.v, missing)
}

func (c *cache) saveHints(ctx context.Context, v *vault.Vault, reads []smallRead) error {
	if c.group == nil {
		return c.flushFiles(ctx)
	}
	// Re-encoding every record just to compare it to its original bytes
	// is unnecessary when the authenticated page is still in source order,
	// every pack is live, and saveFile has replaced none of its records.
	if c.group.unchanged {
		return nil
	}
	var missing string
	buf := make([]byte, 0, len(reads)*hintRecordBytes)
	for j := range reads {
		id := reads[j].key
		f := c.prefetched[id]
		if f == nil || f.Stat.Inode == 0 || len(f.Chunks) > 1 || f.Stat.Size > c.group.maxSize() || f.Stat.Size < 0 || (f.Stat.Size == 0) != (len(f.Chunks) == 0) {
			continue
		}
		if c.group.aligned {
			row := &c.group.rows[j]
			// saveFile replaces the pointer whenever the stamp or contents
			// are refreshed. Copy an unchanged row only at its authenticated
			// position with the exact same live pack. A displaced or updated
			// row still takes the full encoding path below.
			if f == &row.file && (len(f.Chunks) == 0 || row.pack != "" && c.livePacks[row.pack] && c.batchChunks[f.Chunks[0]] == row.pack) {
				buf = append(buf, c.group.raw[j*hintRecordBytes:(j+1)*hintRecordBytes]...)
				continue
			}
		}
		start := len(buf)
		buf = append(buf, make([]byte, hintRecordBytes)...)
		p := buf[start:]
		// beginHints compared every keyed path against this authenticated
		// page before any stamp was updated. For a retouch, content is still
		// read and hashed. Reuse its encoded references only on an exact
		// chunk and live pack match. Rebuild all metadata from the new stat.
		var old []byte
		if c.group.aligned {
			old = c.group.raw[j*hintRecordBytes:][:hintRecordBytes]
			copy(p[:32], old[:32])
		} else if _, err := hex.Decode(p[:32], []byte(id)); err != nil {
			return err
		}
		put := binary.LittleEndian.PutUint64
		s := f.Stat
		put(p[32:], s.Device)
		put(p[40:], s.Inode)
		put(p[48:], uint64(s.Size))
		put(p[56:], uint64(s.Mtime))
		put(p[64:], uint64(s.Ctime))
		put(p[72:], uint64(s.Birthtime))
		if f.HighEntropy {
			p[80] |= 2
		}
		if len(f.Chunks) == 1 {
			chunk := f.Chunks[0]
			if old != nil {
				row := &c.group.rows[j]
				if len(row.file.Chunks) == 1 && row.file.Chunks[0] == chunk && row.pack != "" && c.livePacks[row.pack] && c.batchChunks[chunk] == row.pack {
					p[80] |= 5
					copy(p[81:], old[81:])
					continue
				}
			}
			if len(chunk) != 64 {
				return errors.New("invalid cached chunk")
			}
			if _, err := hex.Decode(p[81:113], []byte(chunk)); err != nil {
				return err
			}
			p[80] |= 1
			if pack := c.batchChunks[chunk]; pack != "" && c.livePacks[pack] {
				if _, err := hex.Decode(p[113:], []byte(pack)); err != nil {
					return err
				}
				p[80] |= 4
			} else if missing == "" {
				missing = chunk
			}
		}
	}
	if len(buf) == 0 || bytes.Equal(buf, c.group.raw) {
		return nil
	}
	// A new pack is still in flight. Its verified location becomes
	// available when assigning manifest references. Avoid an extra query
	// per chunk on the next backup, without forcing a pack flush here.
	page := stagedHint{base: c.group.base, key: c.group.key, raw: buf, missing: missing, v: v}
	if missing == "" {
		if err := c.writeHint(ctx, page); err != nil {
			return err
		}
	} else {
		// Charge allocated slots even when locked files left holes in a
		// group. Allow one group to straddle a manifest page boundary.
		n := cap(buf) / hintRecordBytes
		// Include the bounded S3 look-ahead. Forcing these hints out
		// before readback would cause thousands of extra lookups next run.
		if c.stagedRows+n > (2+c.extraHintPages)*entriesPerPage+smallBatchSize {
			if err := c.flushHints(ctx, nil); err != nil {
				return err
			}
		}
		c.staged = append(c.staged, page)
		c.stagedRows += n
	}
	return c.recordHints(ctx, len(buf)/hintRecordBytes)
}

type stagedHint struct {
	base         []byte
	key, missing string
	raw          []byte
	v            *vault.Vault
	persisted    bool // these exact rows have already reached a checkpoint
}

func (c *cache) writeHint(ctx context.Context, page stagedHint) error {
	return c.persistHint(ctx, &page, false)
}

// A slow pack may span multiple checkpoints. Only changed rows need a
// new authenticated cache record. A failed checkpoint aborts this cache
// session, so a retry always starts from the committed SQLite contents.
func (c *cache) persistHint(ctx context.Context, page *stagedHint, checkpoint bool) error {
	if page.persisted {
		return nil
	}
	if d := hintDelta(page.base, page.raw); len(d) != 0 {
		if err := c.persistDelta(ctx, *page, d); err != nil {
			return err
		}
		page.persisted = true
		return nil
	}
	if c.mayHaveDelta(page.key) {
		if _, err := c.tx.ExecContext(ctx, "DELETE FROM hint_deltas WHERE id=?", page.key); err != nil {
			return err
		}
		delete(c.deltaKeys, page.key)
	}
	payload := page.raw
	if strings.HasPrefix(page.key, "g3:") {
		payload = compressHints(payload)
	}
	cipher, err := page.v.Seal("cache-hints-v1/"+page.key, payload)
	if err != nil {
		return err
	}
	if c.timing != nil {
		c.timing.hintBytes += int64(len(cipher))
	}
	if c.separatePages {
		_, err = c.pageSave.ExecContext(ctx, page.key, cipher)
	} else {
		_, err = c.save.ExecContext(ctx, page.key, cipher)
	}
	if err == nil && checkpoint {
		// Future deltas must bind to the new base. The in-flight raw
		// rows will be updated in place as verified pack IDs arrive.
		page.base = bytes.Clone(page.raw)
		page.persisted = true
	}
	return err
}

// A batch may straddle two manifests. Retain the unresolved suffix
// until its own page is indexed. At the hard memory bound or job end,
// save unresolved hints without inventing a pack location.
func (c *cache) flushHints(ctx context.Context, packs map[string]string) error {
	keep := c.staged[:0]
	for _, page := range c.staged {
		if packs != nil && packs[page.missing] == "" {
			keep = append(keep, page)
			continue
		}
		page.missing = ""
		for row := page.raw; len(row) > 0; row = row[hintRecordBytes:] {
			if row[80]&5 != 1 {
				continue
			}
			id := hex.EncodeToString(row[81:113])
			pack := packs[id]
			if pack == "" {
				pack = c.recent.find(id)
			}
			if len(pack) != 64 || !c.livePacks[pack] {
				if page.missing == "" {
					page.missing = id
				}
				continue
			}
			if _, err := hex.Decode(row[113:hintRecordBytes], []byte(pack)); err != nil {
				return err
			}
			row[80] |= 4
			page.persisted = false
		}
		if packs != nil && page.missing != "" {
			keep = append(keep, page)
			continue
		}
		if err := c.writeHint(ctx, page); err != nil {
			return err
		}
		c.stagedRows -= cap(page.raw) / hintRecordBytes
	}
	clear(c.staged[len(keep):])
	c.staged = keep
	return nil
}
