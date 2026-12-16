package store

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

type failedReplicaPut struct {
	Store
	key string
}

func (s failedReplicaPut) PutNew(ctx context.Context, key string, data []byte) error {
	if key == s.key {
		return errors.New("replica unavailable")
	}
	return s.Store.PutNew(ctx, key, data)
}

func TestReplicaPublishesCommitLastAndRetainsDeletedHistory(t *testing.T) {
	primary, err := New(t.Context(), Config{LocalPath: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer primary.(*localStore).Close()
	copyStore, err := New(t.Context(), Config{LocalPath: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer copyStore.(*localStore).Close()
	r := NewReplica(primary.(CASStore), copyStore)
	if err := r.PutNew(t.Context(), "repo/recovery-v1", []byte("header")); err != nil {
		t.Fatal(err)
	}
	if err := r.PutNew(t.Context(), "repo/phrase-recovery-v1", []byte("wrapped phrase key")); err != nil {
		t.Fatal(err)
	}
	if data, err := copyStore.Get(t.Context(), "repo/phrase-recovery-v1"); err != nil || string(data) != "wrapped phrase key" {
		t.Fatalf("phrase recovery was not replicated: %q, %v", data, err)
	}
	if _, err := r.Sync(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"packs/one", "indexes/one", "snapshots/one"} {
		if err := r.PutNew(t.Context(), key, []byte(key)); err != nil {
			t.Fatal(err)
		}
	}
	r.copy = failedReplicaPut{copyStore, "commits/one"}
	if err := r.PutNew(t.Context(), "commits/one", []byte("one")); err == nil {
		t.Fatal("primary commit published while replica was unavailable")
	}
	if _, err := primary.Get(t.Context(), "commits/one"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("primary commit exists: %v", err)
	}
	r.copy = copyStore
	if err := r.PutNew(t.Context(), "commits/one", []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := r.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := r.Delete(t.Context(), "packs/one"); err != nil {
		t.Fatal(err)
	}
	if _, err := primary.Get(t.Context(), "packs/one"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("primary pack remains: %v", err)
	}
	if data, err := copyStore.Get(t.Context(), "packs/one"); err != nil || string(data) != "packs/one" {
		t.Fatalf("replica pack was deleted: %q, %v", data, err)
	}
}

func TestReplicaReplaysInterruptedPackAndRejectsDifferentObject(t *testing.T) {
	primary, err := New(t.Context(), Config{LocalPath: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer primary.(*localStore).Close()
	copyStore, err := New(t.Context(), Config{LocalPath: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer copyStore.(*localStore).Close()
	r := NewReplica(primary.(CASStore), failedReplicaPut{copyStore, "packs/orphan"})
	if err := r.PutNew(t.Context(), "packs/orphan", []byte("pack")); err == nil {
		t.Fatal("replica failure was ignored")
	}
	if _, err := primary.Get(t.Context(), "packs/orphan"); err != nil {
		t.Fatal(err)
	}
	r.copy = copyStore
	if err := r.Ensure(t.Context(), "packs/orphan"); err != nil {
		t.Fatal(err)
	}
	if data, err := copyStore.Get(t.Context(), "packs/orphan"); err != nil || !bytes.Equal(data, []byte("pack")) {
		t.Fatalf("orphan pack not replicated: %q, %v", data, err)
	}
	if err := copyStore.PutNew(t.Context(), "indexes/one", []byte("different")); err != nil {
		t.Fatal(err)
	}
	if err := r.PutNew(t.Context(), "indexes/one", []byte("expected")); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("different existing replica object accepted: %v", err)
	}
}

func TestSyncDoesNotTrustListings(t *testing.T) {
	ctx := t.Context()
	s, err := New(ctx, Config{LocalPath: filepath.Join(t.TempDir(), "copy")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(*localStore).Close()
	key := "packs/fixture"
	data := []byte("expected bytes")
	if err := syncExact(ctx, s, key, data, true); err != nil {
		t.Fatal("missing listed object was not created", err)
	}
	noWrites := failedReplicaPut{s, key}
	if err := syncExact(ctx, noWrites, key, data, true); err != nil {
		t.Fatal("unnecessary upload", err)
	}
	if err := syncExact(ctx, noWrites, key, []byte("different data"), true); err == nil {
		t.Fatal("accepted corrupted content")
	}
	if err := syncExact(ctx, noWrites, key, data, false); err == nil {
		t.Fatal("ignored failed conditional write")
	}
}
