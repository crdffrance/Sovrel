package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

// In-memory objects keep filesystem publication costs out of the latency
// model. Count logical store calls including readback, not HTTP pages.
// No store operation here issues a HEAD request. SQLite is the real cache.
type indexBenchStore struct {
	mu                           sync.Mutex
	objects                      map[string][]byte
	delay                        time.Duration
	gets, indexGets, puts, lists int64
}

func (s *indexBenchStore) Get(ctx context.Context, key string) ([]byte, error) {
	time.Sleep(s.delay)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gets++
	if strings.HasPrefix(key, "indexes/") {
		s.indexGets++
	}
	data, ok := s.objects[key]
	if !ok {
		return nil, store.ErrNotFound
	}
	return bytes.Clone(data), nil
}

func (s *indexBenchStore) PutNew(ctx context.Context, key string, data []byte) error {
	time.Sleep(s.delay)
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts++
	if _, ok := s.objects[key]; ok {
		return store.ErrExists
	}
	s.objects[key] = bytes.Clone(data)
	return nil
}

func (s *indexBenchStore) List(ctx context.Context, prefix string) ([]string, error) {
	time.Sleep(s.delay)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lists++
	var keys []string
	for k := range s.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys, nil
}

func (s *indexBenchStore) Delete(context.Context, string) error {
	return errors.New("unexpected delete during backup")
}

const indexBenchDelay = 2 * time.Millisecond

func indexBenchCount(b *testing.B, minCount, maxCount int) int {
	b.Helper()
	count := 256
	if value := os.Getenv("SOVREL_BENCH_INDEXES"); value != "" {
		var err error
		count, err = strconv.Atoi(value)
		if err != nil || count < minCount || count > maxCount {
			b.Fatalf("SOVREL_BENCH_INDEXES must be between %d and %d", minCount, maxCount)
		}
	}
	return count
}

// SOVREL_BENCH_INDEXES=3566 go test ./internal/engine -run '^$' -bench '^BenchmarkSingleFileIndexSync$' -benchtime=1x -count=3
// Model a new job on a repository containing unrelated encrypted packs.
// Generating the repository and checking the resulting bytes are not timed.
func BenchmarkSingleFileIndexSync(b *testing.B) {
	count := indexBenchCount(b, 0, 100000)
	payload := []byte("15 2 * * * /usr/local/bin/example\n")
	for _, state := range []string{"cold", "interrupted", "warm"} {
		b.Run(fmt.Sprintf("indexes=%d/delay=%s/%s", count, indexBenchDelay, state), func(b *testing.B) {
			b.StopTimer()
			var gets, idx, puts, lists int64
			for range b.N {
				f := setup(b)
				f.opt.Workers = 2
				f.opt.StreamManifest = true
				ctx := b.Context()
				if err := os.WriteFile(filepath.Join(f.source, "crontab"), payload, 0600); err != nil {
					b.Fatal(err)
				}
				seed := &indexBenchStore{objects: make(map[string][]byte)}
				for i := range count {
					part := []byte(fmt.Sprintf("unrelated-%d", i))
					if _, err := WritePack(ctx, seed, f.vault, map[string][]byte{f.vault.ID("chunk", part): part}); err != nil {
						b.Fatal(err)
					}
				}
				switch state {
				case "interrupted":
					aborted, cancel := context.WithCancel(ctx)
					opt := f.opt
					opt.SourceScanned = func(model.Stats) { cancel() }
					_, _, err := Backup(aborted, seed, f.vault, opt, f.job)
					cancel()
					if !errors.Is(err, context.Canceled) {
						b.Fatalf("expected interruption, got %v", err)
					}
				case "warm":
					if _, _, err := Backup(ctx, seed, f.vault, f.opt, f.job); err != nil {
						b.Fatal(err)
					}
				}
				s := &indexBenchStore{objects: seed.objects, delay: indexBenchDelay}
				b.StartTimer()
				point, stats, err := Backup(ctx, s, f.vault, f.opt, f.job)
				b.StopTimer()
				if err != nil || stats.Files != 1 || point.OmittedEntries() != 0 || (state == "warm" && stats.UploadedBytes != 0) {
					b.Fatalf("backup: %+v, %v", stats, err)
				}
				gets += s.gets
				idx += s.indexGets
				puts += s.puts
				lists += s.lists
				snap, err := ReadSnapshot(ctx, seed, f.vault, point.ID)
				if err != nil || len(snap.Packs) != 1 {
					b.Fatalf("expected one pack, got %d: %v", len(snap.Packs), err)
				}
				chunks, err := ReadPack(ctx, seed, f.vault, snap.Packs[0])
				if err != nil || !bytes.Equal(chunks[f.vault.ID("chunk", payload)], payload) {
					b.Fatalf("backup content mismatch: %v", err)
				}
			}
			b.ReportMetric(float64(gets)/float64(b.N), "GET/op")
			b.ReportMetric(float64(idx)/float64(b.N), "indexGET/op")
			b.ReportMetric(float64(puts)/float64(b.N), "PUT/op")
			b.ReportMetric(float64(lists)/float64(b.N), "LIST/op")
		})
	}
}

// Exercise the full encrypted index import, including a retry after canceling
// at 75%. All 256 files are already stored, so no content should be uploaded.
func BenchmarkFullIndexSync(b *testing.B) {
	count := indexBenchCount(b, 4, 4096)
	const blocks, files = 512, 256
	part := func(i, j int) []byte { return []byte(fmt.Sprintf("content-%d-%d", i, j)) }
	for _, state := range []string{"cold", "interrupted"} {
		b.Run(fmt.Sprintf("indexes=%d/blocks=%d/delay=%s/%s", count, blocks, indexBenchDelay, state), func(b *testing.B) {
			b.StopTimer()
			var idx int64
			for range b.N {
				f := setup(b)
				f.opt.Workers = 2
				f.opt.StreamManifest = true
				ctx := b.Context()
				seed := &indexBenchStore{objects: make(map[string][]byte)}
				for i := range count {
					chunks := make(map[string][]byte, blocks)
					for j := range blocks {
						data := part(i, j)
						chunks[f.vault.ID("chunk", data)] = data
					}
					if _, err := WritePack(ctx, seed, f.vault, chunks); err != nil {
						b.Fatal(err)
					}
				}
				var size int64
				for i := range files {
					data := part(i%count, i/count)
					size += int64(len(data))
					if err := os.WriteFile(filepath.Join(f.source, fmt.Sprintf("file-%03d", i)), data, 0600); err != nil {
						b.Fatal(err)
					}
				}
				if state == "interrupted" {
					aborted, cancel := context.WithCancel(ctx)
					opt := f.opt
					opt.CacheProgress = func(done, total int) {
						if total == count && done == 3*count/4 {
							cancel()
						}
					}
					_, _, err := Backup(aborted, seed, f.vault, opt, f.job)
					cancel()
					if !errors.Is(err, context.Canceled) {
						b.Fatalf("expected interruption, got %v", err)
					}
				}
				s := &indexBenchStore{objects: seed.objects, delay: indexBenchDelay}
				b.StartTimer()
				point, stats, err := Backup(ctx, s, f.vault, f.opt, f.job)
				b.StopTimer()
				if err != nil || stats.Files != files || point.OmittedEntries() != 0 || stats.UploadedBytes != 0 || stats.ReusedBytes != size {
					b.Fatalf("backup: %+v, %v", stats, err)
				}
				idx += s.indexGets
			}
			b.ReportMetric(float64(idx)/float64(b.N), "indexGET/op")
		})
	}
}
