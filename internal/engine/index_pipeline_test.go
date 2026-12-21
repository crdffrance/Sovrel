package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync/atomic"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
)

type stalledIndexStore struct {
	*indexBenchStore
	slow    string
	release chan struct{}
}

func (s *stalledIndexStore) Get(ctx context.Context, key string) ([]byte, error) {
	if key == s.slow {
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.indexBenchStore.Get(ctx, key)
}

// Deliver the first encrypted index after most of its peers. The writer
// must make progress without it and retain the correct pack mappings.
func TestPipelineIndexCompletionOrder(t *testing.T) {
	f := setup(t)
	const count = 40
	s := &stalledIndexStore{indexBenchStore: &indexBenchStore{objects: make(map[string][]byte)}, release: make(chan struct{})}
	want := make(map[string]string)
	var chunks []string
	for i := range count {
		bytes := []byte(fmt.Sprintf("test-data-%d", i))
		id := f.vault.ID("chunk", bytes)
		pack, err := WritePack(t.Context(), s, f.vault, map[string][]byte{id: bytes})
		if err != nil {
			t.Fatal(err)
		}
		want[id] = pack
		chunks = append(chunks, id)
	}
	indexes, err := s.List(t.Context(), "indexes/")
	if err != nil || len(indexes) != count {
		t.Fatalf("indexes=%d err=%v", len(indexes), err)
	}
	s.slow = indexes[0]
	// A missing index must still be repaired by reading its pack.
	delete(s.objects, indexes[1])
	f.opt.Workers = 2
	previous := -1
	f.opt.CacheProgress = func(done, total int) {
		if total != count || done != previous+1 {
			t.Fatalf("unexpected progress %d/%d after %d", done, total, previous)
		}
		previous = done
		if done == count-1 {
			close(s.release)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var stats model.Stats
	cache, err := openCache(ctx, s, f.vault, f.opt, &stats)
	if err != nil {
		t.Fatal(err)
	}
	cache.close()
	if previous != count || len(s.objects[indexes[1]]) == 0 || stats.VerifiedBytes == 0 {
		t.Fatal("repair or final checkpoint missing")
	}
	got, err := CachedChunkPacks(ctx, f.opt.CacheDir, f.vault, chunks)
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("wrong chunk mappings %d/%d: %v", len(got), len(want), err)
	}
}

func TestPipelineIndexFailure(t *testing.T) {
	for _, stage := range []string{"fetch", "apply", "cancel"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			first := make(chan struct{})
			var active atomic.Int32
			want := errors.New("stop")
			if stage == "cancel" {
				want = context.Canceled
			}
			err := pipelineIndexes(ctx, 2, 100, func(ctx context.Context, i int) (int, error) {
				active.Add(1)
				defer active.Add(-1)
				if i == 0 {
					close(first)
					<-ctx.Done()
					return i, ctx.Err()
				}
				<-first
				switch stage {
				case "fetch":
					return i, want
				case "cancel":
					cancel()
				}
				return i, nil
			}, func(i, value int) error {
				if stage != "apply" || i != 1 || i != value {
					t.Fatalf("unexpected apply %d/%d", i, value)
				}
				return want
			})
			if !errors.Is(err, want) || active.Load() != 0 {
				t.Fatalf("failure=%v active=%d", err, active.Load())
			}
		})
	}
}

// Isolate queueing with identical deterministic GET delays in both paths.
func BenchmarkIndexTailLatency(b *testing.B) {
	for _, ordered := range []bool{true, false} {
		importAll := pipelineIndexes[int]
		name := "completion"
		if ordered {
			importAll = parallel.Each[int]
			name = "ordered"
		}
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				var count int
				err := importAll(b.Context(), 4, 64, func(ctx context.Context, i int) (int, error) {
					if i%8 == 0 {
						time.Sleep(12 * time.Millisecond)
					} else {
						time.Sleep(time.Millisecond)
					}
					return i, ctx.Err()
				}, func(i, value int) error {
					if i != value {
						b.Fatalf("out-of-sync index %d vs %d", i, value)
					}
					count++
					return nil
				})
				if err != nil || count != 64 {
					b.Fatalf("count=%d, error=%v", count, err)
				}
			}
		})
	}
}
