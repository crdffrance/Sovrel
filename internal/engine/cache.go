package engine

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"modernc.org/sqlite"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/space"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// The repository and backup writer locks span all cache transactions. Only
// completed, authenticated packs are registered. File hints are never enough
// to skip reading a source: all their chunks must also be present.
// Timed only in debug mode on the ordered cache writer. Registration
// includes any nested checkpoints, so these spans must not be summed.
type cacheTiming struct {
	smallReads                                time.Duration
	hintBytes, deltaBytes, deltas             int64
	batches, keys, packs, chunks, checkpoints int64
	lookup, registration, checkpoint          time.Duration
}

type cache struct {
	denseStage                         denseStage
	compactHints                       bool
	deltaKeys                          map[string]bool
	deltaProbes                        int
	member                             membership
	packed, textIndex                  bool
	denseInsert, denseHas              *sql.Stmt
	sortedInsert                       *sql.Stmt
	sortedPending                      bool
	hasDeltas                          bool
	joinedPage, deltaLookup, deltaSave *sql.Stmt
	timing                             *cacheTiming
	promotion                          pagePromotion
	scratch                            smallScratch
	separatePages                      bool
	oldPages                           bool
	recent                             recentChunks
	filter                             chunkFilter
	noLegacyHints                      bool
	staged                             []stagedHint
	stagedRows, extraHintPages         int
	streamFiles                        bool
	nextTuning                         time.Time
	cacheBudget                        int
	cursor                             hintCursor
	group                              *hintPage
	livePacks                          map[string]bool
	prefetched                         map[string]*cachedFile
	batchChunks                        map[string]string
	fileWrites                         []any
	db                                 *sql.DB
	tx                                 *sql.Tx
	known, lookup, save, add, bulk     *sql.Stmt
	legacyLookup, pageLookup, pageSave *sql.Stmt
	// A small complete set can answer both hits and misses in memory.
	// Never treat a partial set as authoritative.
	small                                     map[[32]byte]struct{}
	residentLimit                             int
	probes                                    int
	cold                                      bool
	catchUp                                   func() error
	deferredIndexes                           int
	unsavedPacks, unsavedChunks, unsavedFiles int
	lastCheckpoint                            time.Time
	denseHints                                bool
}

func cacheURI(file, query string) string {
	// SQLite expects a drive URL such as file:///C:/Users/... on Windows.
	uriPath := filepath.ToSlash(file)
	if filepath.VolumeName(file) != "" && !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	return (&url.URL{Scheme: "file", Path: uriPath, RawQuery: query}).String()
}

// CachedChunkPacks returns untrusted pack hints from the backup cache. A
// restore must authenticate the corresponding remote indexes and packs before
// using them. Missing or damaged local cache data should trigger a remote scan.
func CachedChunkPacks(ctx context.Context, cacheDir string, v *vault.Vault, chunks []string) (map[string]string, error) {
	result := make(map[string]string, len(chunks))
	if len(chunks) == 0 {
		return result, nil
	}
	file := filepath.Join(cacheDir, "repo-"+v.ID("cache-dir", []byte(v.Fingerprint())), "index.db")
	if err := checkCacheIndexForRead(filepath.Dir(file), file); err != nil {
		return nil, err
	}
	info, err := os.Lstat(file)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("cache index is not a regular file")
	}
	dsn := cacheURI(file, "mode=ro&_pragma=temp_store(MEMORY)")
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	// A single read transaction avoids a filesystem lock cycle per hint.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c := cache{tx: tx, textIndex: true}
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='packed' AND type='table')").Scan(&c.packed); err != nil {
		return nil, err
	}
	return c.chunkPacks(ctx, chunks, result)
}

func (c *cache) chunkPacks(ctx context.Context, chunks []string, result map[string]string) (map[string]string, error) {
	for batch := range slices.Chunk(chunks, 256) {
		args := make([]any, 0, len(batch))
		for _, id := range batch {
			if result[id] == "" {
				args = append(args, id)
			}
		}
		if len(args) == 0 {
			continue
		}
		if err := c.lookupPacks(ctx, args, result); err != nil {
			return nil, err
		}
		for _, id := range batch {
			if result[id] == "" {
				return nil, sql.ErrNoRows
			}
		}
	}
	return result, nil
}

