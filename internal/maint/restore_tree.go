package maint

import (
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"slices"
	"strings"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// Only used for a sorted prefix of unselected regular files. Retaining
// their strings would pin millions of paths just in case a later hard link
// or an out-of-order page requires replay. Prefix lengths count bytes (not
// runes), so unusual Unicode names are preserved exactly. This encoding
// never crosses a page boundary and is not part of the repository format.
type skippedNames []byte

func (b skippedNames) add(previous, name string) skippedNames {
	n := 0
	for n < min(len(previous), len(name), 255) && previous[n] == name[n] {
		n++
	}
	b = append(b, byte(n))
	b = binary.AppendUvarint(b, uint64(len(name)-n))
	return append(b, name[n:]...)
}

func (b skippedNames) restore(namespace map[string]*model.Entry, file *model.Entry) {
	var name string
	for len(b) > 0 {
		prefix := int(b[0])
		size, n := binary.Uvarint(b[1:])
		b = b[1+n:]
		name = name[:prefix] + string(b[:size])
		namespace[name] = file
		b = b[size:]
	}
}

// Validate the entire namespace, even on a single-file restore. Keep page
// slices in place for a full restore. A selective restore keeps only the
// chosen metadata, names and the types needed to validate parent/link edges.
func readRestoreTree(ctx context.Context, s store.Store, v *vault.Vault, id string, workers int, selective bool, chosen func(string) bool) (model.Snapshot, map[string]*model.Entry, error) {
	return walkCheckedTree(ctx, s, v, id, workers, selective, chosen, nil)
}

// An optional page consumer may inspect metadata before unselected entries
// are reduced to their namespace placeholders. No result can be used until
// the full walk (including cross-page link and parent checks) succeeds.
func walkCheckedTree(ctx context.Context, s store.Store, v *vault.Vault, id string, workers int, selective bool, chosen func(string) bool, inspect func([]model.Entry, int) error) (model.Snapshot, map[string]*model.Entry, error) {
	return walkRestoreTree(ctx, s, v, id, workers, selective, chosen, inspect, nil, nil)
}

func walkRestoreTree(ctx context.Context, s store.Store, v *vault.Vault, id string, workers int, selective bool, chosen func(string) bool, inspect func([]model.Entry, int) error, dense *denseTree, check func([]model.Entry) error) (model.Snapshot, map[string]*model.Entry, error) {
	var namespace map[string]*model.Entry
	// A strictly increasing prefix proves uniqueness without inserting every
	// unselected file in the namespace. Keep its exact names by page in case
	// an older or mixed-order tree, or a hard link, needs the full map.
	type skippedPage struct {
		file  *model.Entry
		names skippedNames
	}
	var skipped []skippedPage
	ordered := selective
	expand := func() error {
		for _, batch := range skipped {
			if err := ctx.Err(); err != nil {
				return err
			}
			batch.names.restore(namespace, batch.file)
		}
		skipped = nil
		ordered = false
		return nil
	}
	var previous string
	var pageSelection []int
	// A validated archive path can never be empty. Only unselected
	// placeholders have an empty Path, even for the legacy inline format.
	selected := 0
	// Names are unique and canonical. In a parent-first stream a validated
	// directory cannot change type later. Fall back to the full pass for
	// out-of-order archives and hard links (including legacy manifests).
	var lastParent string
	var deferredValidation bool
	const sparseLimit = 4096
	var sparse []string
	var selectedLinks bool
	type linkEdge struct{ path, target string }
	var skippedLinks []linkEdge
	// One shared file placeholder per page gives us its ordinal at no
	// extra cost per unselected file.
	pageOf := make(map[*model.Entry]int)
	var dir, link = model.Entry{Kind: "dir"}, model.Entry{Kind: "symlink"}
	snap, err := engine.VisitRestoreNamespace(ctx, s, v, id, workers, check, func(page []model.Entry, capacity int) error {
		hint := capacity
		if namespace == nil {
			if dense != nil && !selective && capacity >= 16384 {
				dense.folders = make(map[string]*denseFolder)
				capacity = min(capacity, 4096)
			} else {
				dense = nil
			}
			if selective {
				capacity = min(capacity, 4096)
			}
			namespace = make(map[string]*model.Entry, capacity)
		}
		if inspect != nil {
			if err := inspect(page, hint); err != nil {
				return err
			}
		}
		before := selected
		pageSelection = pageSelection[:0]
		var file *model.Entry
		var lastSkipped string
		if selective {
			file = &model.Entry{Kind: "file"}
			pageOf[file] = len(pageOf)
			if ordered {
				skipped = append(skipped, skippedPage{file, make(skippedNames, 0, len(page)*6)})
			}
		}
		for i := range page {
			e := &page[i]
			if dense != nil {
				if dense.add(e, namespace) {
					continue
				}
				if err := dense.expand(ctx, namespace); err != nil {
					return err
				}
				dense = nil
			}
			if ordered && (e.Path <= previous || e.Kind == "hardlink") {
				if err := expand(); err != nil {
					return err
				}
			}
			previous = e.Path
			names := namespace
			// Only the strictly increasing, link-free selective prefix
			// has a uniqueness proof. expand restores the full map.
			if ordered {
				names = nil
			}
			if err := validateEntryName(names, e); err != nil {
				return failIntegrity(ctx, s, v, err)
			}
			if !deferredValidation {
				if e.Kind == "hardlink" {
					deferredValidation = true
				} else if sep := strings.LastIndexByte(e.Path, '/'); sep > 0 && e.Path[:sep] != lastParent {
					lastParent = e.Path[:sep]
					parent := namespace[lastParent]
					deferredValidation = parent == nil || parent.Kind != "dir"
					if ordered && deferredValidation {
						if err := expand(); err != nil {
							return err
						}
					}
				}
			}
			if !selective {
				namespace[e.Path] = e
				continue
			}
			if chosen(e.Path) {
				pageSelection = append(pageSelection, i)
				selected++
				if selected <= sparseLimit {
					sparse = append(sparse, e.Path)
				}
				selectedLinks = selectedLinks || e.Kind == "hardlink"
				namespace[e.Path] = e
				continue
			}
			switch e.Kind {
			case "dir":
				namespace[e.Path] = &dir
			case "file":
				if ordered {
					batch := &skipped[len(skipped)-1]
					batch.names = batch.names.add(lastSkipped, e.Path)
					lastSkipped = e.Path
				} else {
					namespace[e.Path] = file
				}
			case "symlink":
				namespace[e.Path] = &link
			case "hardlink":
				// Neither link type is a valid parent or hard-link target.
				// Check the target after all names have been collected.
				namespace[e.Path] = &link
				skippedLinks = append(skippedLinks, linkEdge{e.Path, e.Target})
			}
		}
		// Whole selected pages need no per-entry copies. For a mixed
		// page, detach the selection so unrelated chunks can be freed.
		if n := selected - before; n > 0 && n < len(page) {
			for _, i := range pageSelection {
				entry := page[i]
				namespace[entry.Path] = &entry
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return model.Snapshot{}, nil, err
	}
	if dense != nil {
		// dense.add already enforces the minimum width of every completed
		// directory. A short final run is safe and must not expand the entire tree.
		eligible := dense.count >= 16384 && len(dense.order) >= 2 && len(snap.Packs) >= 4 && len(snap.Packs) <= dense.count
		if !eligible {
			if err := dense.expand(ctx, namespace); err != nil {
				return model.Snapshot{}, nil, err
			}
		}
	}
	if deferredValidation {
		err = validateParents(namespace)
	}
	if err != nil {
		return model.Snapshot{}, nil, failIntegrity(ctx, s, v, err)
	}
	if !selective || selected == len(namespace) {
		return snap, namespace, nil
	}
	for _, edge := range skippedLinks {
		if target := namespace[edge.target]; target == nil || target.Kind != "file" {
			return model.Snapshot{}, nil, failIntegrity(ctx, s, v, fmt.Errorf("%s: invalid hard link to %q", edge.path, edge.target))
		}
	}
	// A selected hard link may name a file in an earlier, discarded page.
	// Identify these dependencies before discarding unselected names.
	var wanted map[int]bool
	var needed map[string]bool
	if selectedLinks {
		for _, e := range namespace {
			if e.Kind == "hardlink" && namespace[e.Target].Path == "" {
				if needed == nil {
					wanted = make(map[int]bool)
					needed = make(map[string]bool)
				}
				number, ok := pageOf[namespace[e.Target]]
				if !ok {
					return model.Snapshot{}, nil, fmt.Errorf("missing hard link target page")
				}
				wanted[number] = true
				needed[e.Target] = true
			}
		}
	}
	// Reuse the namespace for broad selections. For a small selection
	// drop the large table before downloading any more metadata.
	kept := namespace
	if selected <= sparseLimit {
		kept = make(map[string]*model.Entry, selected+len(needed))
		for _, name := range sparse {
			kept[name] = namespace[name]
		}
	} else if selected <= len(namespace)/4 {
		kept = make(map[string]*model.Entry, selected+len(needed))
		for name, e := range namespace {
			if e.Path != "" {
				kept[name] = e
			}
		}
	} else {
		maps.DeleteFunc(kept, func(_ string, e *model.Entry) bool { return e.Path == "" })
	}
	if err := ctx.Err(); err != nil {
		return model.Snapshot{}, nil, err
	}
	if len(needed) > 0 {
		err = engine.RevisitRestorePages(ctx, s, v, id, workers, wanted, func(page []model.Entry) error {
			for i := range page {
				if needed[page[i].Path] {
					copy := page[i]
					kept[copy.Path] = &copy
					delete(needed, copy.Path)
				}
			}
			return ctx.Err()
		})
		if err != nil {
			return model.Snapshot{}, nil, err
		}
		if len(needed) > 0 {
			return model.Snapshot{}, nil, fmt.Errorf("missing selected hard link target")
		}
	}
	return snap, kept, nil
}

func (c *catalog) checkRestoreSizes(ctx context.Context, entries map[string]*model.Entry) error {
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.Kind == "file" {
			if err := c.validateSize(e); err != nil {
				return err
			}
		}
	}
	return nil
}

func restoreCatalog(ctx context.Context, s store.Store, v *vault.Vault, snap model.Snapshot, entries map[string]*model.Entry, cacheDir string, workers int, recheckAllSizes bool) (*catalog, error) {
	// Large full restores already have every entry in memory. Avoid an
	// additional location map and a copy of every string key for each pack.
	// The pack table is only a hint. Authenticate every index and validate
	// every file size, falling back to repository discovery after compaction.
	large := !recheckAllSizes && (len(entries) >= 1<<20 || len(entries) >= 1<<18 && len(snap.Packs) >= 32)
	if large && len(snap.Packs) > 0 {
		ids := slices.Clone(snap.Packs)
		slices.Sort(ids)
		ids = slices.Compact(ids)
		if c, err := loadCatalogIDs(ctx, s, v, workers, ids, ids, len(ids) >= 32); err == nil && c.checkRestoreSizes(ctx, entries) == nil {
			return c, nil
		}
	}
	if !large && (cacheDir != "" || len(snap.Packs) > 0) {
		if c, err := hintedCatalog(ctx, s, v, cacheDir, snap.Packs, maps.Values(entries), workers); err == nil && c.checkRestoreSizes(ctx, entries) == nil {
			return c, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, err := loadCatalog(ctx, s, v, workers, large)
	if err != nil {
		return nil, failIntegrity(ctx, s, v, err)
	}
	if !recheckAllSizes {
		err = c.checkRestoreSizes(ctx, entries)
	} else {
		// The legacy, no-hints fallback checks even unselected file sizes.
		// Do not keep their chunk IDs just in case this fallback is needed.
		_, err = engine.VisitRestoreEntries(ctx, s, v, snap.ID, workers, func(page []model.Entry) error {
			for i := range page {
				if page[i].Kind == "file" {
					if err := c.validateSize(&page[i]); err != nil {
						return err
					}
				}
			}
			return ctx.Err()
		})
	}
	if err != nil {
		return nil, failIntegrity(ctx, s, v, err)
	}
	return c, nil
}
