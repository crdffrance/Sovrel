package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/restic/chunker"

	"sovrel.local/sovrel/internal/capture"
	"sovrel.local/sovrel/internal/filemeta"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

const minChunk = 256 << 10

// Irreducible Rabin polynomial used by the v1 splitter. The cut points and
// parameters are part of the backup format's deduplication behavior.
const splitPolynomial chunker.Pol = 0x3DA3358B4DC173

type writer struct {
	prefix        *filePrefix
	live          *liveRead
	activity      resourceSample
	packBudget    int64
	layout        *pagePlacement
	slowRead      bool
	fastBatches   int
	readers       int
	nextBudget    time.Time
	changes       *changeIndex
	packNumbers   map[string]uint32
	pageBytes     int
	ctx           context.Context
	s             store.Store
	v             *vault.Vault
	cache         *cache
	opt           model.Options
	snap          model.Snapshot
	stats         model.Stats
	pending       map[string][]byte
	pendingBytes  int
	packGoal      int
	links         map[[2]uint64]linkRecord
	lastReport    time.Time
	packs         int64
	packCtx       context.Context
	cancelPacks   context.CancelFunc
	packTasks     chan repositoryTask
	waitingPages  []pendingPage
	pageHints     map[string]string
	pageResults   []chan pageResult
	packResults   chan packResult
	packWorkers   sync.WaitGroup
	verifyWorkers sync.WaitGroup
	readbacks     chan stagedUpload
	packedRatio   float64
	ratioSamples  int
	inflight      int
	queued        map[string]struct{}
}
type packResult struct {
	id    string
	index map[string]int64
	stats model.Stats
	err   error
}

// uploadTiming counts time with at least one repository write in flight, so
// parallel writes are not counted twice and idle time between writes is excluded.
type uploadTiming struct {
	store.Store
	stages  map[string]time.Duration
	mu      sync.Mutex
	active  int
	start   time.Time
	elapsed time.Duration
	sent    int64
}

func (u *uploadTiming) PutNew(ctx context.Context, key string, data []byte) error {
	u.mu.Lock()
	if u.active == 0 {
		u.start = time.Now()
	}
	u.active++
	u.mu.Unlock()

	err := u.Store.PutNew(ctx, key, data)

	u.mu.Lock()
	if err == nil && strings.HasPrefix(key, "packs/") {
		u.sent += int64(len(data))
	}
	u.active--
	if u.active == 0 {
		u.elapsed += time.Since(u.start)
	}
	u.mu.Unlock()
	return err
}

type linkRecord struct {
	Path string
	Stat fileStamp
}

func (b *writer) report(force bool) {
	b.reportWait(force, 0)
}
func (b *writer) reportWait(force bool, wait time.Duration) {
	// Do not report provisional deduplication totals or start transfer
	// sampling while we might still switch to an index import.
	if b.deferringIndexes() && b.pendingBytes > 0 {
		return
	}
	if b.opt.Progress != nil && (force || time.Since(b.lastReport) >= time.Second) {
		sample := b.stats
		sample.PackWait = wait
		sample.PendingChunks = int64(len(b.pending) + len(b.queued))
		if u, ok := b.s.(*uploadTiming); ok {
			u.mu.Lock()
			sample.UploadedBytes, sample.UploadTime = u.sent, u.elapsed
			if u.active > 0 {
				sample.UploadTime += time.Since(u.start)
			}
			u.mu.Unlock()
		}
		b.opt.Progress(sample)
		b.lastReport = time.Now()
	}
}
func (b *writer) debugf(format string, args ...any) {
	if b.opt.Debug != nil {
		b.opt.Debug(fmt.Sprintf(format, args...))
	}
}
func (b *writer) startPacks(workers int) {
	if workers == 0 {
		workers = parallel.DefaultWorkers
	}
	b.packCtx, b.cancelPacks = context.WithCancel(b.ctx)
	b.packTasks = make(chan repositoryTask)
	// Only a directly connected, request-limited S3 store can overlap stages.
	// At most four extra encoded packs, never an extra network permission.
	extra := 0
	backend := b.s
	if timed, ok := backend.(*uploadTiming); ok {
		backend = timed.Store
	}
	if hint, ok := backend.(interface{ S3Pipeline() bool }); ok && workers >= 2 && b.opt.PaceSource == nil && hint.S3Pipeline() {
		extra = max(0, min(4, workers, int(parallel.MemoryBudget()/(128<<20))-workers))
	}
	b.packResults = make(chan packResult, workers+extra)
	if extra > 0 {
		b.readbacks = make(chan stagedUpload, extra)
		for range workers {
			b.verifyWorkers.Go(func() {
				for p := range b.readbacks {
					var st model.Stats
					id, index, err := p.verify(b.packCtx, b.s, b.v, &st)
					b.packResults <- packResult{id: id, index: index, stats: st, err: err}
				}
			})
		}
	}
	b.queued = make(map[string]struct{})
	for range workers {
		b.packWorkers.Add(1)
		go func() {
			defer b.packWorkers.Done()
			for task := range b.packTasks {
				if task.pageDone != nil {
					task.pageDone <- b.publishPage(b.packCtx, task.page)
					continue
				}
				if b.readbacks != nil {
					p, e := uploadPack(b.packCtx, b.s, b.v, task.chunks, b.opt.Compression)
					if e != nil {
						b.packResults <- packResult{err: e}
					} else {
						b.readbacks <- p
					}
					continue
				}
				var st model.Stats
				id, index, err := writePack(b.packCtx, b.s, b.v, task.chunks, b.opt.Compression, &st)
				b.packResults <- packResult{id: id, index: index, stats: st, err: err}
			}
		}()
	}
}
func (b *writer) stopPacks() {
	if b.cancelPacks != nil {
		b.cancelPacks()
		close(b.packTasks)
		b.packWorkers.Wait()
		if b.readbacks != nil {
			close(b.readbacks)
			b.verifyWorkers.Wait()
		}
	}
}
func (b *writer) collectPack() error {
	// Source processing may have finished within one sampling interval.
	// Publish its counters before blocking on a slow upload or verification.
	b.report(true)
	// Keep sampling on the writer goroutine while workers compress, upload
	// or read back a pack. Never interpolate unconfirmed bytes.
	var ticks <-chan time.Time
	var start time.Time
	if b.opt.Progress != nil {
		start = time.Now()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		select {
		case result := <-b.packResults:
			return b.registerPack(result)
		case <-b.ctx.Done():
			return b.ctx.Err()
		case <-ticks:
			b.reportWait(true, time.Since(start))
		}
	}
}
func (b *writer) collectReady() error {
	for b.inflight > 0 {
		select {
		case result := <-b.packResults:
			// Use the same registration path for completed packs, even when
			// they finish before the source scanner needs to wait for one.
			if err := b.registerPack(result); err != nil {
				return err
			}
		default:
			return nil
		}
	}
	return nil
}