// A prefetch can contain misses. Its caller decides whether these mean
// new content (during the scan) or a missing reference (at publication).
func loadChunkPacks(ctx context.Context, tx *sql.Tx, args []any, result map[string]string) error {
	rows, err := tx.QueryContext(ctx, "SELECT id, MIN(pack) FROM chunks WHERE id IN ("+placeholders(len(args))+") GROUP BY id", args...)
	if err != nil {
		return err
	}
	return scanLocations(rows, result)
}

func placeholders(n int) string { return strings.Repeat("?,", n-1) + "?" }

var ErrCacheBusy = errors.New("local deduplication cache is in use; wait for the active backup to finish and retry")
var errCacheOpen = errors.New("cannot open the local deduplication cache or its temporary files; check the agent's cache directory permissions")

func openCache(ctx context.Context, s store.Store, v *vault.Vault, opt model.Options, stats *model.Stats) (_ *cache, err error) {
	return openBackupCache(ctx, s, v, opt, stats, false)
}

func cacheError(ctx context.Context, err error) error {
	var cause *sqlite.Error
	if !errors.As(err, &cause) {
		return err
	}
	switch cause.Code() & 255 {
	case 5: // SQLITE_BUSY
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrCacheBusy
	case 14: // SQLITE_CANTOPEN, including an auxiliary file during a scan.
		if !errors.Is(err, errCacheOpen) {
			return fmt.Errorf("%w: %w", errCacheOpen, err)
		}
	}
	return err
}

