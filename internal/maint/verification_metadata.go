package maint

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

const (
	verifyMetadataDomain      = "local/s3-verification-metadata/v1"
	verifyMetadataLimit       = 32 << 20
	verifyMetadataFileLimit   = 48 << 20
	verifyMetadataObjectLimit = 4 << 20
	verifyMetadataEntryLimit  = 100000
)

type cachedMetadata struct {
	Version store.ObjectVersion
	ReadAt  time.Time
	Data    []byte
}

type listedMetadata struct {
	once     sync.Once
	versions map[string]store.ObjectVersion
	err      error
}

// verificationStore is used only for rolling verification under the repository
// lock. Object authentication and cross-checks still run on cache hits.
type verificationStore struct {
	store.Store
	remote    store.VersionedMetadata
	listings  map[string]*listedMetadata
	cached    map[string]cachedMetadata
	readSince time.Time
	now       time.Time

	mu      sync.Mutex
	used    int
	dirty   bool
	checked map[string]cachedMetadata
}

func verifyMetadataPath(dir string, v *vault.Vault) string {
	return filepath.Join(dir, "s3-metadata-"+v.ID("local/cache", nil)+".bin")
}

func loadVerificationMetadata(dir string, v *vault.Vault) map[string]cachedMetadata {
	info, err := os.Lstat(verifyMetadataPath(dir, v))
	if err != nil || !info.Mode().IsRegular() || info.Size() > verifyMetadataFileLimit {
		return nil
	}
	f, err := os.Open(verifyMetadataPath(dir, v))
	if err != nil {
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, verifyMetadataFileLimit+1))
	if err != nil || len(data) > verifyMetadataFileLimit {
		return nil
	}
	data, err = v.Open(verifyMetadataDomain, data)
	if err != nil {
		return nil
	}
	var records map[string]cachedMetadata
	if err := json.Unmarshal(data, &records); err != nil {
		return nil
	}
	return records
}

func newVerificationStore(s store.Store, v *vault.Vault, dir string, days int, now time.Time) (*verificationStore, bool) {
	remote, ok := s.(store.VersionedMetadata)
	if cache, yes := s.(*store.MetadataCache); yes {
		remote, ok = cache.Versions()
	}
	if !ok {
		return nil, false
	}
	return &verificationStore{
		Store: s, remote: remote,
		listings: map[string]*listedMetadata{"commits/": {}, "indexes/": {}, "snapshots/": {}, "pages/": {}},
		cached:   loadVerificationMetadata(dir, v), checked: make(map[string]cachedMetadata),
		now: now, readSince: now.AddDate(0, 0, -min(days, 7)),
	}, true
}

func (s *verificationStore) inventory(ctx context.Context, prefix string) (map[string]store.ObjectVersion, error) {
	listing := s.listings[prefix]
	listing.once.Do(func() { listing.versions, listing.err = s.remote.ListVersions(ctx, prefix) })
	return listing.versions, listing.err
}

func (s *verificationStore) List(ctx context.Context, prefix string) ([]string, error) {
	if s.listings[prefix] == nil {
		return s.Store.List(ctx, prefix)
	}
	versions, err := s.inventory(ctx, prefix)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(versions))
	for key := range versions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, nil
}

func metadataMatches(version store.ObjectVersion, record cachedMetadata) bool {
	return version.ETag != "" && !version.Modified.IsZero() && version.Size > 0 &&
		version.Size == int64(len(record.Data)) && version == record.Version
}

func (s *verificationStore) Get(ctx context.Context, key string) (result []byte, resultErr error) {
	if cache, ok := s.Store.(*store.MetadataCache); ok {
		defer func() {
			if resultErr == nil {
				cache.RememberVerifiedRead(key, result)
			}
		}()
	}
	namespace, _, _ := strings.Cut(key, "/")
	prefix := namespace + "/"
	if s.listings[prefix] == nil {
		return s.Store.Get(ctx, key)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	versions, err := s.inventory(ctx, prefix)
	if err != nil {
		return nil, err
	}
	current := versions[key]
	cached := s.cached[key]
	if metadataMatches(current, cached) && cached.ReadAt.After(s.readSince) && !cached.ReadAt.After(s.now) {
		s.remember(key, cached, false)
		return cached.Data, nil
	}
	data, version, err := s.remote.GetVersion(ctx, key)
	// S3 listing timestamps can have sub-second precision. GET uses the HTTP
	// Last-Modified header, which reports seconds. Retain the full listing
	// timestamp for comparisons between verification runs.
	if err == nil && !version.Modified.IsZero() &&
		current.Modified.Truncate(time.Second).Equal(version.Modified.Truncate(time.Second)) {
		version.Modified = current.Modified
		if metadataMatches(current, cachedMetadata{Version: version, Data: data}) {
			s.remember(key, cachedMetadata{Version: current, ReadAt: s.now, Data: data}, true)
		}
	}
	return data, err
}

func (s *verificationStore) remember(key string, record cachedMetadata, newRead bool) {
	if len(record.Data) > verifyMetadataObjectLimit {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.checked[key]; ok {
		return
	}
	// Include room for entry bookkeeping as well as payloads.
	size := len(record.Data) + 256
	if s.used+size <= verifyMetadataLimit && len(s.checked) < verifyMetadataEntryLimit {
		s.checked[key] = record
		s.used += size
		s.dirty = s.dirty || newRead
	}
}

// A local cache failure never prevents an integrity check. Save data only
// after the entire pass has succeeded; fetched bytes may otherwise be invalid.
func (s *verificationStore) save(dir string, v *vault.Vault) {
	if !s.dirty && len(s.cached) == len(s.checked) {
		return
	}
	if len(s.checked) == 0 {
		_ = os.Remove(verifyMetadataPath(dir, v))
		return
	}
	data, err := json.Marshal(s.checked)
	if err != nil || len(data)+1024 > verifyMetadataFileLimit {
		return
	}
	data, err = v.Seal(verifyMetadataDomain, data)
	if err == nil {
		_ = writeVerificationFile(dir, verifyMetadataPath(dir, v), data)
	}
}
