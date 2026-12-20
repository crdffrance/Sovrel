package engine

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

// A latency model, not an S3 bandwidth measurement. Use -benchtime=1x -count=3.
// Each iteration has a new encrypted repository and the same deterministic input.
type delayedObjects struct {
	store.Store
	delay time.Duration
}

func (s delayedObjects) PutNew(ctx context.Context, key string, data []byte) error {
	time.Sleep(s.delay)
	return s.Store.PutNew(ctx, key, data)
}
func (s delayedObjects) Get(ctx context.Context, key string) ([]byte, error) {
	time.Sleep(s.delay)
	return s.Store.Get(ctx, key)
}

func BenchmarkSmallFiles(b *testing.B) {
	const count = 32768
	const size = 2048
	for _, delay := range []time.Duration{0, 165 * time.Millisecond} {
		for _, warm := range []bool{false, true} {
			b.Run(fmt.Sprintf("latency=%s/warm=%t", delay, warm), func(b *testing.B) {
				b.StopTimer()
				for i := 0; i < b.N; i++ {
					f := setup(b)
					f.opt.StreamManifest = true
					f.opt.Workers = 4
					f.opt.Progress = func(model.Stats) {}
					rnd := rand.New(rand.NewSource(42))
					buf := make([]byte, size)
					for j := 0; j < count; j++ {
						rnd.Read(buf)
						if err := os.WriteFile(filepath.Join(f.source, fmt.Sprintf("item-%06d.json", j)), buf, 0600); err != nil {
							b.Fatal(err)
						}
					}
					if warm {
						if _, _, err := Backup(b.Context(), f.store, f.vault, f.opt, f.job); err != nil {
							b.Fatal(err)
						}
					}
					s := delayedObjects{f.store, delay}
					b.StartTimer()
					snap, st, err := Backup(b.Context(), s, f.vault, f.opt, f.job)
					b.StopTimer()
					if err != nil || st.Files != count || st.ProcessedBytes != size*count || st.SkippedSourceEntries+st.SkippedLockedFiles != 0 || warm && st.UploadedBytes != 0 {
						b.Fatalf("%+v %v", st, err)
					}
					n := 0
					if err := VisitSnapshotEntries(b.Context(), f.store, f.vault, snap.ID, func(entries []model.Entry) error {
						for _, e := range entries {
							if e.Kind == "file" {
								n++
							}
						}
						return nil
					}); err != nil || n != count {
						b.Fatal(n, err)
					}
				}
				b.ReportMetric(float64(count*b.N)/b.Elapsed().Seconds(), "files/s")
				b.SetBytes(size * count)
			})
		}
	}
}