func openBackupCache(ctx context.Context, s store.Store, v *vault.Vault, opt model.Options, stats *model.Stats, allowDeferred bool) (_ *cache, err error) {
	defer func() { err = cacheError(ctx, err) }()
	dir := filepath.Join(opt.CacheDir, "repo-"+v.ID("cache-dir", []byte(v.Fingerprint())))
	if e := checkCacheDirBeforeCreate(dir); e != nil {
		return nil, e
	}
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	path := filepath.Join(dir, "index.db")
	if e := prepareCacheIndex(dir, path); e != nil {
		return nil, e
	}
	// Reserve the writer before reading any hints. A deferred transaction
	// cannot wait its way out of a stale WAL snapshot on the first write.
	db, e := sql.Open("sqlite", cacheURI(path, "_pragma=busy_timeout(3000)&_txlock=immediate"))
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	memory := parallel.MemoryBudget()
	c := &cache{streamFiles: allowDeferred && opt.StreamManifest, member: membership{vault: v}, db: db, residentLimit: residentLimit(memory), promotion: pagePromotion{dir: dir}}
	if opt.Debug != nil || opt.Timings != nil {
		c.timing = &cacheTiming{}
	}
	if e = c.tuneCache(ctx, db, time.Now(), memory); e != nil {
		db.Close()
		return nil, e
	}
	if _, e = db.ExecContext(ctx, `
 PRAGMA journal_mode=WAL;`+packedSchema+`
 CREATE TABLE IF NOT EXISTS page_placement(id TEXT PRIMARY KEY,data BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS membership(part INTEGER PRIMARY KEY,generation TEXT NOT NULL,data BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS hint_deltas(id TEXT PRIMARY KEY, entry BLOB NOT NULL,saved INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS hint_delta_age ON hint_deltas(saved);
 CREATE TABLE IF NOT EXISTS change_index(id TEXT PRIMARY KEY, data BLOB NOT NULL) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS change_pages(job TEXT NOT NULL,part INTEGER NOT NULL,data BLOB NOT NULL,PRIMARY KEY(job,part)) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS packs(id TEXT PRIMARY KEY) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS chunks(id TEXT NOT NULL, pack TEXT NOT NULL, PRIMARY KEY(id,pack)) WITHOUT ROWID;
 CREATE INDEX IF NOT EXISTS chunk_pack ON chunks(pack);
 CREATE TABLE IF NOT EXISTS files(id TEXT PRIMARY KEY NOT NULL, entry BLOB NOT NULL);`); e != nil {
		db.Close()
		return nil, e
	}
	// Local file hints are disposable. Expire old rows in bounded batches.
	// Existing databases acquire the column without rewriting their entries.
	var migrated int
	if e = db.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('files') WHERE name='saved'").Scan(&migrated); e == nil && migrated == 0 {
		_, e = db.ExecContext(ctx, "ALTER TABLE files ADD COLUMN saved INTEGER NOT NULL DEFAULT 0")
	}
	if e == nil {
		_, e = db.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS files_age ON files(saved)")
	}
	// Keep wide encrypted pages out of the B-tree used for key comparisons.
	// Older WITHOUT ROWID caches stay readable without a full table rebuild.
	if e == nil {
		e = db.QueryRowContext(ctx, "SELECT wr FROM pragma_table_list WHERE schema='main' AND name='files'").Scan(&c.separatePages)
	}
	if e == nil && c.separatePages {
		_, e = db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS file_pages(id TEXT PRIMARY KEY NOT NULL,entry BLOB NOT NULL,saved INTEGER NOT NULL); CREATE INDEX IF NOT EXISTS file_pages_age ON file_pages(saved)")
	}
	// A batch of file hints can spill SQLite's statement journal into
	// /var/tmp, even though the agent can open its private cache and WAL.
	// Keep scratch space for the bounded queries in memory. Do this after
	// migrations so a legacy index rebuild can still use an external sort.
	if e == nil {
		_, e = db.ExecContext(ctx, "PRAGMA temp_store=MEMORY")
	}
	if e != nil {
		db.Close()
		return nil, e
	}
	if e = c.begin(ctx); e != nil {
		c.close()
		return nil, e
	}
	if e = c.tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM hint_deltas)").Scan(&c.hasDeltas); e != nil {
		c.close()
		return nil, e
	}
	if e = c.sync(ctx, s, v, stats, opt, allowDeferred); e != nil {
		c.close()
		return nil, e
	}
	if e = c.tx.QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM files)").Scan(&c.cold); e != nil {
		c.close()
		return nil, e
	}
	if c.separatePages {
		if e = c.tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM files WHERE id>='g1:'),NOT EXISTS(SELECT 1 FROM file_pages) AND ?", c.cold).Scan(&c.oldPages, &c.cold); e != nil {
			c.close()
			return nil, e
		}
	}
	// Only probe for compact pages on caches that contain them.
	if !c.cold {
		query := "SELECT EXISTS(SELECT 1 FROM files WHERE id>='g3:' AND id<'g4:')"
		if c.separatePages {
			query += " OR EXISTS(SELECT 1 FROM file_pages WHERE id>='g3:' AND id<'g4:')"
		}
		if e = c.tx.QueryRowContext(ctx, query).Scan(&c.compactHints); e != nil {
			c.close()
			return nil, e
		}
	}
	// All individual file hints are keyed by lowercase hex IDs. Find
	// whether any exist with a bounded index seek, even on huge trees.
	// Avoid randomly probing for legacy entries in page-only caches.
	if !c.cold {
		if e = c.tx.QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM files WHERE id < 'g1:')").Scan(&c.noLegacyHints); e != nil {
			c.close()
			return nil, e
		}
	}
	return c, nil
}

