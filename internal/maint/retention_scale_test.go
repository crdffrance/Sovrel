package maint

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

// Exercise the original inline manifests, including repacking the shared
// payload with some generations expired. No system clock changes are needed.
func TestRetentionHistoryScale(t *testing.T) {
	if os.Getenv("SOVREL_HISTORY_SCALE") != "1" {
		t.Skip("opt in with SOVREL_HISTORY_SCALE=1")
	}
	for _, size := range []int{1, 30, 365} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			r := setup(t)
			ctx := t.Context()
			cache := filepath.Join(r.dir, "verify")
			values := []string{"shared"}
			for day := range size {
				values = append(values, fmt.Sprintf("day-%d", day))
			}
			r.chunks(t, values...)
			var ids []string
			for day := range size {
				ids = append(ids, r.snapshot(t, "host", "docs", day, []model.Entry{r.file("common", "shared"), r.file("day", values[day+1])}))
			}
			policy := RetentionPolicy{Days: map[string]int{"docs": 7}, Pinned: []string{ids[size-1]}}
			timed := func(label string, run func() error) {
				t.Helper()
				start := time.Now()
				if err := run(); err != nil {
					t.Fatalf("%s: %v", label, err)
				}
				t.Logf("history=%d phase=%s ns=%d", size, label, time.Since(start).Nanoseconds())
			}
			timed("status", func() error { return Status(ctx, r.s, r.v, cache, io.Discard, 4) })
			timed("scheduled", func() error { return Verify(ctx, r.s, r.v, cache, 30, false, 4) })
			timed("full", func() error { return Verify(ctx, r.s, r.v, cache, 30, true, 4) })
			before, err := r.s.List(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			var preview strings.Builder
			timed("preview", func() error { return PruneWithPolicy(ctx, r.s, r.v, "host", policy, false, &preview, 4) })
			after, err := r.s.List(ctx, "")
			if err != nil || !slices.Equal(before, after) {
				t.Fatalf("preview changed repository or list failed: %v", err)
			}
			for day, id := range ids {
				action := "expire"
				if day < 7 || day == size-1 {
					action = "keep"
				}
				if !strings.Contains(preview.String(), action+" snapshot "+id) {
					t.Fatalf("unexpected preview for day %d", day)
				}
			}
			timed("apply", func() error { return PruneWithPolicy(ctx, r.s, r.v, "host", policy, true, io.Discard, 4) })
			timed("recheck", func() error { return Verify(ctx, r.s, r.v, cache, 30, true, 4) })
			live, err := r.s.List(ctx, "commits/")
			if err != nil || len(live) != min(8, size) {
				t.Fatalf("live=%d err=%v", len(live), err)
			}
			for day, id := range ids {
				if day >= 7 && day != size-1 {
					continue
				}
				dest := filepath.Join(r.dir, id)
				if err = Restore(ctx, r.s, r.v, id, "", dest, 4); err != nil {
					t.Fatal(err)
				}
				for path, want := range map[string]string{"common": "shared", "day": values[day+1]} {
					got, err := os.ReadFile(filepath.Join(dest, path))
					if err != nil || string(got) != want {
						t.Fatalf("day=%d path=%s got=%q error=%v", day, path, got, err)
					}
				}
			}
		})
	}
}
