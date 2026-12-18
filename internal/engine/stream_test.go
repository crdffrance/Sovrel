package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func TestStreamCommittedDirectory(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	n := entriesPerPage + 100
	if os.Getenv("SOVREL_MILLION") == "1" {
		n = 1000000
	}
	b := writer{ctx: ctx, s: f.store, v: f.vault, opt: f.opt, snap: model.Snapshot{Host: "host", Job: "docs", Created: time.Now().UTC()}}
	b.opt.Compression = "auto"
	for i := 0; i < n; i++ {
		if len(b.snap.Entries) == 0 {
			b.snap.Entries = make([]model.Entry, 0, entriesPerPage)
		}
		b.snap.Entries = append(b.snap.Entries, model.Entry{Kind: "file", Path: fmt.Sprintf("docs/%08d", i), Mtime: b.snap.Created, Mode: 0600})
		if len(b.snap.Entries) == entriesPerPage || i == n-1 {
			if err := b.writePage(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := publish(ctx, b.s, b.v, &b.snap, &b.stats, "auto"); err != nil {
		t.Fatal(err)
	}
	for _, scope := range [][2]string{{"host", ""}, {"other", "docs"}, {"host", "other"}} {
		if err := VisitSourceEntries(ctx, f.store, f.vault, b.snap.ID, scope[0], scope[1], func([]model.Entry) error {
			t.Fatal("cross-source entry disclosed")
			return nil
		}); err == nil {
			t.Fatal("unexpected access")
		}
	}
	count := 0
	runtime.GC()
	start := time.Now()
	var peak uint64
	walk := func(ctx context.Context, fn func([]model.Entry) error) error {
		return VisitSnapshotEntries(ctx, f.store, f.vault, b.snap.ID, fn)
	}
	if err := walk(ctx, func(page []model.Entry) error {
		if len(page) > entriesPerPage {
			t.Fatal("unbounded batch")
		}
		for _, entry := range page {
			if entry.Path != fmt.Sprintf("docs/%08d", count) {
				t.Fatalf("bad entry %d", count)
			}
			count++
		}
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		peak = max(peak, m.HeapAlloc)
		return nil
	}); err != nil || count != n {
		t.Fatal(count, err)
	}
	t.Logf("read %d entries in %d authenticated pages in %s, max sampled Go heap %.1f MiB", count, len(b.snap.Pages), time.Since(start), float64(peak)/(1<<20))
	short, cancel := context.WithCancel(ctx)
	defer cancel()
	calls := 0
	if err := walk(short, func([]model.Entry) error { calls++; cancel(); return nil }); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatal("cancellation", calls, err)
	}
	if err := f.store.Delete(ctx, "pages/"+b.snap.Pages[1]); err != nil {
		t.Fatal(err)
	}
	stop := errors.New("one page")
	if err := walk(ctx, func([]model.Entry) error { return stop }); err != stop {
		t.Fatal("read beyond limit", err)
	}
	if err := walk(ctx, func([]model.Entry) error { return nil }); err == nil {
		t.Fatal("missing page accepted")
	}
	if err := f.store.Delete(ctx, "commits/"+b.snap.ID); err != nil {
		t.Fatal(err)
	}
	if err := walk(ctx, func([]model.Entry) error { t.Fatal("uncommitted data"); return nil }); err == nil {
		t.Fatal("missing commit accepted")
	}
}