// A very slow large file may take minutes per pack. Bound the
// uncommitted tail without forcing extra transactions on fast trees.
func (b *writer) shouldCheckpointPack(age time.Duration) bool {
	if b.cache.unsavedPacks == 0 {
		return false
	}
	large := b.stats.FileSize >= 4*targetPack
	return b.packs == 1 && age >= time.Second && (large || b.cache.unsavedFiles >= entriesPerPage) ||
		large && age >= 10*time.Second && b.cache.unsavedChunks <= 4096
}

func (b *writer) registerPack(result packResult) error {
	b.inflight--
	// A conditional create can find an identical pack outside the local
	// cache. Count reuse only after writePack verified both readbacks.
	if result.stats.UploadedBytes > 0 {
		b.stats.SavedBytes += result.stats.SavedBytes
		if b.readbacks != nil && result.stats.UploadedBytes+result.stats.SavedBytes >= targetPack/2 {
			ratio := float64(result.stats.UploadedBytes) / float64(result.stats.UploadedBytes+result.stats.SavedBytes)
			if b.ratioSamples == 0 {
				b.packedRatio = ratio
			} else {
				b.packedRatio = .75*b.packedRatio + .25*ratio
			}
			b.ratioSamples++
		}
	}
	b.stats.UploadedBytes += result.stats.UploadedBytes
	b.stats.MetadataBytes += result.stats.MetadataBytes
	b.stats.VerifiedBytes += result.stats.VerifiedBytes
	if result.err != nil {
		return result.err
	}
	if err := b.cache.register(b.ctx, result.id, result.index); err != nil {
		return err
	}
	for key, size := range result.index {
		b.stats.PendingPackBytes -= size
		if result.stats.UploadedBytes == 0 {
			b.stats.NewBytes -= size
			b.stats.ReusedBytes += size
		}
		delete(b.queued, key)
	}
	b.packs++
	// Give an interrupted first upload a usable checkpoint as soon as
	// there is a substantial verified group. Subsequent commits retain
	// the normal time and size budget. Never commit a change baseline here.
	if b.shouldCheckpointPack(time.Since(b.cache.lastCheckpoint)) {
		if err := b.cache.checkpoint(b.ctx); err != nil {
			return err
		}
	}
	if b.packs == 1 || b.packs%16 == 0 {
		packSuffix, chunkSuffix := "s", "s"
		if b.packs == 1 {
			packSuffix = ""
		}
		if len(result.index) == 1 {
			chunkSuffix = ""
		}
		b.debugf("Verified %d pack%s; latest pack has %d chunk%s; uploaded %d bytes, verified %d bytes", b.packs, packSuffix, len(result.index), chunkSuffix, b.stats.UploadedBytes, b.stats.VerifiedBytes)
	}
	b.report(false)
	return nil
}

// A tiny file job may avoid a large backlog of repository-wide index reads.
// Unknown chunks stay in the normal authenticated write/readback pipeline.
// Bound the possible redundant data even if files change during the walk.
const smallBackupBytes = 1 << 20
const smallBackupEntries = 128

func (b *writer) deferringIndexes() bool {
	return b.cache != nil && b.cache.catchUp != nil
}

// Resolve pending misses against newly authenticated indexes before any pack
// or page can be queued. Repeated occurrences were already counted as reuse.
func (b *writer) syncPending() error {
	if !b.deferringIndexes() {
		return nil
	}
	if err := b.cache.catchUp(); err != nil {
		return fmt.Errorf("synchronize repository indexes: %w", err)
	}
	b.cache.catchUp = nil
	for id, data := range b.pending {
		known, err := b.cache.has(b.ctx, id)
		if err != nil {
			return err
		}
		if known {
			delete(b.pending, id)
			b.pendingBytes -= len(data)
			b.stats.PendingPackBytes -= int64(len(data))
			b.stats.NewBytes -= int64(len(data))
			b.stats.ReusedBytes += int64(len(data))
		}
	}
	return nil
}