func (c *cache) begin(ctx context.Context) error {
	var e error
	c.tx, e = c.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	if c.separatePages {
		c.pageLookup, e = c.tx.PrepareContext(ctx, "SELECT CASE WHEN length(entry)<=? THEN entry END FROM file_pages WHERE id=?")
		if e != nil {
			return e
		}
		c.pageSave, e = c.tx.PrepareContext(ctx, "INSERT OR REPLACE INTO file_pages(id,entry,saved) VALUES(?,?,unixepoch())")
		if e != nil {
			return e
		}
	}
	// Once the sparse index overflows, avoid a second query per page.
	// Missing and malformed overlays must remain distinguishable.
	const fields = `SELECT CASE WHEN length(p.entry)<=? THEN p.entry END,
       d.id IS NOT NULL, CASE WHEN length(d.entry)<=? THEN d.entry END FROM `
	const join = ` p LEFT JOIN hint_deltas d ON d.id=p.id WHERE p.id=?`
	lookup := fields + "files" + join
	if c.separatePages {
		lookup = fields + "file_pages" + join
	}
	c.joinedPage, e = c.tx.PrepareContext(ctx, lookup)
	if e != nil {
		return e
	}
	c.denseHints = false
	c.lastCheckpoint = time.Now()
	for _, p := range []struct {
		ptr **sql.Stmt
		q   string
	}{
		{&c.denseInsert, packedValues(chunkBatch)},
		{&c.denseHas, "SELECT 1 FROM packed WHERE id=unhex(?) LIMIT 1"},
		{&c.deltaLookup, "SELECT CASE WHEN length(entry)<=? THEN entry END FROM hint_deltas WHERE id=?"},
		{&c.deltaSave, "INSERT OR REPLACE INTO hint_deltas(id,entry,saved) VALUES(?,?,unixepoch())"},
		{&c.legacyLookup, "SELECT CASE WHEN length(entry)<=? THEN entry END FROM files WHERE id=?"},
		{&c.known, "SELECT 1 FROM chunks WHERE id=? LIMIT 1"},
		{&c.lookup, "SELECT entry FROM files WHERE id=?"},
		{&c.save, "INSERT OR REPLACE INTO files(id,entry,saved) VALUES(?,?,unixepoch())"},
		{&c.add, "INSERT OR IGNORE INTO chunks(id,pack) VALUES(?,?)"},
		{&c.bulk, chunkInsert(chunkBatch)},
	} {
		*p.ptr, e = c.tx.PrepareContext(ctx, p.q)
		if e != nil {
			return e
		}
	}
	return nil
}

// Keep the cost of an interrupted index import bounded. A fresh transaction
// must re-prepare the statements closed by Commit. No snapshot, file-change
// baseline or retention state is published here.
const checkpointPacks = 32
const checkpointChunks = 256 << 10
const checkpointInterval = 30 * time.Second

// Rewriting randomly distributed SQLite pages on every small batch can
// dominate the cost of a fast, dense import. Keep frequent checkpoints
// for sparse packs and slow stores, with a bound on dense transactions.
func (c *cache) checkpointDue() bool {
	return c.unsavedChunks >= checkpointChunks ||
		(c.unsavedPacks >= checkpointPacks && c.unsavedChunks <= 4096) ||
		time.Since(c.lastCheckpoint) >= checkpointInterval
}

func (c *cache) checkpoint(ctx context.Context) error {
	if c.unsavedPacks == 0 && c.unsavedFiles == 0 {
		return nil
	}
	if p := c.timing; p != nil {
		p.checkpoints++
		start := time.Now()
		defer func() { p.checkpoint += time.Since(start) }()
	}
	// An interrupted backup still gets the file stamps. Keep the bounded
	// window in memory so indexing can fill in verified pack references
	// after this transaction commits, even across a checkpoint.
	for i := range c.staged {
		if err := c.persistHint(ctx, &c.staged[i], true); err != nil {
			return err
		}
	}
	if err := c.flushDense(ctx); err != nil {
		return err
	}
	if err := c.tx.Commit(); err != nil {
		return cacheError(ctx, err)
	}
	c.sortedInsert = nil
	c.unsavedPacks, c.unsavedChunks, c.unsavedFiles = 0, 0, 0
	if !time.Now().Before(c.nextTuning) {
		if err := c.tuneCache(ctx, c.db, time.Now(), parallel.MemoryBudget()); err != nil {
			return cacheError(ctx, err)
		}
	}
	return cacheError(ctx, c.begin(ctx))
}

