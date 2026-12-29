package maint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/space"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type RestoreTestResult struct {
	Host, Job, Snapshot string
	Bytes               int64
	Partial, Skipped    bool
	Duration            time.Duration
}
type sampleKey struct{ host, job string }
type sample struct {
	result  RestoreTestResult
	created time.Time
	entry   model.Entry
}

// Rotate through nonempty files. Prefer a complete file and keep memory
// bounded when the newest snapshot is a large database export.
func chooseSample(samples map[sampleKey]sample, snap model.Snapshot, c *catalog, day int64) {
	key := sampleKey{snap.Host, snap.Job}
	if old, ok := samples[key]; ok && (old.created.After(snap.Created) || old.created.Equal(snap.Created) && old.result.Snapshot >= snap.ID) {
		return
	}
	pick := sample{created: snap.Created, result: RestoreTestResult{Host: snap.Host, Job: snap.Job, Snapshot: snap.ID, Skipped: true}}
	// The page sampler has already applied the daily rotation globally.
	if len(snap.Entries) == 1 {
		e := &snap.Entries[0]
		pick.result.Skipped = false
		if sampleClass(e) == 1 {
			id := e.Chunks[day%int64(len(e.Chunks))]
			pick.entry = model.Entry{Size: c.at(id).size, Chunks: []string{id}}
			pick.result.Partial = true
		} else {
			pick.entry = model.Entry{Size: e.Size, Chunks: e.Chunks}
		}
		pick.result.Bytes = pick.entry.Size
	}
	samples[key] = pick
}

func testRestoreSamples(ctx context.Context, s store.Store, v *vault.Vault, cache string, c *catalog, workers int, samples map[sampleKey]sample, sampled map[string]bool, report func(RestoreTestResult)) (err error) {
	if len(samples) == 0 {
		report(RestoreTestResult{Skipped: true})
		return nil
	}
	if err = os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	dir, err := privatefile.MakeRestoreTestDir(cache, ".restore-test-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	if err = privatefile.Restrict(dir, 0700); err != nil {
		return err
	}
	r := newBlockReader(s, v, c, max(1, workers))
	var buf []byte
	for _, pick := range samples {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !pick.result.Skipped {
			if err := space.Check(dir, uint64(pick.entry.Size)+4096); err != nil {
				return err
			}
			started := time.Now()
			if err := exerciseFile(ctx, r, dir, pick.entry, &buf); err != nil {
				return fmt.Errorf("snapshot %s: %w", pick.result.Snapshot, err)
			}
			if sampled != nil {
				// This reader starts empty. Only complete packs validated by
				// catalog.readPack enter its cache. Evicted packs are reread.
				r.mu.Lock()
				for _, pack := range r.packs[:r.cacheSize] {
					if pack.id != "" && pack.chunks != nil {
						sampled[pack.id] = true
					}
				}
				r.mu.Unlock()
			}
			pick.result.Duration = time.Since(started)
		}
		report(pick.result)
	}
	return nil
}

func exerciseFile(ctx context.Context, r *blockReader, dir string, e model.Entry, scratch *[]byte) error {
	name := filepath.Join(dir, "sample")
	out, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = privatefile.Restrict(name, 0600); err == nil {
		err = r.writeFile(ctx, out, e, &restoreProgress{})
	}
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	_, err = checkFile(ctx, f, e, r.v, r.c, scratch, nil)
	return errors.Join(err, f.Close(), os.Remove(name))
}