func (b *writer) flush() error {
	if len(b.pending) == 0 {
		return nil
	}
	if err := b.syncPending(); err != nil {
		return err
	}
	if len(b.pending) == 0 {
		return nil
	}
	if err := b.collectReady(); err != nil {
		return err
	}
	for b.inflight > 0 && (b.inflight >= cap(b.packResults) || b.packBudget > 0 && b.stats.PendingPackBytes > b.packBudget) {
		if err := b.collectPack(); err != nil {
			return err
		}
	}
	if err := b.checkLiveRead(true); err != nil {
		return err
	}
	for key := range b.pending {
		b.queued[key] = struct{}{}
	}
	select {
	case b.packTasks <- repositoryTask{chunks: b.pending}:
		b.inflight++
	case <-b.ctx.Done():
		return b.ctx.Err()
	}
	if b.live != nil {
		b.live.staged = b.live.staged[:0]
	}
	b.pending = map[string][]byte{}
	b.pendingBytes = 0
	b.packGoal = 0
	b.report(false)
	return nil
}
func (b *writer) chunk(data []byte, owned bool) (string, error) {
	if b.opt.PaceSource != nil {
		if err := b.opt.PaceSource(b.ctx, len(data)); err != nil {
			return "", err
		}
	}
	id := b.v.ID("chunk", data)
	return b.acceptChunk(data, owned, id)
}
func (b *writer) acceptChunk(data []byte, owned bool, id string) (string, error) {
	if e := b.ctx.Err(); e != nil {
		return "", e
	}
	if e := b.collectReady(); e != nil {
		return "", e
	}
	if err := b.checkLiveRead(false); err != nil {
		return "", err
	}
	if b.changes != nil {
		b.changes.sample(data)
	}
	if len(data) > smallFileLimit {
		b.sampleResources()
	}
	b.stats.ReadBytes += int64(len(data))
	b.stats.ProcessedBytes += int64(len(data))
	_, found := b.pending[id]
	if !found {
		_, found = b.queued[id]
	}
	if !found {
		var e error
		found, e = b.cache.has(b.ctx, id)
		if e != nil {
			return "", e
		}
	}
	if found {
		b.stats.ReusedBytes += int64(len(data))
		if b.opt.Dump != nil || b.stats.FileSize > 0 {
			b.report(false)
		}
		return id, nil
	}
	if !owned {
		data = append([]byte(nil), data...)
	}
	if b.live != nil {
		b.live.staged = append(b.live.staged, id)
	}
	b.pending[id] = data
	b.pendingBytes += len(data)
	b.stats.PendingPackBytes += int64(len(data))
	b.stats.NewBytes += int64(len(data))
	if b.deferringIndexes() && b.pendingBytes > smallBackupBytes {
		if err := b.syncPending(); err != nil {
			return "", err
		}
	}
	// Consult the transport once per substantial pack, never per file.
	// The full-size cap applies even if the hint misbehaves.
	if b.packGoal == 0 && b.pendingBytes >= targetPack/2 {
		b.packGoal = targetPack
		backend := b.s
		if timed, ok := backend.(*uploadTiming); ok {
			backend = timed.Store
		}
		if hint, ok := backend.(interface{ S3ShortPacks() bool }); ok && hint.S3ShortPacks() {
			b.packGoal = targetPack / 2
			// Compression can already bring a full pack below the wire target.
			// Keep retry backoff authoritative even after a run of compressible data.
			if b.ratioSamples >= 3 && b.packedRatio <= 0.45 {
				if hint, ok := backend.(interface{ S3Pipeline() bool }); ok && hint.S3Pipeline() {
					b.packGoal = targetPack
				}
			}
		}
	}
	if (b.packGoal > 0 && b.pendingBytes >= b.packGoal) || len(b.pending) >= maxItems {
		if e := b.flush(); e != nil {
			return "", e
		}
	}
	b.report(false)
	return id, nil
}

func newSplitter(r io.Reader) *chunker.Chunker {
	return chunker.New(r, splitPolynomial, chunker.WithBoundaries(minChunk, maxChunk), chunker.WithAverageBits(19))
}
func (b *writer) read(r io.Reader, size int64) (ids []string, count int64, err error) {
	if size >= 0 && size <= minChunk {
		data := make([]byte, size+1)
		n, e := io.ReadFull(r, data)
		if e != nil && e != io.EOF && e != io.ErrUnexpectedEOF {
			return nil, 0, e
		}
		data = data[:n]
		if int64(len(data)) != size {
			return nil, 0, errSourceChanged
		}
		if len(data) == 0 {
			return nil, 0, nil
		}
		id, e := b.chunk(data, true)
		return []string{id}, int64(len(data)), e
	}
	if size < 0 && b.opt.SQLChunks != nil {
		if len(*b.opt.SQLChunks) > 0 {
			return b.readPreparedSQL(r, *b.opt.SQLChunks)
		}
		return b.readStagedSQL(r)
	}
	// Only ordinary, unpaced large files can read ahead. The outer caller
	// retains its bounded reader, end-of-file check and final identity check.
	if size >= 4*targetPack && b.opt.PaceSource == nil && b.cache != nil && b.cache.batchChunks == nil && b.readConcurrency() > 1 {
		return b.readLarge(r)
	}
	if b.prefix != nil {
		ids, count = b.prefix.chunks, b.prefix.offset
	}
	splitter := newSplitter(r)
	var scratch []byte
	for {
		c, e := splitter.Next(scratch)
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return nil, count, e
		}
		id, e := b.chunk(c.Data, false)
		if e != nil {
			return nil, count, e
		}
		ids = append(ids, id)
		count += int64(len(c.Data))
		if err := b.checkpointPrefix(ids, count); err != nil {
			return nil, count, err
		}
		scratch = c.Data[:0]
	}
	return ids, count, nil
}

