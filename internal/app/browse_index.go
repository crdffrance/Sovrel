package app

import (
	"context"
	"sync"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// One immutable, 32 KiB signature per fully decoded page, up to 16 MiB per
// desktop session. No names or keys are persisted. False positives are fine:
// all candidate pages must still be read, authenticated and matched exactly.
type pathSignature [4096]uint64
type browseIndex struct {
	mu    sync.RWMutex
	pages map[string]*pathSignature
}

func (h DesktopHistory) WithSearchIndex() DesktopHistory {
	h.index = &browseIndex{pages: make(map[string]*pathSignature)}
	return h
}

// Hash overlapping UTF-8 byte triples after applying the same normalization
// as the UI. A substring contains every triple of its pattern, even for
// multibyte runes. Short patterns and cache misses always load the page.
func triple(s string, i int) uint32 {
	n := uint32(s[i])<<16 | uint32(s[i+1])<<8 | uint32(s[i+2])
	return (n * 2654435761) >> 14
}
func (s *pathSignature) add(path string) {
	key := RestoreSearchText(path)
	for i := 0; i+2 < len(key); i++ {
		n := triple(key, i)
		s[n>>6] |= 1 << (n & 63)
	}
}
func (s *pathSignature) possible(key string) bool {
	for i := 0; i+2 < len(key); i++ {
		n := triple(key, i)
		if s[n>>6]&(1<<(n&63)) == 0 {
			return false
		}
	}
	return true
}
func (b *browseIndex) get(page string) (*pathSignature, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.pages[page], len(b.pages) < 512
}
func (b *browseIndex) remember(ctx context.Context, page string, entries []model.Entry) error {
	if page == "" {
		return nil
	}
	if s, space := b.get(page); s != nil || !space {
		return nil
	}
	s := new(pathSignature)
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.add(e.Path)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pages) < 512 {
		b.pages[page] = s
	}
	return nil
}
func (h DesktopHistory) browse(ctx context.Context, s store.Store, v *vault.Vault, id string, start int, key string, visit func([]model.Entry, int, bool) error) error {
	var possible func(string) bool
	if h.index != nil && len(key) >= 3 {
		possible = func(page string) bool { sig, _ := h.index.get(page); return sig == nil || sig.possible(key) }
	}
	return engine.VisitBrowsePages(ctx, s, v, id, start, possible, func(page string, items []model.Entry, ordinal int, last bool) error {
		if h.index != nil && key != "" {
			if err := h.index.remember(ctx, page, items); err != nil {
				return err
			}
		}
		return visit(items, ordinal, last)
	})
}
