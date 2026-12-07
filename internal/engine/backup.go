package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/restic/chunker"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

const minChunk = 256 << 10

// Irreducible Rabin polynomial used by the v1 splitter. The cut points and
// parameters are part of the backup format's deduplication behavior.
const splitPolynomial chunker.Pol = 0x3DA3358B4DC173

type writer struct {
	ctx          context.Context
	s            store.Store
	v            *vault.Vault
	cache        *cache
	opt          model.Options
	snap         model.Snapshot
	stats        model.Stats
	pending      map[string][]byte
	pendingBytes int
	links        map[[2]uint64]linkRecord
	lastReport   time.Time
	packs        int64
}
type linkRecord struct {
	Path string
	Stat fileStamp
}

func (b *writer) report(force bool) {
	if b.opt.Progress != nil && (force || time.Since(b.lastReport) >= time.Second) {
		b.opt.Progress(b.stats)
		b.lastReport = time.Now()
	}
}
func (b *writer) debugf(format string, args ...any) {
	if b.opt.Debug != nil {
		b.opt.Debug(fmt.Sprintf(format, args...))
	}
}
func (b *writer) flush() error {
	if len(b.pending) == 0 {
		return nil
	}
	chunks := len(b.pending)
	id, e := writePack(b.ctx, b.s, b.v, b.pending, b.opt.Compression != "off", &b.stats)
	if e != nil {
		return e
	}
	index := make(map[string]int64, len(b.pending))
	for k, p := range b.pending {
		index[k] = int64(len(p))
	}
	if e = b.cache.register(b.ctx, id, index); e != nil {
		return e
	}
	b.pending = map[string][]byte{}
	b.pendingBytes = 0
	b.packs++
	if b.packs == 1 || b.packs%16 == 0 {
		packSuffix, chunkSuffix := "s", "s"
		if b.packs == 1 {
			packSuffix = ""
		}
		if chunks == 1 {
			chunkSuffix = ""
		}
		b.debugf("Verified %d pack%s; latest pack has %d chunk%s; uploaded %d bytes, verified %d bytes", b.packs, packSuffix, chunks, chunkSuffix, b.stats.UploadedBytes, b.stats.VerifiedBytes)
	}
	b.report(false)
	return nil
}
func (b *writer) chunk(data []byte) (string, error) {
	if e := b.ctx.Err(); e != nil {
		return "", e
	}
	id := b.v.ID("chunk", data)
	b.stats.ReadBytes += int64(len(data))
	b.stats.ProcessedBytes += int64(len(data))
	_, found := b.pending[id]
	if !found {
		var e error
		found, e = b.cache.has(b.ctx, id)
		if e != nil {
			return "", e
		}
	}
	if found {
		b.stats.ReusedBytes += int64(len(data))
		return id, nil
	}
	b.pending[id] = append([]byte(nil), data...)
	b.pendingBytes += len(data)
	b.stats.NewBytes += int64(len(data))
	if b.pendingBytes >= targetPack || len(b.pending) >= maxItems {
		if e := b.flush(); e != nil {
			return "", e
		}
	}
	b.report(false)
	return id, nil
}

func (b *writer) read(r io.Reader, size int64) (ids []string, count int64, err error) {
	if size >= 0 && size <= minChunk {
		data, e := io.ReadAll(io.LimitReader(r, size+1))
		if e != nil {
			return nil, 0, e
		}
		if int64(len(data)) != size {
			return nil, 0, errors.New("source size changed while reading")
		}
		if len(data) == 0 {
			return nil, 0, nil
		}
		id, e := b.chunk(data)
		return []string{id}, int64(len(data)), e
	}
	splitter := chunker.New(r, splitPolynomial, chunker.WithBoundaries(minChunk, maxChunk), chunker.WithAverageBits(19))
	var scratch []byte
	for {
		c, e := splitter.Next(scratch)
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return nil, count, e
		}
		id, e := b.chunk(c.Data)
		if e != nil {
			return nil, count, e
		}
		ids = append(ids, id)
		count += int64(len(c.Data))
		scratch = c.Data[:0]
	}
	return ids, count, nil
}

func stamp(info os.FileInfo) fileStamp {
	st := info.Sys().(*syscall.Stat_t)
	return fileStamp{Device: uint64(st.Dev), Inode: uint64(st.Ino), Size: info.Size(), Mtime: info.ModTime().UnixNano(), Ctime: changeTime(st)}
}

