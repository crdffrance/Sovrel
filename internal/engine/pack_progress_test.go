package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

type progressStore struct{ store.Store }

func (progressStore) PutNew(_ context.Context, key string, _ []byte) error {
	if key == "packs/existing" {
		return store.ErrExists
	}
	return nil
}

func TestSlowPackProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		u := &uploadTiming{Store: progressStore{}}
		b := writer{ctx: ctx, s: u, stats: model.Stats{ProcessedBytes: 500}}
		calls := 0
		b.opt.Progress = func(st model.Stats) {
			want := int64(0)
			if calls >= 2 {
				want = 10
			}
			if st.PackWait != time.Duration(calls)*time.Second || st.UploadedBytes != want || st.ProcessedBytes != 500 || st.VerifiedBytes != 0 {
				t.Fatalf("tick %d: %+v", calls, st)
			}
			calls++
			if calls == 4 {
				cancel()
			}
		}
		go func() {
			time.Sleep(1500 * time.Millisecond)
			_ = u.PutNew(ctx, "packs/one", make([]byte, 10))
			_ = u.PutNew(ctx, "indexes/one", make([]byte, 20))
			_ = u.PutNew(ctx, "packs/existing", make([]byte, 30))
		}()
		if err := b.collectPack(); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Second)
		if calls != 4 || b.stats.PackWait != 0 {
			t.Fatal(calls, b.stats)
		}
	})
}

type heldPackStore struct {
	store.Store
	ready <-chan struct{}
}

func (s heldPackStore) PutNew(ctx context.Context, key string, data []byte) error {
	if strings.HasPrefix(key, "packs/") {
		select {
		case <-s.ready:
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
			return errors.New("no progress before pack completion")
		}
	}
	return s.Store.PutNew(ctx, key, data)
}

func TestLiveLargeFileBounds(t *testing.T) {
	f := setup(t)
	data := make([]byte, 4*targetPack)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(f.source, "large"), data)
	ready := make(chan struct{})
	f.store = heldPackStore{f.store, ready}
	f.opt.Workers = 1
	seen := false
	f.opt.Progress = func(st model.Stats) {
		if st.FileSize != 0 {
			if st.FileSize != int64(len(data)) || st.FileStart != 0 || st.ProcessedBytes > st.FileSize {
				t.Fatal(st)
			}
			if st.ProcessedBytes > 0 && !seen {
				close(ready)
				seen = true
			}
		}
	}
	_, st := f.backup(t)
	if !seen || st.FileSize != 0 || st.FileStart != 0 || st.ProcessedBytes != int64(len(data)) {
		t.Fatal("invalid live bounds", seen, st)
	}
}

func TestPayloadPressureRecovery(t *testing.T) {
	const unit = targetPack + maxChunk
	limit := payloadBudget(0, 4, 1<<30, false)
	if limit != 4*unit || payloadBudget(limit, 4, 1<<30, true) != unit || payloadBudget(limit, 4, 96<<20, false) != unit || payloadBudget(unit, 4, 1<<30, false) != 2*unit || payloadBudget(unit, 1, 1<<30, false) != unit {
		t.Fatal("incorrect pressure response")
	}
}

func TestLargePipelineBoundaries(t *testing.T) {
	f := setup(t)
	data := make([]byte, 4*targetPack+1234)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	// Exercise repeated blocks and lookups across authenticated pack boundaries.
	copy(data[2*targetPack:], data[:2*targetPack])
	write(t, filepath.Join(f.source, "big"), data)
	f.opt.Workers = 4
	first, stats := f.backup(t)
	if stats.ReusedBytes == 0 || stats.ReadBytes != int64(len(data)) {
		t.Fatal(stats)
	}
	f.opt.Workers = 1
	write(t, filepath.Join(f.source, "copy"), data)
	second, stats := f.backup(t)
	if stats.UploadedBytes != 0 || !slices.Equal(first.Entries[1].Chunks, second.Entries[2].Chunks) {
		t.Fatal("chunk boundaries or dedup changed", stats)
	}
}
