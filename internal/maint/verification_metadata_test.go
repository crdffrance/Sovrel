package maint

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

type versionedTestStore struct {
	store.Store
	mu       sync.Mutex
	gets     map[string]int
	omitETag bool
}

func (s *versionedTestStore) version(data []byte) store.ObjectVersion {
	version := store.ObjectVersion{Size: int64(len(data)), Modified: time.Unix(1600000000, 123456000).UTC()}
	if !s.omitETag {
		version.ETag = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	return version
}

func (s *versionedTestStore) Get(ctx context.Context, key string) ([]byte, error) {
	data, _, err := s.GetVersion(ctx, key)
	return data, err
}

func (s *versionedTestStore) GetVersion(ctx context.Context, key string) ([]byte, store.ObjectVersion, error) {
	s.mu.Lock()
	s.gets[key]++
	s.mu.Unlock()
	data, err := s.Store.Get(ctx, key)
	version := s.version(data)
	version.Modified = version.Modified.Truncate(time.Second)
	return data, version, err
}

func (s *versionedTestStore) ListVersions(ctx context.Context, prefix string) (map[string]store.ObjectVersion, error) {
	keys, err := s.Store.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	out := make(map[string]store.ObjectVersion)
	for _, key := range keys {
		data, err := s.Store.Get(ctx, key)
		if err != nil {
			return nil, err
		}
		out[key] = s.version(data)
	}
	return out, nil
}

func TestRollingS3MetadataCacheReadsChangedData(t *testing.T) {
	for _, scenario := range []string{"modified", "removed", "damaged local cache", "missing ETag", "expired cache"} {
		t.Run(scenario, func(t *testing.T) {
			r := setup(t)
			pack := r.chunks(t, "data")
			id := r.snapshot(t, "host", "files", 0, []model.Entry{r.file("file", "data")})
			dir := filepath.Join(r.dir, "verification")
			s := &versionedTestStore{Store: r.s, gets: make(map[string]int)}
			verify := func(full bool) error { return Verify(t.Context(), s, r.v, dir, 30, full, 4) }
			manifest := "snapshots/" + id
			metadata := []string{"indexes/" + pack, "commits/" + id, manifest}
			if err := verify(false); err != nil {
				t.Fatal(err)
			}
			if err := verify(false); err != nil {
				t.Fatal(err)
			}
			for _, key := range metadata {
				if s.gets[key] != 1 {
					t.Fatalf("%s had %d GETs across cold and warm runs", key, s.gets[key])
				}
			}
			if err := verify(true); err != nil {
				t.Fatal(err)
			}
			for _, key := range append(metadata, "packs/"+pack) {
				if s.gets[key] != 2 {
					t.Fatalf("full verify did not reread %s", key)
				}
			}
			switch scenario {
			case "modified":
				body, err := r.s.Get(t.Context(), manifest)
				if err != nil {
					t.Fatal(err)
				}
				changed := append([]byte(nil), body...)
				changed[len(changed)-1] ^= 1
				if err := r.s.(store.CASStore).Replace(t.Context(), manifest, body, changed); err != nil {
					t.Fatal(err)
				}
			case "removed":
				if err := r.s.Delete(t.Context(), manifest); err != nil {
					t.Fatal(err)
				}
			case "damaged local cache":
				if err := os.WriteFile(verifyMetadataPath(dir, r.v), []byte("damaged"), 0600); err != nil {
					t.Fatal(err)
				}
			case "missing ETag":
				s.omitETag = true
			case "expired cache":
				records := loadVerificationMetadata(dir, r.v)
				for k, rec := range records {
					rec.ReadAt = rec.ReadAt.AddDate(0, 0, -8)
					records[k] = rec
				}
				cached := verificationStore{dirty: true, checked: records}
				cached.save(dir, r.v)
			}
			err := verify(false)
			wantError := scenario == "modified" || scenario == "removed"
			if wantError != (err != nil) || wantError && !strings.Contains(err.Error(), id) {
				t.Fatalf("unexpected verification result: %v", err)
			}
			if s.gets[manifest] != 3 {
				t.Fatalf("suspect manifest was not reread: %d GETs", s.gets[manifest])
			}
		})
	}
}

func TestCleanupCacheAndAccessErrors(t *testing.T) {
	r := setup(t)
	pack := r.chunks(t, "data")
	id := r.snapshot(t, "host", "files", 0, []model.Entry{r.file("file", "data")})
	s := &versionedTestStore{Store: r.s, gets: make(map[string]int)}
	for i := 0; i < 2; i++ {
		wrapped := store.NewMetadataCache(s, 64<<20)
		if err := Verify(t.Context(), wrapped, r.v, r.dir, 30, false, 2); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"indexes/" + pack, "snapshots/" + id, "commits/" + id} {
			if _, err := wrapped.Get(t.Context(), key); err != nil || s.gets[key] != 1 {
				t.Fatal(key, s.gets, err)
			}
		}
	}
	failIntegrity(t.Context(), r.s, r.v, fmt.Errorf("read: %w", os.ErrPermission))
	if blocked, e := latched(t.Context(), r.s); e != nil || blocked {
		t.Fatal(e, blocked)
	}
	if e := Verify(t.Context(), s, r.v, r.dir, 30, false, 2); e != nil {
		t.Fatal(e)
	}
}
func TestCompressedLedgerRestart(t *testing.T) {
	r := setup(t)
	state := cycle{Checked: map[string]bool{}}
	for i := 0; i < 20000; i++ {
		state.Checked[fmt.Sprintf("%064x", i)] = true
	}
	if err := saveCycle(r.dir, r.v, state); err != nil {
		t.Fatal(err)
	}
	got, err := loadCycle(r.dir, r.v)
	if err != nil || len(got.Checked) != len(state.Checked) {
		t.Fatal(err, len(got.Checked))
	}
}

func TestLedgerBeyondLegacyLimit(t *testing.T) {
	if os.Getenv("SOVREL_LARGE_TEST") != "1" {
		t.Skip("requires large ledger fixture")
	}
	r := setup(t)
	const count = 950000
	state := cycle{Checked: make(map[string]bool, count), Committed: map[string]bool{strings.Repeat("a", 64): true}}
	for i := range count {
		state.Checked[fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprint(i))))] = true
	}
	if count*72 <= maxCycleLedgerSize {
		t.Fatal("fixture too small")
	}
	if err := saveCycle(r.dir, r.v, state); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(ledgerFile(r.dir, r.v))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("ledger records=%d size=%d", count, st.Size())
	old := readRollbackLedger(t, r)
	if len(old.Committed) != 1 || !old.Committed[strings.Repeat("a", 64)] || len(old.Checked) != 0 {
		t.Fatal("legacy reader must retain complete history and conservatively recheck packs")
	}
	got, err := loadCycle(r.dir, r.v)
	if err != nil || len(got.Checked) != count {
		t.Fatal(err, len(got.Checked))
	}
	for key := range state.Checked {
		if !got.Checked[key] {
			t.Fatal("lost ledger entry")
		}
	}
	// The v1 schema has no compact representation for known commits.
	// An update must fail explicitly instead of dropping those witnesses.
	if err := saveCycle(r.dir, r.v, cycle{Committed: state.Checked}); err == nil || !strings.Contains(err.Error(), "rollback limit") {
		t.Fatal("oversized commit history was not refused", err)
	}
	if !readRollbackLedger(t, r).Committed[strings.Repeat("a", 64)] {
		t.Fatal("oversized commit history replaced the last good ledger")
	}
}
