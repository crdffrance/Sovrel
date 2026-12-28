package app

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func TestChangeScopeDiscontinuity(t *testing.T) {
	dir := t.TempDir()
	root := func(folder string) model.Root { return model.Root{Path: filepath.Join(dir, folder), Name: "files"} }
	c := Config{WatchChanges: true, Jobs: []model.Job{{Name: "a", Roots: []model.Root{root("docs")}}, {Name: "b", Roots: []model.Root{root("photos"), root("other")}}, {Name: "c", Roots: []model.Root{root("docs/sub")}}}}
	now := time.Now()
	ready := daemonState{LastComplete: now.Add(-time.Hour), Next: now.Add(time.Hour)}
	tr := backupTriggers{scope: scopeFor(c), changed: make(chan struct{}, 1)}
	ctx := context.WithValue(t.Context(), changeScopeKey{}, tr.scope)
	selectJobs := func(state daemonState, forced bool) map[string]bool {
		return tr.selectChanged(filepath.Join(dir, "config.yaml"), c, state, now, forced)
	}
	note := func(path string) { requestChange(ctx, tr.changed, filepath.Join(dir, path)) }
	note("other/a.txt")
	if got := selectJobs(ready, true); len(got) != 1 || !got["b"] {
		t.Fatal(got)
	}
	note("docs/sub/a.txt")
	if got := selectJobs(ready, true); len(got) != 2 || !got["a"] || !got["c"] {
		t.Fatal(got)
	}
	for _, bad := range []string{"", "outside", "docs-sibling"} {
		note("docs/a.txt")
		requestChange(ctx, tr.changed, bad)
		note("docs/b.txt")
		if got := selectJobs(ready, true); got != nil {
			t.Fatal("unknown event must select whole plan", got)
		}
	}
	for _, reason := range []string{"due", "stale", "partial", "error", "scheduled", "retry"} {
		s := ready
		switch reason {
		case "due":
			s.Next = now
		case "stale":
			s.LastComplete = now.Add(-25 * time.Hour)
		case "partial":
			s.LastPartial = now
		case "error":
			s.LastError = "disk full"
		case "retry":
			s.LastAttempt = now
		}
		note("docs/a.txt")
		if got := selectJobs(s, reason != "scheduled"); got != nil {
			t.Fatal(reason, got)
		}
	}
	var writers sync.WaitGroup
	for i := range 1000 {
		writers.Go(func() {
			if i%2 == 0 {
				note("docs/a")
			} else {
				note("photos/b")
			}
		})
	}
	writers.Wait()
	if got := selectJobs(ready, true); len(got) != 2 || !got["a"] || !got["b"] {
		t.Fatal(got)
	}
	if got := selectJobs(ready, true); got != nil {
		t.Fatal(got)
	}
	tr.scope.requireFull()
	for range 2 {
		note("docs/a")
		if got := selectJobs(ready, true); got != nil {
			t.Fatal("network mount must retain full selection", got)
		}
	}
}
func TestSourceReadSummary(t *testing.T) {
	if sourceReadSummary(model.Stats{}) != "" {
		t.Fatal("no sample")
	}
	got := sourceReadSummary(model.Stats{CacheHitFiles: 99999, SourceReadFiles: 1, ReadBytes: 1024, DiskBusyPercent: 98, MetadataBytes: 42, ReusedBytes: 1024})
	for _, s := range []string{"99999/100000", ">99.9%", "read 1 file (1.0 KiB)", "metadata sent 42 B", "shared disk 98% busy"} {
		if !strings.Contains(got, s) {
			t.Fatal(got)
		}
	}
}

func TestChangeReportRetainsFullSchedule(t *testing.T) {
	_, base, c := manualFixture(t)
	c.Jobs = append(c.Jobs, model.Job{Name: "second", Path: filepath.Join(filepath.Dir(base), "other")})
	now := time.Now().UTC()
	s := daemonState{LastComplete: now.Add(-time.Hour), LastAttempt: now.Add(-2 * time.Hour), Next: now.Add(time.Hour)}
	s.beginReport(base, base, c, "backup", now, 1, 0)
	s.reportChanged(c, map[string]bool{"second": true})
	if s.ActiveRun == nil || !s.Live.Started.Equal(now) || s.Live.Origin != "watch" || s.Live.Source != s.traceJobs["second"] || s.Live.Source == "" || len(s.ActiveRun.Selected) != 1 || !s.ActiveRun.Valid() {
		t.Fatal("invalid source selection", s.ActiveRun)
	}
	finishScheduledCycle(&s, "backup", now, now.Add(time.Minute), nil)
	ev := s.ConsoleEvents[0]
	if ev.Origin != "watch" || ev.Source != s.traceJobs["second"] || !s.Next.Equal(now.Add(time.Hour)) || !s.LastComplete.Equal(now.Add(-time.Hour)) {
		t.Fatal("watch was treated as a full run", ev)
	}
}

func TestEventCoalescingValidOnlyWithinBatch(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "child")
	s := changeScope{roots: []watchedRoot{{dir, "parent"}, {sub, "nested"}}}
	s.note(filepath.Join(dir, "a"))
	s.note(sub)
	if len(s.take()) != 2 {
		t.Fatal("missed nested boundary")
	}
	for range 2 {
		s.note(filepath.Join(sub, "a"))
		s.note(filepath.Join(sub, "b"))
		if s.covered[0] != sub || len(s.take()) != 2 || s.covered != [32]string{} {
			t.Fatal("lost event or carried over old batch")
		}
	}
	s.note(filepath.Join(sub, "known"))
	s.note(filepath.Join(filepath.Dir(dir), "unrelated", "outside"))
	if s.take() != nil {
		t.Fatal("unknown event must select whole plan")
	}
}

func TestWatchRingWrap(t *testing.T) {
	root := t.TempDir()
	s := changeScope{roots: []watchedRoot{{root, "a"}, {filepath.Join(root, "nested"), "b"}}}
	for i := range 70 {
		s.note(filepath.Join(root, "folder"+strconv.Itoa(i), "file"))
	}
	s.note(filepath.Join(root, "nested", "file"))
	s.note(filepath.Join(root, "folder69", "again"))
	if got := s.take(); len(got) != 2 || !got["a"] || !got["b"] {
		t.Fatal(got)
	}
	s.note(filepath.Join(root, "folder69", "after"))
	if got := s.take(); len(got) != 1 || !got["a"] {
		t.Fatal(got)
	}
}