func openChecked(ctx context.Context, i sourceItem, stat fileStamp) (*os.File, error) {
	// O_NOFOLLOW rejects a symlink substitution between Lstat and open, and
	// NONBLOCK avoids getting stuck on a FIFO substituted for a regular file.
	f, e := retrySourceLock(ctx, func() (*os.File, error) {
		return i.openForRead()
	})
	if e != nil {
		return nil, sourceFilesystemError(e)
	}

	opened, e := f.Stat()
	if e != nil {
		f.Close()
		return nil, sourceFilesystemError(e)
	}
	mode := opened.Mode()
	if (!mode.IsRegular() && !(i.Cloud && mode.Type() == os.ModeIrregular)) || !os.SameFile(i.Info, opened) || stamp(opened) != stat {
		f.Close()
		return nil, errSourceChanged
	}
	return f, nil
}
func checkRead(i sourceItem, f *os.File, stat fileStamp, n int64) error {
	if n != i.Entry.Size {
		return errSourceChanged
	}
	return checkIdentity(i, f, stat)
}
func checkIdentity(i sourceItem, f *os.File, stat fileStamp) error {
	end, e := f.Stat()
	if e != nil {
		return sourceFilesystemError(e)
	}
	atPath, e := i.statAfterRead()
	if e != nil {
		return sourceFilesystemError(e)
	}
	mode := atPath.Mode()
	if (!mode.IsRegular() && !(i.Cloud && mode.Type() == os.ModeIrregular)) || !os.SameFile(i.Info, end) || !os.SameFile(i.Info, atPath) || stamp(end) != stat || stamp(atPath) != stat {
		return errSourceChanged
	}
	return nil
}
func (b *writer) regular(i sourceItem) (model.Entry, error) {
	entry := i.Entry
	b.stats.CurrentPath = entry.Path
	// Do not lock the progress sink for every tiny cached entry. The
	// ordinary time limit still applies, as do all identity checks below.
	b.report(i.cacheKey == "" || !b.opt.BatchProgress || b.stats.Files%smallBatchSize == 0)
	large := entry.Size >= 256<<20
	if large {
		b.debugf("Processing large file %q (%d bytes)", entry.Path, entry.Size)
	}
	stat := stamp(i.Info)
	linkID := [2]uint64{stat.Device, stat.Inode}
	if hardlinkCount(i.Info) > 1 && stat.Inode != 0 {
		if prior, ok := b.links[linkID]; ok && prior.Stat == stat {
			entry.Kind = "hardlink"
			entry.Target = prior.Path
			b.stats.ReusedBytes += entry.Size
			b.stats.ProcessedBytes += entry.Size
			if large {
				b.debugf("Reused hard link %q", entry.Path)
			}
			return entry, nil
		}
	}
	id := i.cacheKey
	if id == "" {
		id = b.v.ID("cache-path", []byte(b.opt.Host+"\x00"+filepath.Clean(i.Abs)))
	}
	if i.Archive != nil {
		id = b.v.ID("sql-archive-cache-v1", []byte(id+"\x00"+i.Archive.Scope))
	}
	if !i.Cautious && stat.Inode != 0 {
		if reused, e := b.reuseCachedFile(&entry, id, stat, large); reused || e != nil {
			return entry, e
		}
	}
	f, e := openChecked(b.ctx, i, stat)
	if e != nil {
		return entry, e
	}
	defer f.Close()
	cacheStat := stat
	var multipleLinks bool
	if !i.Cautious && stat.Inode == 0 {
		var release func()
		cacheStat, multipleLinks, release = openedFileCacheStamp(f, i.Frozen, stat)
		var reused bool
		if cacheStat.Inode != 0 {
			// NTFS link counts and IDs are available from the guarded handle,
			// not from directory enumeration. Never infer links from equal content.
			key := [2]uint64{cacheStat.Device, cacheStat.Inode}
			if prior, ok := b.links[key]; multipleLinks && ok && prior.Stat == cacheStat {
				entry.Kind, entry.Target = "hardlink", prior.Path
				b.stats.ReusedBytes += entry.Size
				b.stats.ProcessedBytes += entry.Size
				reused = true
			} else {
				reused, e = b.reuseCachedFile(&entry, id, cacheStat, large)
				if reused && e == nil && multipleLinks {
					b.links[key] = linkRecord{entry.Path, cacheStat}
				}
			}
		}
		if release != nil {
			release()
		}
		if reused || e != nil {
			return entry, e
		}
	}
	if i.Archive != nil && i.Archive.ValidateStream == nil {
		if e := i.Archive.Validate(b.ctx, f); e != nil {
			return entry, e
		}
	}
	if entry.Size >= 4*targetPack {
		b.stats.FileStart, b.stats.FileSize = b.stats.ProcessedBytes, entry.Size
		defer func() { b.stats.FileStart, b.stats.FileSize = 0, 0 }()
		b.report(false)
	}
	// Do not chase an actively growing file indefinitely. One extra
	// byte suffices to detect an append, even before the final stat.
	if entry.Size >= targetPack && !i.Frozen && !i.Cloud && i.Archive == nil {
		b.live = &liveRead{item: i, file: f, original: stat, next: b.stats.ReadBytes + targetPack/2, until: time.Now().Add(time.Second)}
		defer func() { b.live = nil }()
	}
	remain := entry.Size
	if large && !i.Cautious && !i.Cloud && i.Archive == nil && cacheStat.Inode != 0 && cacheStat.Ctime != 0 {
		defer func() { b.prefix = nil }()
		if e = b.beginPrefix(f, id, cacheStat); e != nil {
			return entry, e
		}
		remain -= b.prefix.offset
	}
	reader := io.LimitReader(sourceReader{ctx: b.ctx, file: f}, remain+1)
	var chunks []string
	var n int64
	if i.Archive != nil && i.Archive.ValidateStream != nil {
		chunks, n, e = b.readValidatedLog(reader, *i.Archive)
	} else {
		chunks, n, e = b.read(reader, entry.Size)
	}
	if e == nil {
		e = checkRead(i, f, stat, n)
	}
	if e != nil {
		if b.live != nil {
			b.rejectLiveRead()
		}
		return entry, e
	}
	entry.Chunks = chunks
	if cacheStat.Inode != 0 && stat.Inode == 0 && !i.Frozen {
		// A live Windows cache miss releases the guard during the content read.
		// Recheck before caching so an intervening write cannot save a stale entry.
		current, linked, release := openedFileCacheStamp(f, false, stat)
		if release != nil {
			release()
		}
		if current.Inode != 0 && current != cacheStat || b.prefix != nil && b.prefix.offset > 0 && current != cacheStat {
			return entry, errSourceChanged
		}
		cacheStat = current
		multipleLinks = linked
	}
	if !i.Cautious && cacheStat.Inode != 0 {
		e = b.saveFileHint(id, cacheStat, chunks)
	}
	if e == nil && multipleLinks && cacheStat.Inode != 0 {
		b.links[[2]uint64{cacheStat.Device, cacheStat.Inode}] = linkRecord{entry.Path, cacheStat}
	}
	if e == nil {
		b.stats.SourceReadFiles++
	}
	if e == nil && large {
		b.debugf("Completed large file %q (%d bytes)", entry.Path, n)
	}
	return entry, e
}

