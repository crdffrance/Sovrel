package engine

import (
	"context"
	"errors"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalReaderEvidence(t *testing.T) {
	b := writer{}
	for range 3 {
		b.observeReadBatch(100, 10*time.Millisecond)
	}
	if !b.localReadsFast() {
		t.Fatal("ignored local latency")
	}
	b.stats.IOPressure = true
	if b.localReadsFast() {
		t.Fatal("ignored pressure")
	}
	b.stats.IOPressure = false
	b.observeReadBatch(64, time.Second)
	if b.localReadsFast() || !b.slowRead {
		t.Fatal("ignored slow read")
	}
}

type pipelineProbe struct {
	store.Store
	puts      atomic.Int32
	readbacks atomic.Int32
	state     string
	unblocked chan struct{}
}

func (s *pipelineProbe) S3Pipeline() bool { return true }
func (s *pipelineProbe) PutNew(ctx context.Context, key string, data []byte) error {
	err := s.Store.PutNew(ctx, key, data)
	if err == nil && strings.HasPrefix(key, "packs/") && s.puts.Add(1) == 3 {
		close(s.unblocked)
	}
	return err
}
func (s *pipelineProbe) Get(ctx context.Context, key string) ([]byte, error) {
	if strings.HasPrefix(key, "packs/") && s.readbacks.Add(1) <= 2 {
		select {
		case <-s.unblocked:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	b, e := s.Store.Get(ctx, key)
	if e == nil && strings.HasPrefix(key, s.state+"/") {
		b[0] ^= 1
	}
	return b, e
}
func TestS3PipelineReadbackGate(t *testing.T) {
	for _, mode := range []string{"success", "packs", "indexes", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			s := &pipelineProbe{Store: f.store, state: mode, unblocked: make(chan struct{})}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			b := writer{s: &uploadTiming{Store: s}, ctx: ctx, v: f.vault, opt: f.opt, pending: map[string][]byte{}, snap: model.Snapshot{Host: "host", Job: "docs"}}
			var err error
			b.cache, err = openCache(ctx, s, b.v, b.opt, &b.stats)
			if err != nil {
				t.Fatal(err)
			}
			defer b.cache.close()
			b.startPacks(2)
			defer b.stopPacks()
			if b.readbacks == nil {
				t.Skip("limited memory")
			}
			for i := range 3 {
				if _, err = b.chunk([]byte{byte(i + 1)}, true); err != nil {
					t.Fatal(err)
				}
				if err = b.flush(); err != nil {
					t.Fatal(err)
				}
				if mode == "cancel" && i == 1 {
					cancel()
					break
				}
			}
			for b.inflight > 0 {
				if err = b.collectPack(); err != nil {
					break
				}
			}
			if mode == "success" {
				if err != nil || b.packs != 3 || b.stats.PendingPackBytes != 0 || s.puts.Load() != 3 {
					t.Fatal(err, b.packs)
				}
			} else if err == nil || b.packs != 0 || errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("unverified pack accepted or stalled", err)
			}
		})
	}
}
