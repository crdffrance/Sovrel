package maint

import (
	"context"
	"fmt"
	"maps"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// Validate the entire namespace, even on a single-file restore. Keep page
// slices in place for a full restore. A selective restore keeps only the
// chosen metadata, names and the types needed to validate parent/link edges.
func readRestoreTree(ctx context.Context, s store.Store, v *vault.Vault, id string, workers int, selective bool, chosen func(string) bool) (model.Snapshot, map[string]*model.Entry, error) {
	namespace := make(map[string]*model.Entry)
	// A validated archive path can never be empty. Only unselected
	// placeholders have an empty Path, even for the legacy inline format.
	selected := 0
	var selectedLinks bool
	type linkEdge struct{ path, target string }
	var skippedLinks []linkEdge
	// One shared file placeholder per page gives us its ordinal at no
	// extra cost per unselected file.
	pageOf := make(map[*model.Entry]int)
	var dir, link = model.Entry{Kind: "dir"}, model.Entry{Kind: "symlink"}
	snap, err := engine.VisitRestoreEntries(ctx, s, v, id, workers, func(page []model.Entry) error {
		before := selected
		var file *model.Entry
		if selective {
			file = &model.Entry{Kind: "file"}
			pageOf[file] = len(pageOf)
		}
		for i := range page {
			e := &page[i]
			if err := validateEntryName(namespace, e); err != nil {
				return failIntegrity(ctx, s, v, err)
			}
			if !selective {
				namespace[e.Path] = e
				continue
			}
			if chosen(e.Path) {
				selected++
				selectedLinks = selectedLinks || e.Kind == "hardlink"
				namespace[e.Path] = e
				continue
			}
			switch e.Kind {
			case "dir":
				namespace[e.Path] = &dir
			case "file":
				namespace[e.Path] = file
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
			for i := range page {
				if namespace[page[i].Path] == &page[i] {
					entry := page[i]
					namespace[entry.Path] = &entry
				}
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return model.Snapshot{}, nil, err
	}
	if err = validateParents(namespace); err != nil {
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
	if selected <= len(namespace)/4 {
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
	if cacheDir != "" || len(snap.Packs) > 0 {
		if c, err := hintedCatalog(ctx, s, v, cacheDir, snap.Packs, maps.Values(entries), workers); err == nil && c.checkRestoreSizes(ctx, entries) == nil {
			return c, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, err := readCatalog(ctx, s, v, workers)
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