func (b *writer) saveFileHint(id string, stat fileStamp, chunks []string) error {
	hint := cachedFile{Stat: stat, Chunks: chunks, HighEntropy: b.changes != nil && b.changes.random}
	return b.cache.saveFile(b.ctx, b.v, id, hint)
}

func (b *writer) reuseCachedFile(entry *model.Entry, id string, stat fileStamp, large bool) (bool, error) {
	hint, err := b.cache.getFile(b.ctx, b.v, id, stat)
	if err != nil || hint == nil {
		return false, err
	}
	b.recordReuse(entry, hint)
	if large {
		b.debugf("Reused unchanged large file %q from the local cache", entry.Path)
	}
	return true, nil
}

func (b *writer) recordReuse(entry *model.Entry, hint *cachedFile) {
	b.stats.CacheHitFiles++
	entry.Chunks = hint.Chunks
	if b.changes != nil {
		b.changes.random = hint.HighEntropy
	}
	b.stats.ReusedBytes += entry.Size
	b.stats.ProcessedBytes += entry.Size
}

func readAttributes(i sourceItem, entry *model.Entry) error {
	f, err := openSource(i.Root, i.Rel)
	if err != nil {
		return err
	}
	defer f.Close()
	attrs, err := filemeta.Read(f)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, i.Info) || stamp(info) != stamp(i.Info) {
		return errSourceChanged
	}
	entry.Attributes = attrs
	return nil
}

func (b *writer) entry(i sourceItem) error {
	entry := i.Entry
	if entry.Kind == "file" {
		var e error
		if b.changes != nil {
			b.changes.random = false
			b.changes.sampled = false
		}
		processed, read := b.stats.ProcessedBytes, b.stats.ReadBytes
		entry, e = b.regular(i)
		if e != nil {
			// The logical total counts only accepted entries. Keep the actual
			// I/O and transfer counters, including any discarded read attempts.
			b.stats.ProcessedBytes = processed
			b.stats.DiscardedBytes += b.stats.ReadBytes - read
			return fmt.Errorf("%s: %w", i.Entry.Path, e)
		}
		if entry.Kind == "file" && hardlinkCount(i.Info) > 1 {
			stat := stamp(i.Info)
			if stat.Inode != 0 {
				b.links[[2]uint64{stat.Device, stat.Inode}] = linkRecord{entry.Path, stat}
			}
		}
		b.stats.Files++
	}
	return b.finishEntry(i, entry)
}

func (b *writer) finishEntry(i sourceItem, entry model.Entry) error {
	return b.finishLocatedEntry(i, entry, "")
}

