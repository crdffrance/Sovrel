package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

const entriesPerPage = 8192

// Only pack numbers repeat per chunk. Compaction may move chunks, so restore
// always authenticates the actual indexes and falls back on a stale hint.
func (b *writer) indexPage(entries []model.Entry, hints map[string]string) error {
	var chunks []string
	for _, e := range entries {
		for _, id := range e.Chunks {
			if hints[id] == "" {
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
	for i := range entries {
		e := &entries[i]
		for _, id := range e.Chunks {
			pack := hints[id]
			n, ok := b.packNumbers[pack]
			if !ok {
				n = uint32(len(b.snap.Packs))
				b.packNumbers[pack] = n
				b.snap.Packs = append(b.snap.Packs, pack)
			}
			e.PackRefs = append(e.PackRefs, n)
		}
	}
	return nil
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
	up, down, err := putChecked(ctx, b.s, b.v, "pages/"+id, encoded)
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

func visitPages(ctx context.Context, s store.Store, v *vault.Vault, pages []string, visit func([]model.Entry) error) error {
	seen := make(map[string]bool)
	for _, id := range pages {
		if !validID(id) || seen[id] {
			return errors.New("invalid or duplicate manifest page")
		}
		seen[id] = true
	}
	for _, id := range pages {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, _, err := getObject(ctx, s, v, "pages/"+id)
		if err != nil {
			return fmt.Errorf("read manifest page %s: %w", id, err)
		}
		data, err := unframe(raw, maxManifest)
		if err != nil {
			return err
		}
		if v.ID("manifest-page", raw) != id {
			return errors.New("manifest page identity mismatch")
		}
		var entries []model.Entry
		if err = json.Unmarshal(data, &entries); err != nil {
			return err
		}
		if len(entries) == 0 || len(entries) > entriesPerPage {
			return errors.New("invalid manifest page length")
		}
		if err := visit(entries); err != nil {
			return err
		}
	}
	return nil
}
