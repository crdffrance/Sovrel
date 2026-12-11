package maint

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

func TestCalendarRetentionAcrossUTCPeriods(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC) // Monday
	tz := time.FixedZone("west", -8*3600)
	selection, err := newRetentionSelection(RetentionPolicy{
		Days:       map[string]int{"files": 30, "legacy": 5, "unlimited": 0},
		Tiers:      &RetentionTiers{Daily: 2, Weekly: 2, Monthly: 2},
		TieredJobs: map[string]bool{"files": true},
		Pinned:     []string{"pinned"},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		id, job, host, date string
		partial             bool
	}{
		{"obsolete", "files", "host", "2026-03-01T04:00:00Z", false},
		{"pinned", "files", "host", "2026-03-03T01:00:00Z", false},
		{"november", "files", "host", "2026-11-29T04:00:00Z", false},
		{"november-older", "files", "host", "2026-11-28T04:00:00Z", false},
		{"last-week", "files", "host", "2026-12-05T05:00:00Z", false},
		{"sunday-complete", "files", "host", "2026-12-06T04:00:00Z", false},
		{"sunday-incomplete", "files", "host", "2026-12-06T14:00:00Z", true},
		{"monday", "files", "host", "2026-12-07T04:00:00Z", false},
		{"monday-partial", "files", "host", "2026-12-07T07:00:00Z", true},
		{"second-host", "files", "remote", "2026-05-01T04:00:00Z", false},
		{"removed", "unknown", "host", "2026-03-01T04:00:00Z", false},
		{"unlimited", "unlimited", "host", "2026-03-01T04:00:00Z", false},
		{"future", "unlimited", "host", "2027-01-03T04:00:00Z", false},
		{"legacy-old", "legacy", "host", "2026-11-25T04:00:00Z", false},
		{"legacy-new", "legacy", "host", "2026-12-03T04:00:00Z", false},
	} {
		date, err := time.Parse(time.RFC3339, p.date)
		if err != nil {
			t.Fatal(err)
		}
		snap := model.Snapshot{ID: p.id, Job: p.job, Host: p.host, Created: date.In(tz)}
		if p.partial {
			snap.SkippedLockedFiles = 1
		}
		selection.observe("host", snap)
	}
	var plan bytes.Buffer
	_, expires, err := selection.decide(&plan, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(expires, ","); got != "sunday-incomplete,last-week,november-older,legacy-old,obsolete" {
		t.Fatalf("unexpected retention decisions: %s\n%s", got, &plan)
	}
	for _, reason := range []string{"pinned", "monthly", "daily, weekly", "latest complete point", "latest point", "another host (remote)", "source outside this policy", "kept indefinitely", "within retention window"} {
		if !strings.Contains(plan.String(), "\t"+reason+"\n") {
			t.Errorf("missing reason %q in %s", reason, &plan)
		}
	}
	// A future point is retained without taking a calendar bucket.
	point := model.Snapshot{ID: "ahead", Job: "files", Host: "host", Created: now.Add(time.Hour)}
	selection.observe("host", point)
	plan.Reset()
	if _, _, err := selection.decide(&plan, false); err != nil || !strings.Contains(plan.String(), "\tfuture timestamp") {
		t.Fatalf("future point was not protected: %v\n%s", err, &plan)
	}
}

func TestCalendarRetentionPreviewAndApplyPreserveRestores(t *testing.T) {
	r := setup(t)
	r.chunks(t, "current", "pin", "expired", "other host", "legacy")
	current := r.snapshot(t, "host", "docs", 0, []model.Entry{r.file("file.txt", "current")})
	expired := r.snapshot(t, "host", "docs", 120, []model.Entry{r.file("file.txt", "expired")})
	pinned := r.snapshot(t, "host", "docs", 121, []model.Entry{r.file("file.txt", "pin")})
	other := r.snapshot(t, "other", "docs", 122, []model.Entry{r.file("file.txt", "other host")})
	legacy := r.snapshot(t, "host", "legacy", 123, []model.Entry{r.file("file.txt", "legacy")})
	policy := RetentionPolicy{Days: map[string]int{"docs": 30, "legacy": 30}, Tiers: &RetentionTiers{Monthly: 2}, TieredJobs: map[string]bool{"docs": true}, Pinned: []string{pinned}}
	before, err := r.s.List(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	var preview strings.Builder
	if err := PruneWithPolicy(t.Context(), r.s, r.v, "host", policy, false, &preview, 4); err != nil {
		t.Fatal(err)
	}
	after, err := r.s.List(t.Context(), "")
	if err != nil || strings.Join(before, ",") != strings.Join(after, ",") {
		t.Fatalf("preview changed the objects: %v", err)
	}
	if !strings.Contains(preview.String(), "expire snapshot "+expired) ||
		!strings.Contains(preview.String(), "keep snapshot "+pinned) ||
		!strings.Contains(preview.String(), "expired_snapshots=1") {
		t.Fatal(preview.String())
	}
	for range 2 {
		if err := PruneWithPolicy(t.Context(), r.s, r.v, "host", policy, true, io.Discard, 4); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := engine.ReadSnapshot(t.Context(), r.s, r.v, expired); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired snapshot: %v", err)
	}
	if err := Verify(t.Context(), r.s, r.v, filepath.Join(r.dir, "verify"), 30, true); err != nil {
		t.Fatal(err)
	}
	for id, expected := range map[string]string{current: "current", pinned: "pin", other: "other host", legacy: "legacy"} {
		target := filepath.Join(r.dir, id)
		if err := Restore(t.Context(), r.s, r.v, id, "", target); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(filepath.Join(target, "file.txt"))
		if err != nil || string(body) != expected {
			t.Errorf("restore of %s: %q, %v", id, body, err)
		}
	}
}
