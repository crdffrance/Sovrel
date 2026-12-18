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
func (b *writer) indexPage() error {
	var chunks []string
	for _, e := range b.snap.Entries {
		chunks = append(chunks, e.Chunks...)
	}
	if len(chunks) == 0 {
		return nil
	}
	hints, err := chunkPacks(b.ctx, b.cache.tx, chunks, map[string]string{})
	if err != nil {
		return err
	}
	if b.packNumbers == nil {
		b.packNumbers = make(map[string]uint32)
	}
	for i := range b.snap.Entries {
		e := &b.snap.Entries[i]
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

func (b *writer) writePage() error {
	if err := b.flush(); err != nil {
		return err
	}
	for b.inflight > 0 {
		if err := b.collectPack(); err != nil {
			return err
		}
	}
	if err := b.indexPage(); err != nil {
		return err
	}
	data, err := json.Marshal(b.snap.Entries)
	if err != nil {
		return err
	}
	encoded, _, err := frame(data, b.opt.Compression)
	id := b.v.ID("manifest-page", encoded)
	if err != nil {
		return err
	}
	up, down, err := putChecked(b.ctx, b.s, b.v, "pages/"+id, encoded)
	b.stats.MetadataBytes += int64(up)
	b.stats.VerifiedBytes += int64(down)
	if err != nil {
		return fmt.Errorf("publish manifest page: %w", err)
	}
	b.snap.Version = 2
	b.snap.Pages = append(b.snap.Pages, id)
	b.snap.Entries = nil
	b.pageBytes = 0
	return nil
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
