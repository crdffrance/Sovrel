package engine

import (
	"context"
	"errors"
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