func (b *writer) finishLocatedEntry(i sourceItem, entry model.Entry, pack string) error {
	// A fully reused tree needs no unrelated indexes, even across many
	// manifest pages. Reconcile on the first miss beyond the small-job limit.
	if b.deferringIndexes() && b.pendingBytes > 0 && (b.snap.Version == 2 || len(b.snap.Entries) >= smallBackupEntries || b.stats.ProcessedBytes > smallBackupBytes) {
		if err := b.syncPending(); err != nil {
			return err
		}
	}
	if b.opt.StreamManifest && entry.Kind == "dir" && b.beforeDirectory(entry.Path) {
		if err := b.writePage(); err != nil {
			return err
		}
	}
	if b.opt.ExtendedMetadata && (entry.Kind == "file" || entry.Kind == "dir") {
		err := readAttributes(i, &entry)
		if err != nil {
			if b.opt.Warning != nil {
				b.opt.Warning(fmt.Sprintf("Kept %q without extended metadata: %v", entry.Path, err))
			}
			if errors.Is(err, os.ErrPermission) {
				b.stats.DeniedOmissions++
			}
			b.stats.SkippedSourceEntries++
			if len(b.snap.SkippedSourcePaths) < 50 {
				b.snap.SkippedSourcePaths = append(b.snap.SkippedSourcePaths, entry.Path+" (metadata)")
			}
		}
		for k, v := range entry.Attributes {
			b.pageBytes += len(k) + 2*len(v)
		}
	}
	if b.changes != nil {
		b.changes.add(entry)
	}
	// Grow dense pages in larger steps to avoid copying thousands of entry
	// headers repeatedly. Keep ordinary growth for short jobs and pages
	// already near the byte limit. Never request more than one page.
	if n := len(b.snap.Entries); b.opt.StreamManifest && n == cap(b.snap.Entries) && n >= entriesPerPage/16 && b.pageBytes <= targetPageBytes/2 {
		b.snap.Entries = slices.Grow(b.snap.Entries, min(3*n, entriesPerPage-n))
	}
	b.snap.Entries = append(b.snap.Entries, entry)
	if b.opt.StreamManifest {
		// Keep only resolved references for this page. The next batch of
		// small files replaces batchChunks before this page is published.
		if len(entry.Chunks) == 1 {
			id := entry.Chunks[0]
			if pack == "" {
				pack = b.cache.batchChunks[id]
			}
			if pack != "" {
				if b.pageHints == nil {
					b.pageHints = make(map[string]string)
				}
				b.pageHints[id] = pack
			}
		}
		b.pageBytes += 256 + len(entry.Path) + len(entry.Target) + 80*len(entry.Chunks)
		if b.endPage(entry.Path) {
			if err := b.writePage(); err != nil {
				return err
			}
		}
	}
	b.report(false)
	return nil
}
func (b *writer) capture(source model.Capture) error {
	if err := capture.Validate(source); err != nil {
		return err
	}
	if source.Kind == "image" {
		st, err := os.Lstat(source.Source)
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() || st.Size() == 0 {
			return errors.New("expected a nonempty offline disk image")
		}
		guard, err := protect(append(append([]string{}, b.opt.ExcludePaths...), b.opt.CacheDir))
		if err != nil {
			return err
		}
		member := model.ArchiveFile{Path: source.Source, Name: "disk" + filepath.Ext(source.Source), Scope: "offline-image-v1", Size: st.Size(), ModTime: st.ModTime(), Validate: func(ctx context.Context, _ io.ReaderAt) error { return ctx.Err() }}
		return b.archiveMember(member, guard)
	}
	record := func(name string, r io.Reader) error {
		b.stats.CurrentPath = name
		b.report(true)
		ids, n, err := b.read(r, -1)
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("capture returned no data")
		}
		b.stats.Files++
		b.snap.Entries = append(b.snap.Entries, model.Entry{Path: name, Kind: "file", Mode: 0600, Mtime: b.snap.Created, Size: n, Chunks: ids})
		return nil
	}
	if err := capture.Stream(b.ctx, source, record); err != nil {
		return err
	}
	if source.Kind == "inventory" && len(b.opt.InventorySchedule) > 0 {
		return record("schedule.yaml", bytes.NewReader(b.opt.InventorySchedule))
	}
	return nil
}

func (b *writer) dump(job model.Job) error {
	if b.opt.Dump == nil {
		return errors.New("database dump runner unavailable")
	}
	var entry model.Entry
	name := job.Name + ".sql"
	if job.Database.Engine == "sqlite" {
		name = job.Name + ".sqlite"
	}
	b.stats.CurrentPath = name
	b.report(true)
	b.debugf("Starting database dump for %q", job.Name)
	e := b.opt.Dump(b.ctx, job, func(r io.Reader, captured time.Time) error {
		chunks, n, e := b.read(r, -1)
		if e != nil {
			return e
		}
		if !captured.IsZero() {
			b.snap.Created = captured.UTC()
		}
		entry = model.Entry{Path: name, Kind: "file", Mode: 0600, UID: os.Getuid(), GID: os.Getgid(), Mtime: b.snap.Created, Size: n, Chunks: chunks}
		return nil
	})
	if e != nil {
		return e
	}
	if entry.Kind == "" || entry.Size == 0 {
		return errors.New("database dump produced no SQL")
	}
	if job.Database.Consistency == model.SQLBestEffort {
		b.snap.SourceConsistency = model.SQLBestEffort
	}
	b.stats.Files++
	b.snap.Entries = append(b.snap.Entries, entry)
	b.debugf("Database dump complete: %d bytes", entry.Size)
	return nil
}