func (b *writer) regular(i sourceItem) (model.Entry, error) {
	entry := i.Entry
	b.stats.CurrentPath = entry.Path
	b.report(true)
	large := entry.Size >= 256<<20
	if large {
		b.debugf("Processing large file %q (%d bytes)", entry.Path, entry.Size)
	}
	stat := stamp(i.Info)
	unix := i.Info.Sys().(*syscall.Stat_t)
	linkID := [2]uint64{stat.Device, stat.Inode}
	if unix.Nlink > 1 && stat.Inode != 0 {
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
		b.links[linkID] = linkRecord{entry.Path, stat}
	}
	id := b.v.ID("cache-path", []byte(b.opt.Host+"\x00"+filepath.Clean(i.Abs)))
	if !i.Cautious && stat.Inode != 0 {
		ids, found, e := b.cache.getFile(b.ctx, b.v, id, stat)
		if e != nil {
			return entry, e
		}
		if found {
			b.stats.ReusedBytes += entry.Size
			b.stats.ProcessedBytes += entry.Size
			entry.Chunks = ids
			if large {
				b.debugf("Reused unchanged large file %q from the local cache", entry.Path)
			}
			return entry, nil
		}
	}
	// O_NOFOLLOW rejects a symlink substitution between Lstat and open, and
	// NONBLOCK avoids getting stuck on a FIFO substituted for a regular file.
	f, e := i.Root.OpenFile(i.Rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return entry, e
	}
	defer f.Close()
	opened, e := f.Stat()
	if e != nil {
		return entry, e
	}
	if !opened.Mode().IsRegular() || stamp(opened) != stat {
		return entry, errors.New("file replaced before backup")
	}
	chunks, n, e := b.read(f, i.Info.Size())
	if e != nil {
		return entry, e
	}
	end, e := f.Stat()
	if e != nil {
		return entry, e
	}
	atPath, e := i.Root.Lstat(i.Rel)
	if e != nil {
		return entry, e
	}
	if n != entry.Size || !atPath.Mode().IsRegular() || stamp(end) != stat || stamp(atPath) != stat {
		return entry, errors.New("file changed during backup")
	}
	entry.Chunks = chunks
	if !i.Cautious && stat.Inode != 0 {
		e = b.cache.saveFile(b.ctx, b.v, id, stat, chunks)
	}
	if e == nil && large {
		b.debugf("Completed large file %q (%d bytes)", entry.Path, n)
	}
	return entry, e
}

func (b *writer) entry(i sourceItem) error {
	entry := i.Entry
	if entry.Kind == "file" {
		var e error
		entry, e = b.regular(i)
		if e != nil {
			return fmt.Errorf("%s: %w", i.Entry.Path, e)
		}
		b.stats.Files++
	}
	b.snap.Entries = append(b.snap.Entries, entry)
	b.report(false)
	return nil
}
func (b *writer) dump(job model.Job) error {
	if b.opt.Dump == nil {
		return errors.New("database dump runner unavailable")
	}
	var entry model.Entry
	b.stats.CurrentPath = job.Name + ".sql"
	b.report(true)
	b.debugf("Starting consistent database dump for %q", job.Name)
	e := b.opt.Dump(b.ctx, job, func(r io.Reader) error {
		chunks, n, e := b.read(r, -1)
		if e != nil {
			return e
		}
		entry = model.Entry{Path: job.Name + ".sql", Kind: "file", Mode: 0600, UID: os.Getuid(), GID: os.Getgid(), Mtime: b.snap.Created, Size: n, Chunks: chunks}
		return nil
	})
	if e != nil {
		return e
	}
	if entry.Kind == "" {
		return errors.New("database dump produced no stream")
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
	b.debugf("Opening local deduplication cache...")
	c, e := openCache(ctx, s, v, opt, &b.stats)
	if e != nil {
		return model.Snapshot{}, b.stats, e
	}
	defer c.close()
	b.cache = c
	b.debugf("Local deduplication cache ready.")
	if job.Database != nil {
		e = b.dump(job)
	} else {
		var p protectedPaths
		p, e = protect(append(append([]string{}, opt.ExcludePaths...), opt.CacheDir))
		if e == nil {
			w := walker{protected: p, emit: b.entry}
			for _, r := range job.Roots {
				beforeFiles := b.stats.Files
				b.debugf("Scanning source %q at %q", r.Name, r.Path)
				if e = w.walk(ctx, r); e != nil {
					break
				}
				processed := b.stats.Files - beforeFiles
				suffix := "s"
				if processed == 1 {
					suffix = ""
				}
				b.debugf("Source %q complete; %d file%s processed", r.Name, processed, suffix)
			}
		}
	}
	if e == nil {
		e = b.flush()
	}
	if e == nil {
		b.debugf("Committing local cache index...")
		e = c.tx.Commit()
	}
	if e == nil {
		b.debugf("Publishing encrypted snapshot manifest...")
		e = publish(ctx, s, v, &b.snap, &b.stats, opt.Compression != "off")
		if e == nil {
			b.debugf("Snapshot manifest published as %s", b.snap.ID)
		}
	}
	b.report(true)
	if e != nil {
		return model.Snapshot{}, b.stats, e
	}
	return b.snap, b.stats, nil
}
