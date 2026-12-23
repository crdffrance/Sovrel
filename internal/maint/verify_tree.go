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
	return parallel.Each(ctx, outer, len(ids), func(ctx context.Context, i int) (model.Snapshot, error) {
		id := ids[i]
		var picker pageSamples
		want := drill && (targets == nil || targets[id])
		inspect := func(page []model.Entry, _ int) error {
			for i := range page {
				if page[i].Kind == "file" {
					if err := c.validateSize(&page[i]); err != nil {
						return err
					}
				}
			}
			if want {
				picker.count(page)
			}
			return ctx.Err()
		}
		snap, _, err := walkCheckedTree(ctx, s, v, id, inner, true, func(string) bool { return false }, inspect)
		if err == nil && want {
			snap.Entries, err = picker.selectEntry(ctx, s, v, id, day)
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
// small file, falling back to one chunk from a large file. Only the last page
// and two counts per page are retained. Earlier pages are reauthenticated.
type pageSamples struct {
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
func (p *pageSamples) count(page []model.Entry) {
	var n [2]int64
	for i := range page {
		if k := sampleClass(&page[i]); k >= 0 {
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