func (c *cache) close() {
	if c.tx != nil {
		_ = c.tx.Rollback()
	}
	_ = c.db.Close()
}

// Use no more than one sixteenth of estimated memory for the index.
func residentLimit(memory uint64) int {
	return int(min(uint64(1<<20), memory/16/80))
}

func compactID(id string) (key [32]byte, ok bool) {
	if len(id) != 64 || strings.ToLower(id) != id {
		return key, false
	}
	_, err := hex.Decode(key[:], []byte(id))
	return key, err == nil
}

func (c *cache) warmIndex(ctx context.Context) error {
	if c.packed {
		return nil
	}
	// Count before allocating. Do not warm a large database for short jobs.
	var count int
	limit := c.residentLimit
	if c.probes < 32768 {
		limit = min(limit, 32768)
	}
	if err := c.tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM (SELECT 1 FROM chunks LIMIT ?)", limit+1).Scan(&count); err != nil {
		return err
	}
	if count > limit {
		return nil
	}
	rows, err := c.tx.QueryContext(ctx, "SELECT DISTINCT id FROM chunks")
	if err != nil {
		return err
	}
	defer rows.Close()
	ids := make(map[[32]byte]struct{}, count)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		key, ok := compactID(id)
		if !ok {
			return nil
		}
		ids[key] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	c.small = ids
	return nil
}

func (c *cache) has(ctx context.Context, id string) (bool, error) {
	if pack, ok := c.batchChunks[id]; ok {
		return pack != "", nil
	}
	c.probes++
	if c.small == nil && len(c.filter.words) == 0 && (c.probes == 2048 || c.probes == 32768) {
		if err := c.warmIndex(ctx); err != nil {
			return false, err
		}
	}
	if c.small != nil {
		if key, ok := compactID(id); ok {
			_, found := c.small[key]
			return found, nil
		}
	}
	if c.absent(ctx, id) {
		return false, nil
	}
	var one int
	if c.packed {
		if c.sortedPending && c.denseStage.find(id) != "" {
			return true, ctx.Err()
		}
		e := c.denseHas.QueryRowContext(ctx, id).Scan(&one)
		if !errors.Is(e, sql.ErrNoRows) {
			return e == nil, e
		}
		if !c.textIndex {
			return false, nil
		}
	}
	e := c.known.QueryRowContext(ctx, id).Scan(&one)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	return e == nil, e
}
func (c *cache) register(ctx context.Context, id string, index map[string]int64) error {
	if err := c.registerIndex(ctx, id, index); err != nil {
		return err
	}
	// The upload and its readback succeeded, as did local registration.
	// Importing unrelated remote indexes should never populate this window.
	c.recent.remember(id, index)
	return nil
}

func (c *cache) registerIndex(ctx context.Context, id string, index map[string]int64) error {
	if p := c.timing; p != nil {
		p.packs++
		p.chunks += int64(len(index))
		start := time.Now()
		defer func() { p.registration += time.Since(start) }()
	}
	dense := len(index) >= 512
	if dense {
		if err := c.registerDense(ctx, id, index); err != nil {
			return err
		}
	} else if len(index) < 16 {
		for chunk := range index {
			if _, err := c.add.ExecContext(ctx, chunk, id); err != nil {
				return err
			}
		}
	} else {
		args := make([]any, 1, chunkBatch+1)
		args[0] = id
		for chunk := range index {
			args = append(args, chunk)
			if len(args) == cap(args) {
				if err := c.addBatch(ctx, args); err != nil {
					return err
				}
				args = args[:1]
			}
		}
		if len(args) > 1 {
			if err := c.addBatch(ctx, args); err != nil {
				return err
			}
		}
	}
	if c.batchChunks != nil {
		for chunk := range index {
			if pack, ok := c.batchChunks[chunk]; ok && (pack == "" || id < pack) {
				c.batchChunks[chunk] = id
			}
		}
	}
	c.extendFilter(index)
	c.updateMembership(index)
	if !dense {
		c.textIndex = true
		if _, err := c.tx.ExecContext(ctx, "INSERT OR IGNORE INTO packs(id) VALUES(?)", id); err != nil {
			return err
		}
	}
	if c.livePacks != nil {
		c.livePacks[id] = true
	}
	c.unsavedPacks++
	c.unsavedChunks += len(index)
	if c.checkpointDue() {
		return c.checkpoint(ctx)
	}
	return nil
}

