package maint

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"sovrel.local/sovrel/internal/store"
	"testing"
)

func TestRepairPreservesHistoryAndRefusesRaces(t *testing.T) {
	r := setup(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	current := r.snapshot(t, "mac", "docs", 1, nil)
	expired := r.snapshot(t, "mac", "docs", 45, nil)
	pending := r.snapshot(t, "mac", "docs", 2, nil)
	dest, err := store.New(ctx, store.Config{LocalPath: filepath.Join(r.dir, "replica")})
	must(err)
	defer dest.(io.Closer).Close()
	cas := r.s.(store.CASStore)
	_, err = store.NewReplica(cas, dest).Sync(ctx, 2)
	must(err)
	must(Verify(ctx, r.s, r.v, r.dir, 30, true))
	must(markID(ctx, r.s, r.v, "expired/", expired))
	must(markID(ctx, r.s, r.v, "retiring/", pending))
	for _, id := range []string{expired, pending} {
		must(r.s.Delete(ctx, "commits/"+id))
	}
	must(r.s.Delete(ctx, "snapshots/"+expired))
	key := "snapshots/" + current
	original, err := r.s.Get(ctx, key)
	must(err)
	bad := []byte("truncated")
	must(cas.Replace(ctx, key, original, bad))
	run := func(copy store.Store, guard func() error) (int, error) {
		return Repair(ctx, cas, copy, r.v, r.dir, 2, true, guard, nil)
	}
	if n, e := run(setup(t).s, func() error { return nil }); n != 0 || e == nil {
		t.Fatal("accepted other repository")
	}
	if n, e := run(dest, func() error { return context.Canceled }); n != 0 || !errors.Is(e, context.Canceled) {
		t.Fatal(n, e)
	}
	if n, e := run(dest, func() error { return cas.Replace(ctx, key, bad, original) }); n != 0 || e == nil {
		t.Fatal("overwrote concurrent change", n, e)
	}
	b, e := r.s.Get(ctx, key)
	must(e)
	if !bytes.Equal(b, original) {
		t.Fatal("concurrent update lost")
	}
	must(cas.Replace(ctx, key, original, bad))
	if n, e := run(dest, func() error { return nil }); n != 1 || e != nil {
		t.Fatal(n, e)
	}
	for _, id := range []string{expired, pending} {
		if _, e := r.s.Get(ctx, "commits/"+id); !errors.Is(e, store.ErrNotFound) {
			t.Fatal("resurrected deleted generation", id)
		}
	}
	must(Verify(ctx, r.s, r.v, r.dir, 30, true))
}
