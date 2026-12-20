package maint

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// The status index authenticates just the fields printed by Status. Never
// consult it for restore, verification, pruning or deciding what to back up.
const statusDomain = "local/status-headers/v1"

type statusEntry struct {
	Commit, Manifest store.ObjectVersion
	ReadAt, Created  time.Time
	Host, Job        string
}

func loadStatusIndex(path string, v *vault.Vault) map[string]statusEntry {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > verifyMetadataFileLimit {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, verifyMetadataFileLimit+1))
	if err != nil || len(b) > verifyMetadataFileLimit {
		return nil
	}
	raw, err := v.Open(statusDomain, b)
	var index map[string]statusEntry
	if err != nil || json.Unmarshal(raw, &index) != nil {
		return nil
	}
	return index
}

// A marker and its manifest are read concurrently. Neither can authorize
// a cache hit on its own. A race with LIST, missing ETag, or ambiguous
// timestamp prevents caching even if the fetched snapshot authenticates.
type statusRead struct {
	store.Store
	remote   store.VersionedMetadata
	entry    statusEntry
	mismatch atomic.Bool
}

func (s *statusRead) Get(ctx context.Context, key string) ([]byte, error) {
	want := s.entry.Manifest
	if strings.HasPrefix(key, "commits/") {
		want = s.entry.Commit
	}
	data, got, err := s.remote.GetVersion(ctx, key)
	if err != nil || got.Modified.IsZero() || !got.Modified.Truncate(time.Second).Equal(want.Modified.Truncate(time.Second)) || got.ETag != want.ETag || got.Size != want.Size || got.Size != int64(len(data)) {
		s.mismatch.Store(true)
	}
	if cache, ok := s.Store.(*store.MetadataCache); ok && err == nil {
		cache.RememberVerifiedRead(key, data)
	}
	return data, err
}

func statusHeaders(ctx context.Context, s store.Store, v *vault.Vault, dir string, workers int) ([]model.Snapshot, error) {
	remote, ok := s.(store.VersionedMetadata)
	if wrapped, yes := s.(*store.MetadataCache); yes {
		remote, ok = wrapped.Versions()
	}
	if !ok {
		return engine.ListSnapshots(ctx, s, v, workers)
	}
	commits, err := remote.ListVersions(ctx, "commits/")
	if err != nil {
		return nil, err
	}
	manifests, err := remote.ListVersions(ctx, "snapshots/")
	if err != nil {
		return nil, err
	}
	keys := sortedKeys(commits)
	folder := filepath.Join(dir, "status")
	path := verifyMetadataPath(folder, v)
	cached := loadStatusIndex(path, v)
	next := make(map[string]statusEntry)
	now := time.Now().UTC()
	type result struct {
		id       string
		entry    statusEntry
		reusable bool
	}
	out := make([]model.Snapshot, 0, len(keys))
	err = parallel.Each(ctx, min(2, workers), len(keys), func(ctx context.Context, i int) (result, error) {
		key := keys[i]
		id := strings.TrimPrefix(key, "commits/")
		c, m := commits[key], manifests["snapshots/"+id]
		valid := c.ETag != "" && m.ETag != "" && c.Size > 0 && m.Size > 0 && !c.Modified.IsZero() && !m.Modified.IsZero()
		old := cached[id]
		if valid && old.Commit == c && old.Manifest == m && !old.ReadAt.After(now) && old.ReadAt.After(now.Add(-24*time.Hour)) {
			return result{id, old, true}, nil
		}
		read := &statusRead{Store: s, remote: remote, entry: statusEntry{Commit: c, Manifest: m, ReadAt: now}}
		snap, err := engine.ReadSnapshotHeader(ctx, read, v, id)
		if err != nil {
			return result{}, err
		}
		read.entry.Created, read.entry.Host, read.entry.Job = snap.Created, snap.Host, snap.Job
		return result{id, read.entry, valid && !read.mismatch.Load()}, nil
	}, func(_ int, r result) error {
		if r.reusable && len(next) < verifyMetadataEntryLimit {
			next[r.id] = r.entry
		}
		out = append(out, model.Snapshot{ID: r.id, Created: r.entry.Created, Host: r.entry.Host, Job: r.entry.Job})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if maps.Equal(cached, next) {
		return out, nil
	}
	if data, e := json.Marshal(next); e == nil && len(data) <= verifyMetadataLimit {
		if sealed, e := v.Seal(statusDomain, data); e == nil {
			_ = writeVerificationFile(folder, path, sealed)
		}
	}
	return out, nil
}
