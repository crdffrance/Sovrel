package maint

import (
	"context"
	"errors"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// Validate all entries without retaining full manifests. For large indexes,
// spend the available concurrency on pages of just one snapshot at a time.
func verifyCommitted(ctx context.Context, s store.Store, v *vault.Vault, c *catalog, workers int, committed map[string]bool, samples map[sampleKey]sample, drill bool, targets map[string]bool, day int64) error {
	ids, err := objectIDs(ctx, s, "commits/")
	if err != nil {
		return err
	}
	outer, inner := min(max(workers, 1), 2), 1
	if len(ids) == 1 || c.compact != nil || len(c.chunks) >= 1<<18 {
		outer, inner = 1, workers
	}
	// One sequential outer visitor owns this bounded list. Never share
	// successful checks between catalogs, verification runs or sampling modes.
	var validated [2][]model.Snapshot
	return parallel.Each(ctx, outer, len(ids), func(ctx context.Context, i int) (model.Snapshot, error) {
		id := ids[i]
		var picker pageSamples
		want := drill && (targets == nil || targets[id])
		group := 0
		if want {
			group = 1
		}
		if outer == 1 && len(validated[group]) != 0 {
			snap, k, err := engine.RecheckPageSet(ctx, s, v, id, inner, validated[group])
			if err != nil {
				return model.Snapshot{}, err
			}
			if k >= 0 {
				snap.Entries = validated[group][k].Entries
				return snap, nil
			}
		}
		// The catalog is immutable throughout this pass. Validate sizes in
		// the existing page readers, leaving only order-dependent checks
		// and sampling to the serial manifest visitor.
		check := func(page []model.Entry) error {
			for i := range page {
				if page[i].Kind == "file" {
					if err := c.validateSize(&page[i]); err != nil {
						return err
					}
				}
			}
			return ctx.Err()
		}
		inspect := func(page []model.Entry, _ int) error {
			if want {
				picker.count(page, day)
			}
			return ctx.Err()
		}
		snap, _, err := walkRestoreTree(ctx, s, v, id, inner, true, func(string) bool { return false }, inspect, nil, check)
		if err == nil && want {
			snap.Entries, err = picker.selectEntry(ctx, s, v, id, day)
		}
		if err == nil && outer == 1 && len(snap.Pages) >= 32 && len(snap.Pages)+len(snap.Packs) <= 16384 &&
			len(snap.Host) <= 4096 && len(snap.Job) <= 4096 {
			// Retain only the placement and the bounded drill sample, not
			// skipped path lists, optional fields or large link attributes.
			record := model.Snapshot{Host: snap.Host, Job: snap.Job, Version: snap.Version, Pages: snap.Pages, Packs: snap.Packs}
			if len(snap.Entries) == 1 {
				sample := snap.Entries[0]
				record.Entries = []model.Entry{{Kind: sample.Kind, Size: sample.Size, Chunks: append([]string(nil), sample.Chunks...)}}
			}
			list := validated[group]
			if len(list) == 4 {
				copy(list, list[1:])
				list = list[:3]
			}
			validated[group] = append(list, record)
		}
		return snap, err
	}, func(_ int, snap model.Snapshot) error {
		committed[snap.ID] = true
		if drill && (targets == nil || targets[snap.ID]) {
			chooseSample(samples, snap, c, day)
		}
		return nil
	})
}

// Preserve day modulo file count across page boundaries. Prefer a complete
// small file, falling back to one chunk from a large file. Retain the last page, two counts per page
// and bounded samples. Reauthenticate earlier pages when the selection wraps.
type pageSamples struct {
	// Once the count exceeds the rotation day, day % count is final.
	// Keep only the selected chunks so earlier decoded pages can be freed.
	chosen [2]*model.Entry
	counts [][2]int64
	total  [2]int64
	last   []model.Entry
}

func sampleClass(e *model.Entry) int {
	if e.Kind != "file" || e.Size == 0 {
		return -1
	}
	if e.Size <= 16<<20 && len(e.Chunks) <= 4096 {
		return 0
	}
	return 1
}
func (p *pageSamples) count(page []model.Entry, day int64) {
	var n [2]int64
	for i := range page {
		if k := sampleClass(&page[i]); k >= 0 {
			if p.total[k]+n[k] == day && len(page[i].Chunks) > 0 && (k == 0 || page[i].Size > 16<<20) {
				e := page[i]
				// chooseSample only needs kind, size and chunk IDs. For large
				// streams it will select a single chunk on the same rotation day.
				if k == 1 {
					e.Chunks = []string{e.Chunks[day%int64(len(e.Chunks))]}
				} else {
					e.Chunks = append([]string(nil), e.Chunks...)
				}
				p.chosen[k] = &model.Entry{Kind: e.Kind, Size: e.Size, Chunks: e.Chunks}
			}
			n[k]++
		}
	}
	p.total[0] += n[0]
	p.total[1] += n[1]
	p.counts = append(p.counts, n)
	p.last = page
}
func (p *pageSamples) selectEntry(ctx context.Context, s store.Store, v *vault.Vault, id string, day int64) ([]model.Entry, error) {
	k := 0
	if p.total[0] == 0 {
		k = 1
	}
	if p.total[k] == 0 {
		return nil, nil
	}
	if e := p.chosen[k]; e != nil && day >= 0 && day < p.total[k] {
		return []model.Entry{*e}, nil
	}
	offset := day % p.total[k]
	for page, n := range p.counts {
		if offset >= n[k] {
			offset -= n[k]
			continue
		}
		entries := p.last
		if page != len(p.counts)-1 {
			if err := engine.RevisitRestorePages(ctx, s, v, id, 1, map[int]bool{page: true}, func(batch []model.Entry) error { entries = batch; return nil }); err != nil {
				return nil, err
			}
		}
		for i := range entries {
			if sampleClass(&entries[i]) != k {
				continue
			}
			if offset == 0 {
				return []model.Entry{entries[i]}, nil
			}
			offset--
		}
		break
	}
	return nil, errors.New("restore sample missing from validated manifest")
}
