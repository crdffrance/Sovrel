package engine

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

type delayedReadback struct {
	store.Store
	release chan struct{}
	started chan struct{}
	first   atomic.Bool
	puts    atomic.Int32
	pages   atomic.Int32
	fail    bool
}

func (s *delayedReadback) S3PageWindow() int { return 4 }
func (s *delayedReadback) PutNew(ctx context.Context, key string, data []byte) error {
	if strings.HasPrefix(key, "packs/") {
		s.puts.Add(1)
	}
	if strings.HasPrefix(key, "pages/") {
		s.pages.Add(1)
	}
	return s.Store.PutNew(ctx, key, data)
}
func (s *delayedReadback) Get(ctx context.Context, key string) ([]byte, error) {
	data, err := s.Store.Get(ctx, key)
	if strings.HasPrefix(key, "indexes/") && err == nil && s.first.CompareAndSwap(false, true) {
		close(s.started)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.release:
		}
		if s.fail {
			data[0] ^= 1
		}
	}
	return data, err
}

// Hold the first index readback. Later packs may be prepared, but the
// manifest must not advertise chunks before their index is verified.
func TestDistantS3PackOrdering(t *testing.T) {
	for _, mode := range []string{"success", "corrupt", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			slow := &delayedReadback{Store: f.store, started: make(chan struct{}), release: make(chan struct{}), fail: mode == "corrupt"}
			b := writer{ctx: ctx, s: &uploadTiming{Store: slow}, v: f.vault, opt: f.opt, pending: make(map[string][]byte), snap: model.Snapshot{Host: "host", Job: "docs", Created: time.Now().UTC()}}
			var err error
			b.cache, err = openCache(ctx, slow, b.v, b.opt, &b.stats)
			if err != nil {
				t.Fatal(err)
			}
			defer b.cache.close()
			b.startPacks(4)
			defer b.stopPacks()
			if b.pageWindow() < 2 {
				t.Skip("limited memory")
			}
			ids := make([]string, min(b.pageWindow(), 3))
			for i := range ids {
				ids[i], err = b.chunk([]byte{byte(i + 1)}, true)
				if err != nil {
					t.Fatal(err)
				}
				b.snap.Entries = []model.Entry{{Kind: "file", Size: 1, Path: fmt.Sprintf("docs/%d", i), Mtime: b.snap.Created, Mode: 0600, Chunks: []string{ids[i]}}}
				if err = b.writePage(); err != nil {
					t.Fatal(err)
				}
				if i == 0 {
					select {
					case <-slow.started:
					case <-ctx.Done():
						t.Fatal("first pack not submitted")
					}
				}
			}
			if slow.pages.Load() != 0 || b.inflight != 1 || len(b.pending) != len(b.waitingPages)-1 {
				t.Fatal("unexpected staging or premature publication")
			}
			// Failure must not publish the front page even if a later pack finishes first.
			if mode != "success" {
				if err = b.flush(); err != nil {
					t.Fatal(err)
				}
				if err = b.collectPack(); err != nil {
					t.Fatal(err)
				}
				if b.inflight != 1 || slow.pages.Load() != 0 {
					t.Fatal("out-of-order completion bypassed the first index")
				}
			}
			if mode == "cancel" {
				cancel()
			} else {
				close(slow.release)
			}
			n := len(b.waitingPages)
			err = b.finishPages()
			if mode != "success" {
				if err == nil || slow.pages.Load() != 0 || len(b.snap.Pages) > 0 {
					t.Fatal("unverified page accepted", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if slow.puts.Load() != 2 || len(b.snap.Packs) != 2 || len(b.snap.Pages) != n || b.inflight != 0 || b.stats.PendingPackBytes != 0 {
				t.Fatal("wrong pack count or incomplete drain")
			}
			if err = loadPages(ctx, f.store, b.v, &b.snap); err != nil {
				t.Fatal(err)
			}
			if len(b.snap.Entries) != n {
				t.Fatal("missing entries")
			}
			for i, e := range b.snap.Entries {
				if e.Path != fmt.Sprintf("docs/%d", i) || e.Chunks[0] != ids[i] || e.PackRefs[0] != uint32(min(i, 1)) {
					t.Fatal("page or pack out of order", i, e)
				}
			}
		})
	}
}

func TestS3PageWindowRespectsWorkerAndSourceLimits(t *testing.T) {
	for _, workers := range []int{1, 2, 4, 16} {
		b := writer{s: &delayedReadback{}, packResults: make(chan packResult, workers)}
		if got := b.pageWindow(); got < 1 || got > min(4, workers) {
			t.Fatalf("window %d, workers %d", got, workers)
		}
		b.opt.PaceSource = func(context.Context, int) error { return nil }
		if got := b.pageWindow(); got != 1 {
			t.Fatal("paced source", got)
		}
		b.opt.PaceSource = nil
		b.s = nil
		if got := b.pageWindow(); got != 1 {
			t.Fatal("local store", got)
		}
	}
}

type shortLinkStore struct {
	store.Store
	calls int
}

func (s *shortLinkStore) S3ShortPacks() bool {
	s.calls++
	return s.calls == 1
}

func TestShortPackAndReturnToNormal(t *testing.T) {
	f := setup(t)
	link := &shortLinkStore{Store: f.store}
	ctx := t.Context()
	b := writer{ctx: ctx, s: &uploadTiming{Store: link}, v: f.vault, opt: f.opt, pending: make(map[string][]byte)}
	var err error
	b.cache, err = openCache(ctx, link, b.v, b.opt, &b.stats)
	if err != nil {
		t.Fatal(err)
	}
	defer b.cache.close()
	b.startPacks(2)
	defer b.stopPacks()
	for i := 1; i <= 12; i++ {
		x := make([]byte, 1<<20)
		x[0] = byte(i)
		if _, err = b.chunk(x, true); err != nil {
			t.Fatal(err)
		}
		if (b.pendingBytes == 0) != (i == 4 || i == 12) {
			t.Fatal(i, b.pendingBytes)
		}
	}
	for b.inflight > 0 {
		if err = b.collectPack(); err != nil {
			t.Fatal(err)
		}
	}
	if link.calls != 2 || b.stats.PendingPackBytes != 0 || b.stats.VerifiedBytes == 0 {
		t.Fatal(link.calls, b.stats)
	}
}