func Backup(ctx context.Context, s store.Store, v *vault.Vault, opt model.Options, job model.Job) (model.Snapshot, model.Stats, error) {
	b := writer{ctx: ctx, s: s, v: v, opt: opt, pending: map[string][]byte{}, links: map[[2]uint64]linkRecord{}, snap: model.Snapshot{Version: 1, Host: opt.Host, Job: job.Name, Created: time.Now().UTC()}}
	if opt.CacheDir == "" || opt.Host == "" || job.Name == "" {
		return model.Snapshot{}, b.stats, errors.New("missing cache, host or backup name")
	}
	if opt.Workers < 0 || opt.Workers > 16 {
		return model.Snapshot{}, b.stats, errors.New("workers must be between 1 and 16")
	}
	var verifySource func(context.Context) error
	if job.Database == nil && job.Capture == nil {
		b.snap.SourceConsistency = "live"
		// Managed folders use the locally pinned live filesystem identity.
		if len(job.Roots) > 0 && job.Roots[0].CheckSource != nil && opt.SourceSnapshots == "vss-required" {
			return model.Snapshot{}, b.stats, errors.New("delegated source cannot use required VSS")
		}
		if (opt.SourceSnapshots == "vss" || opt.SourceSnapshots == "vss-required") && (len(job.Roots) == 0 || job.Roots[0].CheckSource == nil) {
			frozen, verify, release, err := snapshotSources(ctx, job.Roots)
			if err != nil {
				if ctx.Err() != nil {
					return model.Snapshot{}, b.stats, ctx.Err()
				}
				if opt.SourceSnapshots == "vss-required" {
					return model.Snapshot{}, b.stats, err
				}
				if opt.Warning != nil {
					opt.Warning(fmt.Sprintf("VSS unavailable (%v); backing up live files.", err))
				}
			} else {
				defer func() {
					if err := release(); err != nil && opt.Warning != nil {
						opt.Warning(fmt.Sprintf("Release VSS snapshot: %v", err))
					}
				}()
				job.Roots = frozen
				verifySource = verify
				b.snap.SourceConsistency = "vss"
				b.snap.Created = time.Now().UTC()
			}
		}
		if opt.SourceSnapshots == "required" {
			return model.Snapshot{}, b.stats, errors.New("automatic source snapshots are unavailable; set source_snapshots: off to allow live reads")
		}
		if opt.SourceSnapshots == "auto" && opt.Warning != nil {
			opt.Warning("Automatic source snapshots are unavailable; backing up live files.")
		}
	}
	b.debugf("Opening local deduplication cache...")
	cacheStart := time.Now()
	c, e := openBackupCache(ctx, s, v, opt, &b.stats, job.Database == nil && job.Capture == nil)
	if e != nil {
		return model.Snapshot{}, b.stats, e
	}
	defer c.close()
	ready := time.Now()
	var uploads *uploadTiming
	var scanned time.Time
	if p := c.timing; p != nil {
		defer func() {
			if scanned.IsZero() {
				return
			}
			if opt.Timings != nil && uploads != nil {
				times := uploads.stages
				times["cache_open"] = ready.Sub(cacheStart)
				times["scan_pipeline"] = scanned.Sub(ready)
				times["finalize"] = time.Since(scanned)
				times["small_reads"] = p.smallReads
				times["cache_lookup"] = p.lookup
				times["cache_register"] = p.registration
				times["checkpoint"] = p.checkpoint
				times["repository_write"] = uploads.elapsed
				opt.Timings(times)
			}
			b.debugf("Cache hints: base=%d bytes delta=%d bytes in %d patches.", p.hintBytes, p.deltaBytes, p.deltas)
			b.debugf("Backup timings: cache-open=%s source=%s finalize=%s. Overlapping spans: chunk-lookups=%d/%d keys in %s, registration=%d packs/%d chunks in %s, checkpoints=%d in %s.",
				ready.Sub(cacheStart), scanned.Sub(ready), time.Since(scanned), p.batches, p.keys, p.lookup, p.packs, p.chunks, p.registration, p.checkpoints, p.checkpoint)
		}()
	}
	b.cache = c
	if remote, ok := s.(interface{ StableManifestPages() bool }); ok && remote.StableManifestPages() && opt.StreamManifest && job.Database == nil && job.Capture == nil {
		b.initPlacement(job.Name)
	}
	if job.Database == nil && job.Capture == nil {
		if err := b.beginChanges(ctx); err != nil {
			b.snap.ChangeAlert = "Change baseline unavailable. Cleanup paused pending review."
			if opt.Warning != nil {
				opt.Warning(err.Error())
			}
			x := &changeIndex{key: v.ID("change-index", []byte(opt.Host+"\x00"+job.Name))}
			x.load(nil)
			b.changes = x
		}
	}
	if job.Database != nil || opt.Progress != nil || opt.Timings != nil {
		uploads = &uploadTiming{Store: s}
		if opt.Timings != nil {
			uploads.stages = make(map[string]time.Duration)
		}
		b.s = uploads
	}
	b.debugf("Local deduplication cache ready.")
	b.startPacks(opt.Workers)
	defer b.stopPacks()
	if job.Capture != nil {
		e = b.capture(*job.Capture)
	} else if job.Database != nil && job.Database.PITRBase != "" {
		e = b.archiveDatabase()
	} else if job.Database != nil {
		e = b.dump(job)
	} else {
		var p protectedPaths
		p, e = protect(append(append([]string{}, opt.ExcludePaths...), opt.CacheDir))
		if e == nil {
			w := walker{protected: p, emit: b.entry, retryChanged: true, filterBeforeSort: true, info: opt.Info}
			if opt.PaceSource == nil {
				w.batch = b.smallFiles
				w.pipeline = cap(b.packResults) > 1
			}
			w.skipUnavailable = func(name string, reason error) {
				switch {
				case errors.Is(reason, os.ErrPermission):
					b.stats.DeniedOmissions++
				case errors.Is(reason, errFileVanished), errors.Is(reason, errSourceChanged) && (strings.EqualFold(path.Ext(name), ".tmp") || strings.EqualFold(path.Ext(name), ".log")):
					b.stats.TransientOmissions++
				}
				b.stats.SkippedSourceEntries++
				if len(b.snap.SkippedSourcePaths) < 50 {
					label := name
					if !utf8.ValidString(label) {
						label = fmt.Sprintf("%q", name)
					}
					b.snap.SkippedSourcePaths = append(b.snap.SkippedSourcePaths, label)
				}
				if opt.Warning != nil {
					opt.Warning(fmt.Sprintf("Skipped unavailable source entry %q: %v", name, reason))
				}
			}
			if !opt.StrictLockedFiles {
				w.skipLocked = func(name string) {
					b.stats.SkippedLockedFiles++
					// Store a bounded list for offline recovery and retain the full
					// list in the backup log.
					if len(b.snap.SkippedLockedPaths) < 50 {
						b.snap.SkippedLockedPaths = append(b.snap.SkippedLockedPaths, name)
					}
					if opt.Warning != nil {
						opt.Warning(fmt.Sprintf("Skipped locked source entry %q", name))
					}
				}
			}
			if opt.Warning != nil {
				w.note = func(name, reason string) error {
					if reason == codexMaintenanceLock || reason == windowsDirectoryJunction || reason == systemSpecialEntry {
						opt.Warning(fmt.Sprintf("Excluded %q (%s)", name, reason))
					}
					return nil
				}
			}
			var unavailable []error
			for _, r := range job.Roots {
				beforeFiles := b.stats.Files
				b.debugf("Scanning source %q at %q", r.Name, r.Path)
				if e = w.walk(ctx, r); e != nil {
					if w.skipSourceRoot(r.Name, e) {
						unavailable = append(unavailable, e)
						e = nil
						continue
					}
					break
				}
				processed := b.stats.Files - beforeFiles
				suffix := "s"
				if processed == 1 {
					suffix = ""
				}
				b.debugf("Source %q complete; %d file%s processed", r.Name, processed, suffix)
			}
			if len(unavailable) > 0 && len(unavailable) == len(job.Roots) {
				e = fmt.Errorf("no source folder could be read: %w", errors.Join(unavailable...))
			}
			if e == nil && c.catchUp != nil {
				// A discarded read attempt can leave chunks pending even when
				// the entry was skipped and finishEntry was never reached.
				if b.pendingBytes > smallBackupBytes {
					e = b.syncPending()
				} else {
					c.catchUp = nil
					if opt.Info != nil && b.pendingBytes > 0 {
						opt.Info(fmt.Sprintf("Small backup: deferred %d repository indexes. New content is verified before saving the restore point.", c.deferredIndexes))
					} else if opt.Info != nil {
						opt.Info(fmt.Sprintf("No new content needed. Skipped importing %d unrelated repository indexes.", c.deferredIndexes))
					}
				}
			}
			if e == nil && opt.SourceScanned != nil {
				sample := b.stats
				sample.PendingChunks = int64(len(b.pending) + len(b.queued))
				opt.SourceScanned(sample)
			}
		}
	}
	scanned = time.Now()
	if e == nil {
		e = b.flush()
	}
	for e == nil && b.inflight > 0 {
		e = b.collectPack()
	}
	if e == nil && verifySource != nil {
		e = verifySource(ctx)
	}
	if e == nil && opt.StreamManifest && len(b.snap.Entries) > 0 {
		if b.snap.Version == 2 || len(b.snap.Entries[0].Chunks) > 100000 {
			e = b.writePage()
		} else {
			e = b.indexPage(b.snap.Entries, b.pageHints)
		}
	}
	if e == nil {
		e = b.finishPages()
	}
	if e == nil {
		e = c.flushHints(ctx, nil)
	}
	if e == nil {
		b.debugf("Committing local cache index...")
		if e = c.flushDense(ctx); e == nil {
			e = c.saveMembership(ctx)
		}
		if e == nil {
			e = c.tx.Commit()
		}
	}
	if e == nil {
		if opt.BeforeCommit != nil {
			opt.BeforeCommit()
		}
		b.snap.SkippedLockedFiles = b.stats.SkippedLockedFiles
		b.snap.SkippedSourceEntries = b.stats.SkippedSourceEntries
		if b.changes != nil && b.snap.ChangeAlert == "" {
			b.snap.ChangeAlert = b.changes.warning()
		}
		b.finishPlacement()
		b.debugf("Publishing snapshot manifest...")
		e = publish(ctx, b.s, v, &b.snap, &b.stats, opt.Compression)
		if e == nil {
			if err := b.savePlacement(); err != nil {
				b.debugf("Could not save page placement hints: %v", err)
			}
			if uploads != nil {
				b.stats.UploadTime = uploads.elapsed
			}
			// Evict disposable hints only after the new restore point is committed.
			if _, e := c.db.ExecContext(ctx, "DELETE FROM files WHERE id IN (SELECT id FROM files WHERE saved<unixepoch()-90*86400 ORDER BY saved LIMIT 4096)"); e != nil && opt.Warning != nil {
				opt.Warning("Could not expire old local file hints: " + e.Error())
			}
			if c.hasDeltas {
				if _, e := c.db.ExecContext(ctx, "DELETE FROM hint_deltas WHERE id IN (SELECT id FROM hint_deltas WHERE saved<unixepoch()-90*86400 ORDER BY saved LIMIT 4096)"); e != nil && opt.Warning != nil {
					opt.Warning("Could not expire hint deltas: " + e.Error())
				}
			}
			if c.separatePages {
				if _, e := c.db.ExecContext(ctx, "DELETE FROM file_pages WHERE id IN (SELECT id FROM file_pages WHERE saved<unixepoch()-90*86400 ORDER BY saved LIMIT 4096)"); e != nil && opt.Warning != nil {
					opt.Warning("Could not expire old local file pages: " + e.Error())
				}
			}
			if err := b.saveChanges(); err != nil && opt.Warning != nil {
				opt.Warning("Could not save change baseline: " + err.Error())
			}
			if b.snap.ChangeAlert != "" && opt.Warning != nil {
				opt.Warning(b.snap.ChangeAlert)
			}
			b.debugf("Snapshot manifest published as %s", b.snap.ID)
		}
	}
	b.report(true)
	if e != nil {
		return model.Snapshot{}, b.stats, cacheError(ctx, e)
	}
	return b.snap, b.stats, nil
}
