package maint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

type interruptedVerification struct {
	store.Store
	when    string
	failed  bool
	problem error
}

func (s *interruptedVerification) Get(ctx context.Context, key string) ([]byte, error) {
	if (!s.failed || s.when != "" && strings.HasPrefix(s.when, "packs/")) && key == s.when {
		s.failed = true
		return nil, s.problem
	}
	return s.Store.Get(ctx, key)
}
func (s *interruptedVerification) PutNew(ctx context.Context, key string, b []byte) error {
	if s.when == "" && strings.HasPrefix(key, "packs/") {
		s.when = key
	}
	return s.Store.PutNew(ctx, key, b)
}
func TestAuditReadFailure(t *testing.T) {
	for _, e := range []error{os.ErrPermission, context.DeadlineExceeded} {
		r := setup(t)
		pack := r.chunks(t, "abcdef")
		r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("file", "abcdef")})
		ctx := t.Context()
		cache := t.TempDir()
		remote := &interruptedVerification{r.s, "indexes/" + pack, false, e}
		if err := Verify(ctx, remote, r.v, cache, 30, false, 1); !errors.Is(err, e) {
			t.Fatal(err)
		}
		flag, err := latched(ctx, r.s)
		if err != nil {
			t.Fatal(err)
		}
		second := Verify(ctx, r.s, r.v, cache, 30, false, 1)
		if flag || second != nil {
			t.Fatal(flag, second)
		}
		t.Logf("first=%s, persistent integrity failure=%t, next with normal access=%v", e, flag, second)
		if err = Verify(ctx, r.s, r.v, cache, 30, true, 1); err != nil {
			t.Fatal(err)
		}
	}
}
func metaGets(s *versionedTestStore) int {
	n := 0
	for k, m := range s.gets {
		if strings.HasPrefix(k, "commits/") || strings.HasPrefix(k, "snapshots/") || strings.HasPrefix(k, "indexes/") {
			n += m
		}
	}
	return n
}
func TestAuditPruneRetry(t *testing.T) {
	r := setup(t)
	ctx := t.Context()
	cache := t.TempDir()
	r.chunks(t, "old", "good")
	expired := r.snapshot(t, "nas", "docs", 40, []model.Entry{r.file("a", "old")})
	keep := r.snapshot(t, "nas", "docs", 0, []model.Entry{r.file("a", "good")})
	for i := 0; i < 30; i++ {
		value := fmt.Sprint("data", i)
		r.chunks(t, value)
		r.snapshot(t, "nas", fmt.Sprint("job", i), 0, []model.Entry{r.file("file", value)})
	}
	s := &versionedTestStore{Store: r.s, gets: make(map[string]int)}
	verify := func(base store.Store) {
		if e := Verify(ctx, base, r.v, cache, 30, false, 1); e != nil {
			t.Fatal(e)
		}
	}
	verify(s)
	n := metaGets(s)
	verify(s)
	m := metaGets(s)
	t.Logf("metadata GETs cold verify=%d warm=%d", n, m-n)
	retry := func(base store.Store) error {
		cached := store.NewMetadataCache(base, 64<<20)
		verify(cached)
		return Prune(ctx, cached, r.v, "nas", map[string]int{"docs": 7}, true, io.Discard, 1)
	}
	fault := &interruptedVerification{s, "", false, context.DeadlineExceeded}
	if err := retry(fault); !fault.failed || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	j := metaGets(s)
	for _, snap := range []string{expired, keep} {
		if _, e := engine.ReadSnapshot(ctx, r.s, r.v, snap); e != nil {
			t.Fatal(e)
		}
	}
	if err := retry(s); err != nil {
		t.Fatal(err)
	}
	if metaGets(s)-j >= j-m {
		t.Fatal("unchanged metadata was downloaded again")
	}
	t.Logf("GETs before interruption=%d, repeated after timeout=%d, both snapshots accessible before retry", j-m, metaGets(s)-j)
	dest := t.TempDir()
	if err := Restore(ctx, r.s, r.v, keep, "", dest, 1); err != nil {
		t.Fatal(err)
	}
	b, e := os.ReadFile(filepath.Join(dest, "a"))
	if e != nil || string(b) != "good" {
		t.Fatalf("restore %s %v", b, e)
	}
	if err := Verify(ctx, r.s, r.v, cache, 30, true, 1); err != nil {
		t.Fatal(err)
	}
}