const chunkBatch = 128

// SQLite binds the pack identifier once for the entire batch.
func chunkInsert(n int) string {
	return "INSERT OR IGNORE INTO chunks(pack,id) VALUES " + strings.TrimSuffix(strings.Repeat("(?1,?),", n), ",")
}

func (c *cache) addBatch(ctx context.Context, args []any) error {
	if len(args) == chunkBatch+1 {
		_, err := c.bulk.ExecContext(ctx, args...)
		return err
	}
	_, err := c.tx.ExecContext(ctx, chunkInsert(len(args)-1), args...)
	return err
}

func (c *cache) sync(ctx context.Context, s store.Store, v *vault.Vault, stats *model.Stats, opt model.Options, allowDeferred bool) error {
	workers, debug, report := opt.Workers, opt.Debug, opt.CacheProgress
	var packs, indexes []string
	prefixes := []string{"packs/", "indexes/"}
	e := parallel.Each(ctx, workers, len(prefixes), func(ctx context.Context, i int) ([]string, error) {
		return s.List(ctx, prefixes[i])
	}, func(i int, keys []string) error {
		if i == 0 {
			packs = keys
		} else {
			indexes = keys
		}
		return nil
	})
	if e != nil {
		return e
	}
	if debug != nil {
		debug(fmt.Sprintf("Remote cache index: %d packs, %d indexes", len(packs), len(indexes)))
	}
	remote := map[string]bool{}
	for _, p := range packs {
		id := strings.TrimPrefix(p, "packs/")
		if !validID(id) {
			return fmt.Errorf("invalid pack key %q", p)
		}
		remote[id] = false
	}
	for _, key := range indexes {
		id := strings.TrimPrefix(key, "indexes/")
		if _, ok := remote[id]; !ok {
			return fmt.Errorf("pack missing for %s", key)
		}
		remote[id] = true
	}
	rows, e := c.tx.QueryContext(ctx, "SELECT id,0 FROM packs UNION ALL SELECT pack,1 FROM pack_keys")
	if e != nil {
		return e
	}
	cached := map[string]bool{}
	for rows.Next() {
		var id string
		var dense bool
		if e = rows.Scan(&id, &dense); e != nil {
			rows.Close()
			return e
		}
		if dense {
			c.packed = true
		} else {
			c.textIndex = true
		}
		cached[id] = true
	}
	if e = rows.Err(); e != nil {
		rows.Close()
		return e
	}
	if e = rows.Close(); e != nil {
		return e
	}
	if len(cached) == 0 {
		c.small = make(map[[32]byte]struct{})
	}
	c.livePacks = make(map[string]bool, len(cached))
	var stale []string
	for id := range cached {
		indexed, exists := remote[id]
		if indexed {
			c.livePacks[id] = true
		}
		if !exists {
			stale = append(stale, id)
		}
	}
	if len(stale) > 0 {
		if len(remote) == 0 {
			// A valid recovery envelope can outlive every object it protects.
			// Preserve the local index if the entire backup history vanished.
			commits, err := s.List(ctx, "commits/")
			if err != nil {
				return err
			}
			if len(commits) == 0 {
				return fmt.Errorf("repository lists no restore points or data packs but the local cache records %d packs. Cache preserved. Check the destination and run sovrel verify --full before retrying", len(stale))
			}
		}
		// A near-total rotation can leave millions of random chunk keys
		// to delete but only a handful of indexes to reload. Bound the
		// extra reads and authenticate all surviving indexes again.
		rebuild := len(stale) >= 1024 && len(remote) > 0 && len(remote) <= deferIndexThreshold
		if err := c.retirePacks(ctx, stale, rebuild, opt.CacheCleanupProgress); err != nil {
			return err
		}
		if rebuild {
			clear(cached)
			clear(c.livePacks)
			c.packed, c.textIndex = false, false
			c.small = make(map[[32]byte]struct{})
		}
	}
	// A small file job can write and verify its own content without importing
	// thousands of unrelated indexes first. Still reconcile both listings,
	// purge missing packs and repair missing remote indexes before any reuse.
	// Never defer replica repair, database exports or stream captures.
	var repair, missing []string
	for id, indexed := range remote {
		if !indexed {
			repair = append(repair, id)
		} else if !cached[id] {
			missing = append(missing, id)
		}
	}
	_, replica := s.(interface {
		Ensure(context.Context, string) error
	})
	// The CLI's reconnecting transport also implements Ensure when there
	// is no replica. Treat other Ensure implementations conservatively.
	if policy, ok := s.(interface{ RequiresReplicaRepair() bool }); ok {
		replica = policy.RequiresReplicaRepair()
	}
	if allowDeferred && !replica && len(missing) > deferIndexThreshold {
		c.deferredIndexes = len(missing)
		c.catchUp = func() error {
			return c.importIndexes(ctx, s, v, stats, workers, debug, report, missing, remote)
		}
		if len(repair) == 0 {
			return nil
		}
	} else {
		repair = append(repair, missing...)
	}
	return c.importIndexes(ctx, s, v, stats, workers, debug, report, repair, remote)
}

