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
	seen := make(map[string]bool)
	for _, id := range snap.Pages {
		if !validID(id) || seen[id] {
			return errors.New("invalid or duplicate manifest page")
		}
		seen[id] = true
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
		snap.Entries = append(snap.Entries, entries...)
	}
	return nil
}