const deferIndexThreshold = 32

func (c *cache) importIndexes(ctx context.Context, s store.Store, v *vault.Vault, stats *model.Stats, workers int, debug func(string), report func(int, int), ids []string, remote map[string]bool) error {
	type indexResult struct {
		index     map[string]int64
		metadata  int64
		verified  int64
		recovered bool
	}
	slices.Sort(ids)
	if report != nil {
		report(0, len(ids))
	}
	fetch := func(ctx context.Context, i int) (indexResult, error) {
		id := ids[i]
		if replica, ok := s.(interface {
			Ensure(context.Context, string) error
		}); ok {
			if err := replica.Ensure(ctx, "packs/"+id); err != nil {
				return indexResult{}, err
			}
			if remote[id] {
				if err := replica.Ensure(ctx, "indexes/"+id); err != nil {
					return indexResult{}, err
				}
			}
		}
		var result indexResult
		if remote[id] {
			var err error
			result.index, err = ReadIndex(ctx, s, v, id)
			return result, err
		}
		result.recovered = true
		// A previous process may have uploaded a pack and stopped before the
		// index PUT. Recover the index by reading and validating that actual pack.
		chunks, err := ReadPack(ctx, s, v, id)
		if err != nil {
			return result, err
		}
		result.index = make(map[string]int64, len(chunks))
		for k, b := range chunks {
			result.index[k] = int64(len(b))
		}
		data, err := json.Marshal(result.index)
		if err != nil {
			return result, err
		}
		enc, _, err := frame(data, "auto")
		if err != nil {
			return result, err
		}
		up, down, err := putChecked(ctx, s, v, "indexes/"+id, enc)
		result.metadata, result.verified = int64(up), int64(down)
		return result, err
	}
	completed := 0
	apply := func(i int, result indexResult) error {
		stats.MetadataBytes += result.metadata
		stats.VerifiedBytes += result.verified
		if result.recovered && debug != nil {
			debug("Recovered an index for an interrupted pack")
		}
		if err := c.registerIndex(ctx, ids[i], result.index); err != nil {
			return err
		}
		completed++
		if completed == len(ids) {
			if err := c.checkpoint(ctx); err != nil {
				return err
			}
		}
		if report != nil {
			report(completed, len(ids))
		}
		return nil
	}
	return pipelineIndexes(ctx, workers, len(ids), fetch, apply)
}

type fileStamp struct {
	Device, Inode      uint64
	Size, Mtime, Ctime int64
	Birthtime          int64 `json:",omitempty"`
}
type cachedFile struct {
	Offset int64 `json:",omitempty"`
	Stat   fileStamp
	Chunks []string
	// An interrupted run may cache the file before its change baseline
	// advances. Keep the sampled result inside the authenticated hint.
	HighEntropy bool `json:",omitempty"`
}

func (c *cache) getFile(ctx context.Context, v *vault.Vault, id string, st fileStamp) (*cachedFile, error) {
	if c.cold {
		return nil, nil
	}
	f, hit := c.prefetched[id]
	if !hit {
		var cipher []byte
		err := c.lookup.QueryRowContext(ctx, id).Scan(&cipher)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		f, err = decodeFile(v, id, cipher)
		if err != nil {
			return nil, err
		}
	}
	if f == nil {
		return nil, nil
	}
	if f.Stat != st {
		return nil, nil
	}
	if c.small == nil && len(f.Chunks) >= 16 {
		for batch := range slices.Chunk(f.Chunks, 256) {
			ids := make(map[string]bool, len(batch))
			args := make([]any, 0, len(batch))
			for _, id := range batch {
				if !ids[id] {
					ids[id] = true
					args = append(args, id)
				}
			}
			if c.packed {
				found := make(map[string]string, len(args))
				if err := c.lookupPacks(ctx, args, found); err != nil {
					return nil, err
				}
				if len(found) != len(ids) {
					return nil, nil
				}
				continue
			}
			var n int
			if err := c.tx.QueryRowContext(ctx, "SELECT COUNT(DISTINCT id) FROM chunks WHERE id IN ("+placeholders(len(args))+")", args...).Scan(&n); err != nil {
				return nil, err
			}
			if n != len(ids) {
				return nil, nil
			}
		}
		return f, nil
	}
	for _, k := range f.Chunks {
		ok, e := c.has(ctx, k)
		if e != nil || !ok {
			return nil, e
		}
	}
	return f, nil
}

func (c *cache) saveFile(ctx context.Context, v *vault.Vault, id string, f cachedFile) error {
	if c.group != nil && len(f.Chunks) <= 1 && f.Stat.Size <= c.group.maxSize() {
		c.prefetched[id] = &f
		c.group.unchanged = false
		return nil
	}
	c.noLegacyHints = false
	data, e := json.Marshal(f)
	if e != nil {
		return e
	}
	cipher, e := v.Seal("cache/"+id, data)
	if e != nil {
		return e
	}
	delete(c.prefetched, id)
	if f.Offset == 0 && c.fileWrites != nil && len(cipher) <= 8192 {
		c.fileWrites = append(c.fileWrites, id, cipher)
		return nil
	}
	if _, e = c.save.ExecContext(ctx, id, cipher); e != nil {
		return e
	}
	return c.recordHints(ctx, 1)
}

const fileHintCheckpoint = 64 << 10

// A hint-only checkpoint can prematurely commit a large, randomly keyed
// chunk transaction. Coalesce only on a fresh walk beyond the resident set.
// A sparse pass, low free space, or a failed capacity probe stays conservative.
// The time bound and the ordinary chunk and pack thresholds still apply.
func (c *cache) hintCheckpointDue(now time.Time) bool {
	if now.Sub(c.lastCheckpoint) >= checkpointInterval || c.unsavedFiles >= checkpointChunks {
		return true
	}
	if c.unsavedFiles < fileHintCheckpoint || c.denseHints {
		return false
	}
	if c.cold && len(c.filter.words) > 0 && c.unsavedChunks >= fileHintCheckpoint/2 && c.cacheBudget >= 32<<10 {
		free, err := space.Available(c.promotion.dir)
		if err == nil && free >= 4<<30 {
			c.denseHints = true
			return false
		}
	}
	return true
}

// A resumed walk may read millions of files that deduplicate entirely.
// Persist the validated hints even when no new pack needs uploading.
// getFile always checks the stamp and each referenced chunk on reuse.
func (c *cache) recordHints(ctx context.Context, n int) error {
	c.unsavedFiles += n
	if c.hintCheckpointDue(time.Now()) {
		return c.checkpoint(ctx)
	}
	return nil
}
